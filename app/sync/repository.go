package sync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/tonytkl/satang/clients"
	"github.com/tonytkl/satang/utils"
)

const (
	revisionKeySK = "SYNC#REVISION"
	entityKeyBase = "SYNC#"
	journalPrefix = "SYNC#CHANGE#"
	receiptPrefix = "SYNC#RECEIPT#"
	maxWriteTries = 5
)

// PreparedOperation is a validated mutation ready for atomic persistence.
type PreparedOperation struct {
	Operation Operation
	UpdatedAt time.Time
	Record    json.RawMessage
}

// Repository persists sync mutations and reads owner-scoped revisions and journal changes.
type Repository interface {
	// Apply atomically persists an accepted mutation or records its idempotent conflict outcome.
	Apply(ctx context.Context, ownerID string, operation PreparedOperation) (MutationResult, error)
	// Revision returns the latest durable revision for an owner, or zero when none exists.
	Revision(ctx context.Context, ownerID string) (int64, error)
	// Changes returns ordered journal entries in (after, through], up to limit entries.
	Changes(ctx context.Context, ownerID string, after int64, through int64, limit int32) ([]Change, error)
}

type dynamoRepository struct {
	reader clients.ConsistentReader
	writer clients.TransactionalWriter
	table  string
}

type syncItem struct {
	PK         string     `dynamodbav:"PK"`
	SK         string     `dynamodbav:"SK"`
	OwnerID    string     `dynamodbav:"OwnerID"`
	EntityType EntityType `dynamodbav:"EntityType"`
	ID         string     `dynamodbav:"ID"`
	UpdatedAt  time.Time  `dynamodbav:"UpdatedAt"`
	Revision   int64      `dynamodbav:"Revision"`
	Deleted    bool       `dynamodbav:"Deleted"`
	Data       string     `dynamodbav:"Data,omitempty"`
	GSI1PK     string     `dynamodbav:"GSI1_PK,omitempty"`
	GSI1SK     string     `dynamodbav:"GSI1_SK,omitempty"`
	GSI2PK     string     `dynamodbav:"GSI2_PK,omitempty"`
	GSI2SK     string     `dynamodbav:"GSI2_SK,omitempty"`
	GSI3PK     string     `dynamodbav:"GSI3_PK,omitempty"`
	GSI3SK     string     `dynamodbav:"GSI3_SK,omitempty"`
}

type revisionItem struct {
	PK       string `dynamodbav:"PK"`
	SK       string `dynamodbav:"SK"`
	Revision int64  `dynamodbav:"Revision"`
}

type journalItem struct {
	PK         string     `dynamodbav:"PK"`
	SK         string     `dynamodbav:"SK"`
	OwnerID    string     `dynamodbav:"OwnerID"`
	EntityType EntityType `dynamodbav:"EntityType"`
	ID         string     `dynamodbav:"ID"`
	UpdatedAt  time.Time  `dynamodbav:"UpdatedAt"`
	Revision   int64      `dynamodbav:"Revision"`
	Deleted    bool       `dynamodbav:"Deleted"`
	Data       string     `dynamodbav:"Data,omitempty"`
}

type receiptItem struct {
	PK          string `dynamodbav:"PK"`
	SK          string `dynamodbav:"SK"`
	OperationID string `dynamodbav:"OperationID"`
	Fingerprint string `dynamodbav:"Fingerprint"`
	Outcome     string `dynamodbav:"Outcome"`
}

// NewRepository creates a DynamoDB-backed repository with strongly consistent reads and transactional writes.
func NewRepository(db clients.DynamoDBClient, table string) (Repository, error) {
	reader, ok := db.(clients.ConsistentReader)
	if !ok {
		return nil, errors.New("sync repository requires strongly consistent DynamoDB reads")
	}
	writer, ok := db.(clients.TransactionalWriter)
	if !ok {
		return nil, errors.New("sync repository requires DynamoDB transactional writes")
	}
	if strings.TrimSpace(table) == "" {
		return nil, errors.New("sync table name is required")
	}
	return &dynamoRepository{reader: reader, writer: writer, table: table}, nil
}

// Revision reads the owner's revision item strongly consistently.
func (repository *dynamoRepository) Revision(ctx context.Context, ownerID string) (int64, error) {
	var item revisionItem
	err := repository.reader.GetItemConsistent(ctx, repository.table, map[string]any{
		"PK": utils.GetPartitionKey("USER", ownerID),
		"SK": revisionKeySK,
	}, &item)
	if errors.Is(err, clients.ErrItemNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("get sync revision: %w", err)
	}
	if item.Revision < 0 {
		return 0, errors.New("stored sync revision is invalid")
	}
	return item.Revision, nil
}

// Changes reads a bounded, strongly consistent page of contiguous journal entries.
func (repository *dynamoRepository) Changes(ctx context.Context, ownerID string, after int64, through int64, limit int32) ([]Change, error) {
	if after < 0 || through < after || limit <= 0 {
		return nil, errors.New("invalid sync journal range")
	}
	if after == through {
		return []Change{}, nil
	}
	pk := utils.GetPartitionKey("USER", ownerID)
	fromKey := journalKey(after + 1)
	toKey := journalKey(through)
	var items []journalItem
	_, err := repository.reader.QueryItemsConsistent(
		ctx,
		repository.table,
		"PK = :ownerPK AND SK BETWEEN :from AND :through",
		map[string]any{":ownerPK": pk, ":from": fromKey, ":through": toKey},
		limit,
		&items,
	)
	if err != nil {
		return nil, fmt.Errorf("query sync journal: %w", err)
	}

	changes := make([]Change, 0, len(items))
	expectedRevision := after + 1
	for _, item := range items {
		if item.OwnerID != ownerID || item.Revision != expectedRevision || item.SK != journalKey(item.Revision) {
			return nil, errors.New("sync journal is incomplete or inconsistent")
		}
		change := Change{
			Revision:   item.Revision,
			EntityType: item.EntityType,
			ID:         item.ID,
			UpdatedAt:  item.UpdatedAt,
			Deleted:    item.Deleted,
		}
		if !item.Deleted {
			change.Record = json.RawMessage(item.Data)
		}
		changes = append(changes, change)
		expectedRevision++
	}
	return changes, nil
}

// Apply resolves LWW ordering and atomically commits the record, journal, revision, and receipt.
func (repository *dynamoRepository) Apply(ctx context.Context, ownerID string, operation PreparedOperation) (MutationResult, error) {
	fingerprint, err := operationFingerprint(operation)
	if err != nil {
		return MutationResult{}, fmt.Errorf("fingerprint sync operation: %w", err)
	}
	var lastRetryError error
	for attempt := 0; attempt < maxWriteTries; attempt++ {
		receipt, err := repository.getReceipt(ctx, ownerID, operation.Operation.OperationID)
		if err == nil {
			if receipt.Fingerprint != fingerprint {
				return rejectedResult(operation.Operation, "operation_id_reused", "operationId was already used for a different mutation"), nil
			}
			var result MutationResult
			if err := json.Unmarshal([]byte(receipt.Outcome), &result); err != nil {
				return MutationResult{}, fmt.Errorf("decode sync operation receipt: %w", err)
			}
			return result, nil
		}
		if !errors.Is(err, clients.ErrItemNotFound) {
			return MutationResult{}, err
		}

		current, err := repository.getEntity(ctx, ownerID, operation.Operation.EntityType, operation.Operation.ID)
		hasCurrent := err == nil
		if err != nil && !errors.Is(err, clients.ErrItemNotFound) {
			return MutationResult{}, err
		}
		if hasCurrent && operation.Operation.Action == ActionUpsert && operation.UpdatedAt.After(current.UpdatedAt) {
			if current.Deleted {
				return rejectedResult(operation.Operation, "tombstone_permanent", "deleted records cannot be restored"), nil
			}
			if err := checkCreatedAt(current, operation.Record); err != nil {
				return rejectedResult(operation.Operation, "created_at_immutable", err.Error()), nil
			}
		}

		if hasCurrent && !operation.UpdatedAt.After(current.UpdatedAt) {
			result := mutationResultFromItem(current, operation.Operation.OperationID, StatusConflict)
			err := repository.writeConflictReceipt(ctx, ownerID, operation, fingerprint, current, result)
			if err == nil {
				return result, nil
			}
			switch classifyTransactionCancellation(err) {
			case cancellationRetryable:
				lastRetryError = err
				continue
			case cancellationThrottled:
				return MutationResult{}, transactionThrottleError{cause: fmt.Errorf("write sync conflict receipt: %w", err)}
			default:
				return MutationResult{}, fmt.Errorf("write sync conflict receipt: %w", err)
			}
		}

		revision, err := repository.Revision(ctx, ownerID)
		if err != nil {
			return MutationResult{}, err
		}
		nextRevision := revision + 1
		item, err := makeSyncItem(ownerID, operation, nextRevision)
		if err != nil {
			return MutationResult{}, err
		}
		result := mutationResultFromItem(item, operation.Operation.OperationID, StatusAccepted)
		receiptItem, err := makeReceipt(ownerID, operation, fingerprint, result)
		if err != nil {
			return MutationResult{}, err
		}
		journal := journalFromItem(item)

		ops := make([]clients.WriteOp, 0, 7)
		walletCheckIndex, categoryCheckIndex := -1, -1
		if operation.Operation.EntityType == EntityTransaction && operation.Operation.Action == ActionUpsert {
			var record TransactionRecord
			if err := json.Unmarshal(operation.Record, &record); err != nil {
				return MutationResult{}, fmt.Errorf("decode prepared transaction: %w", err)
			}
			walletCheckIndex = len(ops)
			ops = append(ops, referenceCheck(repository.table, ownerID, EntityWallet, record.WalletID))
			categoryCheckIndex = len(ops)
			ops = append(ops, referenceCheck(repository.table, ownerID, EntityCategory, record.CategoryID))
		}
		entityCondition := "attribute_not_exists(PK)"
		entityValues := map[string]any(nil)
		if hasCurrent {
			entityCondition = "Revision = :currentRevision"
			entityValues = map[string]any{":currentRevision": current.Revision}
		}
		ops = append(ops, clients.WriteOp{
			Kind:      clients.WritePut,
			Table:     repository.table,
			Item:      item,
			Condition: entityCondition,
			Values:    entityValues,
		})
		revisionOp := clients.WriteOp{Table: repository.table}
		if revision == 0 {
			revisionOp.Kind = clients.WritePut
			revisionOp.Item = revisionItem{PK: item.PK, SK: revisionKeySK, Revision: nextRevision}
			revisionOp.Condition = "attribute_not_exists(PK)"
		} else {
			revisionOp.Kind = clients.WriteUpdate
			revisionOp.Key = map[string]any{"PK": item.PK, "SK": revisionKeySK}
			revisionOp.UpdateExpr = "SET Revision = :nextRevision"
			revisionOp.Values = map[string]any{
				":currentRevision": revision,
				":nextRevision":    nextRevision,
			}
			revisionOp.Condition = "Revision = :currentRevision"
		}
		ops = append(ops, revisionOp)
		ops = append(ops,
			clients.WriteOp{Kind: clients.WritePut, Table: repository.table, Item: journal, Condition: "attribute_not_exists(PK)"},
			clients.WriteOp{Kind: clients.WritePut, Table: repository.table, Item: receiptItem, Condition: "attribute_not_exists(PK)"},
		)

		err = repository.writer.TransactWrite(ctx, ops...)
		if err == nil {
			return result, nil
		}
		if failedReference, ok := failedReferenceCheck(err, walletCheckIndex, categoryCheckIndex); ok {
			field := "walletId"
			if !failedReference {
				field = "categoryId"
			}
			return rejectedResult(operation.Operation, "unknown_reference", field+" does not reference a synchronized wallet or category for this account"), nil
		}
		switch classifyTransactionCancellation(err) {
		case cancellationRetryable:
			lastRetryError = err
			continue
		case cancellationThrottled:
			return MutationResult{}, transactionThrottleError{cause: fmt.Errorf("commit sync operation: %w", err)}
		default:
			return MutationResult{}, fmt.Errorf("commit sync operation: %w", err)
		}
	}
	return MutationResult{}, fmt.Errorf("sync write contention exceeded retry limit: %w", lastRetryError)
}

func (repository *dynamoRepository) getEntity(ctx context.Context, ownerID string, entityType EntityType, id string) (syncItem, error) {
	var item syncItem
	err := repository.reader.GetItemConsistent(ctx, repository.table, map[string]any{
		"PK": utils.GetPartitionKey("USER", ownerID),
		"SK": entityKey(entityType, id),
	}, &item)
	if err != nil {
		if errors.Is(err, clients.ErrItemNotFound) {
			return syncItem{}, clients.ErrItemNotFound
		}
		return syncItem{}, fmt.Errorf("get synchronized record: %w", err)
	}
	if item.OwnerID != ownerID || item.EntityType != entityType || item.ID != id || item.Revision <= 0 {
		return syncItem{}, errors.New("stored synchronized record is inconsistent")
	}
	return item, nil
}

func (repository *dynamoRepository) getReceipt(ctx context.Context, ownerID, operationID string) (receiptItem, error) {
	var item receiptItem
	err := repository.reader.GetItemConsistent(ctx, repository.table, map[string]any{
		"PK": utils.GetPartitionKey("USER", ownerID),
		"SK": receiptKey(operationID),
	}, &item)
	if err != nil {
		if errors.Is(err, clients.ErrItemNotFound) {
			return receiptItem{}, clients.ErrItemNotFound
		}
		return receiptItem{}, fmt.Errorf("get sync operation receipt: %w", err)
	}
	return item, nil
}

func (repository *dynamoRepository) writeConflictReceipt(ctx context.Context, ownerID string, operation PreparedOperation, fingerprint string, current syncItem, result MutationResult) error {
	receipt, err := makeReceipt(ownerID, operation, fingerprint, result)
	if err != nil {
		return err
	}
	err = repository.writer.TransactWrite(ctx,
		clients.WriteOp{
			Kind:  clients.WriteCheck,
			Table: repository.table,
			Key: map[string]any{
				"PK": current.PK,
				"SK": current.SK,
			},
			Condition: "Revision = :currentRevision",
			Values:    map[string]any{":currentRevision": current.Revision},
		},
		clients.WriteOp{
			Kind:      clients.WritePut,
			Table:     repository.table,
			Item:      receipt,
			Condition: "attribute_not_exists(PK)",
		},
	)
	return err
}

func makeSyncItem(ownerID string, operation PreparedOperation, revision int64) (syncItem, error) {
	pk := utils.GetPartitionKey("USER", ownerID)
	item := syncItem{
		PK:         pk,
		SK:         entityKey(operation.Operation.EntityType, operation.Operation.ID),
		OwnerID:    ownerID,
		EntityType: operation.Operation.EntityType,
		ID:         operation.Operation.ID,
		UpdatedAt:  operation.UpdatedAt,
		Revision:   revision,
		Deleted:    operation.Operation.Action == ActionDelete,
	}
	if !item.Deleted {
		item.Data = string(operation.Record)
		if operation.Operation.EntityType == EntityTransaction {
			var record TransactionRecord
			if err := json.Unmarshal(operation.Record, &record); err != nil {
				return syncItem{}, fmt.Errorf("decode prepared transaction: %w", err)
			}
			date, err := utils.ParseDate(record.Date)
			if err != nil {
				return syncItem{}, fmt.Errorf("parse prepared transaction date: %w", err)
			}
			item.GSI1PK = pk + "#SYNC_TX"
			item.GSI1SK = utils.GetPartitionKeyWithDate("TX", date, item.ID)
			item.GSI2PK = pk + "#SYNC_TX_WALLET#" + record.WalletID
			item.GSI2SK = item.GSI1SK
			item.GSI3PK = pk + "#SYNC_TX_CATEGORY#" + record.CategoryID
			item.GSI3SK = item.GSI1SK
		}
	}
	return item, nil
}

func mutationResultFromItem(item syncItem, operationID string, status MutationStatus) MutationResult {
	updatedAt := item.UpdatedAt
	result := MutationResult{
		OperationID: operationID,
		EntityType:  item.EntityType,
		ID:          item.ID,
		Status:      status,
		UpdatedAt:   &updatedAt,
		Revision:    item.Revision,
		Deleted:     item.Deleted,
	}
	if !item.Deleted {
		result.Record = json.RawMessage(item.Data)
	}
	return result
}

func journalFromItem(item syncItem) journalItem {
	return journalItem{
		PK:         item.PK,
		SK:         journalKey(item.Revision),
		OwnerID:    item.OwnerID,
		EntityType: item.EntityType,
		ID:         item.ID,
		UpdatedAt:  item.UpdatedAt,
		Revision:   item.Revision,
		Deleted:    item.Deleted,
		Data:       item.Data,
	}
}

func makeReceipt(ownerID string, operation PreparedOperation, fingerprint string, result MutationResult) (receiptItem, error) {
	outcome, err := json.Marshal(result)
	if err != nil {
		return receiptItem{}, fmt.Errorf("marshal sync result receipt: %w", err)
	}
	return receiptItem{
		PK:          utils.GetPartitionKey("USER", ownerID),
		SK:          receiptKey(operation.Operation.OperationID),
		OperationID: operation.Operation.OperationID,
		Fingerprint: fingerprint,
		Outcome:     string(outcome),
	}, nil
}

func operationFingerprint(operation PreparedOperation) (string, error) {
	value := struct {
		EntityType EntityType `json:"entityType"`
		Action     Action     `json:"action"`
		ID         string     `json:"id"`
		UpdatedAt  time.Time  `json:"updatedAt"`
		Record     string     `json:"record"`
	}{
		EntityType: operation.Operation.EntityType,
		Action:     operation.Operation.Action,
		ID:         operation.Operation.ID,
		UpdatedAt:  operation.UpdatedAt,
		Record:     string(operation.Record),
	}
	payload, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(payload)
	return hex.EncodeToString(hash[:]), nil
}

func checkCreatedAt(current syncItem, incoming json.RawMessage) error {
	var stored struct {
		CreatedAt string `json:"createdAt"`
	}
	var next struct {
		CreatedAt string `json:"createdAt"`
	}
	if err := json.Unmarshal([]byte(current.Data), &stored); err != nil {
		return fmt.Errorf("decode stored creation timestamp: %w", err)
	}
	if err := json.Unmarshal(incoming, &next); err != nil {
		return fmt.Errorf("decode incoming creation timestamp: %w", err)
	}
	storedAt, err := parseUTCTimestamp(stored.CreatedAt)
	if err != nil {
		return fmt.Errorf("stored creation timestamp is invalid: %w", err)
	}
	nextAt, err := parseUTCTimestamp(next.CreatedAt)
	if err != nil {
		return fmt.Errorf("incoming creation timestamp is invalid: %w", err)
	}
	if !storedAt.Equal(nextAt) {
		return errors.New("createdAt cannot be changed after record creation")
	}
	return nil
}

func referenceCheck(table, ownerID string, entityType EntityType, id string) clients.WriteOp {
	return clients.WriteOp{
		Kind:  clients.WriteCheck,
		Table: table,
		Key: map[string]any{
			"PK": utils.GetPartitionKey("USER", ownerID),
			"SK": entityKey(entityType, id),
		},
		Condition: "attribute_exists(PK)",
	}
}

func failedReferenceCheck(err error, walletIndex, categoryIndex int) (bool, bool) {
	var canceled *types.TransactionCanceledException
	if !errors.As(err, &canceled) {
		return false, false
	}
	for _, candidate := range []struct {
		index  int
		wallet bool
	}{{walletIndex, true}, {categoryIndex, false}} {
		if candidate.index < 0 || candidate.index >= len(canceled.CancellationReasons) {
			continue
		}
		reason := canceled.CancellationReasons[candidate.index]
		if reason.Code != nil && *reason.Code == "ConditionalCheckFailed" {
			return candidate.wallet, true
		}
	}
	return false, false
}

type transactionCancellationClass uint8

const (
	cancellationPermanent transactionCancellationClass = iota
	cancellationRetryable
	cancellationThrottled
)

func classifyTransactionCancellation(err error) transactionCancellationClass {
	var canceled *types.TransactionCanceledException
	if !errors.As(err, &canceled) {
		return cancellationPermanent
	}

	retryable := false
	throttled := false
	for _, reason := range canceled.CancellationReasons {
		if reason.Code == nil {
			continue
		}
		switch *reason.Code {
		case "None":
		case "ConditionalCheckFailed", "TransactionConflict":
			retryable = true
		case "ThrottlingError", "ProvisionedThroughputExceeded":
			throttled = true
		default:
			return cancellationPermanent
		}
	}
	if throttled {
		return cancellationThrottled
	}
	if retryable {
		return cancellationRetryable
	}
	return cancellationPermanent
}

type transactionThrottleError struct {
	cause error
}

func (err transactionThrottleError) Error() string {
	return err.cause.Error()
}

func (err transactionThrottleError) Unwrap() error {
	return err.cause
}

func (transactionThrottleError) ErrorCode() string {
	return "ThrottlingException"
}

func entityKey(entityType EntityType, id string) string {
	return entityKeyBase + strings.ToUpper(string(entityType)) + "#" + id
}

func journalKey(revision int64) string {
	return fmt.Sprintf("%s%020d", journalPrefix, revision)
}

func receiptKey(operationID string) string {
	return receiptPrefix + operationID
}
