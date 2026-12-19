package sync

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/tonytkl/satang/category"
	"github.com/tonytkl/satang/transaction"
	"github.com/tonytkl/satang/utils"
	"github.com/tonytkl/satang/wallet"
)

type service struct {
	repository Repository
}

// Service applies owner-scoped sync requests and returns mutation outcomes and remote changes.
type Service interface {
	// Sync validates and processes mutations before returning one bounded journal page.
	Sync(ctx context.Context, ownerID string, request Request) (Response, error)
}

// NewService constructs a sync service backed by the provided repository.
func NewService(repository Repository) Service {
	return &service{repository: repository}
}

// Sync orders dependent mutations and pins pull pagination to a fixed revision watermark.
func (service *service) Sync(ctx context.Context, ownerID string, request Request) (Response, error) {
	// Reject invalid envelopes and cursor state before applying any mutations.
	if strings.TrimSpace(ownerID) == "" {
		return Response{}, utils.ValidationError(errors.New("owner ID is required"))
	}
	if request.Version != ProtocolVersion {
		return Response{}, utils.ValidationError(fmt.Errorf("unsupported sync protocol version %d", request.Version))
	}
	if len(request.Operations) > MaxOperations {
		return Response{}, utils.ValidationError(fmt.Errorf("at most %d operations are allowed", MaxOperations))
	}
	if len(request.Cursor) > 2048 || len(request.Continuation) > 2048 {
		return Response{}, utils.ValidationError(errors.New("sync cursor is too large"))
	}

	// Normalize and deduplicate IDs before validating individual mutations.
	operations := append([]Operation(nil), request.Operations...)
	seenOperationIDs := make(map[string]struct{}, len(operations))
	for index := range operations {
		operationID, err := normalizeUUID(operations[index].OperationID)
		if err != nil {
			continue
		}
		if _, duplicate := seenOperationIDs[operationID]; duplicate {
			return Response{}, utils.ValidationError(fmt.Errorf("duplicate operationId %q", operationID))
		}
		seenOperationIDs[operationID] = struct{}{}
		operations[index].OperationID = operationID
	}

	initialRevision, err := service.repository.Revision(ctx, ownerID)
	if err != nil {
		return Response{}, fmt.Errorf("read current sync revision: %w", err)
	}
	// A continuation resumes its fixed watermark; it must not skip the durable cursor.
	baseRevision, err := decodeCursor(request.Cursor, ownerID, initialRevision)
	if err != nil {
		return Response{}, utils.ValidationError(err)
	}
	after := baseRevision
	var watermark int64
	if request.Continuation != "" {
		if request.Cursor == "" {
			return Response{}, utils.ValidationError(errors.New("continuation requires a durable cursor"))
		}
		state, err := decodeContinuation(request.Continuation, ownerID)
		if err != nil {
			return Response{}, utils.ValidationError(err)
		}
		if state.Cursor != baseRevision || state.Watermark > initialRevision ||
			state.After < baseRevision || state.After >= state.Watermark {
			return Response{}, utils.ValidationError(errors.New("invalid sync continuation state"))
		}
		after = state.After
		watermark = state.Watermark
	}

	type indexedOperation struct {
		index    int
		priority int
		prepared PreparedOperation
		err      error
	}
	// Process dependencies first but retain original indexes for response ordering.
	ordered := make([]indexedOperation, len(operations))
	for index, operation := range operations {
		prepared, err := prepareOperation(operation)
		ordered[index] = indexedOperation{
			index:    index,
			priority: entityPriority(operation.EntityType),
			prepared: prepared,
			err:      err,
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].priority < ordered[j].priority
	})

	results := make([]MutationResult, len(request.Operations))
	for _, entry := range ordered {
		if entry.err != nil {
			// A bad mutation is reported independently so valid operations can proceed.
			results[entry.index] = rejectedResult(operations[entry.index], "invalid_mutation", entry.err.Error())
			continue
		}
		result, err := service.repository.Apply(ctx, ownerID, entry.prepared)
		if err != nil {
			return Response{}, fmt.Errorf("apply sync operation %q: %w", entry.prepared.Operation.OperationID, err)
		}
		results[entry.index] = result
	}

	// New pulls include accepted pushes; resumed pulls keep their original upper bound.
	if request.Continuation == "" {
		watermark, err = service.repository.Revision(ctx, ownerID)
		if err != nil {
			return Response{}, fmt.Errorf("read sync revision watermark: %w", err)
		}
	}
	changes, err := service.repository.Changes(ctx, ownerID, after, watermark, MaxChangesPerPage)
	if err != nil {
		return Response{}, fmt.Errorf("read sync journal: %w", err)
	}
	// Never issue a cursor if the journal cannot account for the requested revision range.
	if int64(len(changes)) > watermark-after {
		return Response{}, errors.New("sync journal returned changes beyond its watermark")
	}
	if after < watermark && len(changes) == 0 {
		return Response{}, errors.New("sync journal is missing a revision")
	}

	response := Response{
		Version: ProtocolVersion,
		Results: results,
		Changes: changes,
	}
	if after+int64(len(changes)) < watermark {
		lastRevision := after + int64(len(changes))
		// Keep the durable cursor fixed until every page through the watermark is delivered.
		response.Cursor, err = encodeCursor(ownerID, baseRevision)
		if err != nil {
			return Response{}, fmt.Errorf("encode sync cursor: %w", err)
		}
		response.Continuation, err = encodeContinuation(continuationState{
			OwnerID:   ownerID,
			Cursor:    baseRevision,
			Watermark: watermark,
			After:     lastRevision,
		})
		if err != nil {
			return Response{}, fmt.Errorf("encode sync continuation: %w", err)
		}
		return response, nil
	}

	response.Cursor, err = encodeCursor(ownerID, watermark)
	if err != nil {
		return Response{}, fmt.Errorf("encode sync cursor: %w", err)
	}
	return response, nil
}

func prepareOperation(operation Operation) (PreparedOperation, error) {
	operationID, err := normalizeUUID(operation.OperationID)
	if err != nil {
		return PreparedOperation{}, fmt.Errorf("operationId must be a UUID")
	}
	id, err := normalizeUUID(operation.ID)
	if err != nil {
		return PreparedOperation{}, errors.New("id must be a UUID")
	}
	operation.OperationID = operationID
	operation.ID = id

	updatedAt, err := parseUTCTimestamp(operation.UpdatedAt)
	if err != nil {
		return PreparedOperation{}, fmt.Errorf("updatedAt must be an RFC3339 UTC timestamp")
	}
	prepared := PreparedOperation{Operation: operation, UpdatedAt: updatedAt}
	switch operation.EntityType {
	case EntityWallet, EntityCategory, EntityTransaction:
	default:
		return PreparedOperation{}, errors.New("entityType must be wallet, category, or transaction")
	}
	switch operation.Action {
	case ActionDelete:
		if len(operation.Record) != 0 {
			return PreparedOperation{}, errors.New("delete operations must not include a record")
		}
	case ActionUpsert:
		if len(operation.Record) == 0 || bytes.Equal(bytes.TrimSpace(operation.Record), []byte("null")) {
			return PreparedOperation{}, errors.New("upsert operations require a record")
		}
		if len(operation.Record) > MaxRecordBytes {
			return PreparedOperation{}, fmt.Errorf("record must not exceed %d bytes", MaxRecordBytes)
		}
		record, err := prepareRecord(operation.EntityType, id, operation.Record)
		if err != nil {
			return PreparedOperation{}, err
		}
		prepared.Record = record
	default:
		return PreparedOperation{}, errors.New("action must be upsert or delete")
	}
	return prepared, nil
}

func prepareRecord(entityType EntityType, expectedID string, raw json.RawMessage) (json.RawMessage, error) {
	switch entityType {
	case EntityWallet:
		if err := requireRecordFields(raw, "id", "name", "currency", "balance", "type", "isActive", "createdAt"); err != nil {
			return nil, err
		}
		var record WalletRecord
		if err := decodeStrict(raw, &record, []string{
			"id", "name", "currency", "balance", "type", "isActive", "createdAt",
		}); err != nil {
			return nil, fmt.Errorf("invalid wallet record: %w", err)
		}
		if err := validateRecordID(record.ID, expectedID); err != nil {
			return nil, err
		}
		record.ID = expectedID
		if !validText(record.Name, 256) {
			return nil, errors.New("wallet name must contain 1 to 256 characters")
		}
		if !validText(record.Currency, 16) {
			return nil, errors.New("wallet currency must contain 1 to 16 characters")
		}
		if math.IsNaN(record.Balance) || math.IsInf(record.Balance, 0) {
			return nil, errors.New("wallet balance must be finite")
		}
		record.Type = strings.ToUpper(strings.TrimSpace(record.Type))
		if record.Type != string(wallet.WalletTypeDebit) &&
			record.Type != string(wallet.WalletTypeCredit) &&
			record.Type != string(wallet.WalletTypeInvestment) {
			return nil, errors.New("wallet type must be DEBIT, CREDIT, or INVESTMENT")
		}
		createdAt, err := normalizeUTCTimestamp(record.CreatedAt)
		if err != nil {
			return nil, err
		}
		record.CreatedAt = createdAt
		return json.Marshal(record)
	case EntityCategory:
		if err := requireRecordFields(raw, "id", "name", "type", "isActive", "createdAt"); err != nil {
			return nil, err
		}
		var record CategoryRecord
		if err := decodeStrict(raw, &record, []string{
			"id", "name", "type", "isActive", "createdAt",
		}); err != nil {
			return nil, fmt.Errorf("invalid category record: %w", err)
		}
		if err := validateRecordID(record.ID, expectedID); err != nil {
			return nil, err
		}
		record.ID = expectedID
		if !validText(record.Name, 256) {
			return nil, errors.New("category name must contain 1 to 256 characters")
		}
		record.Type = strings.ToUpper(strings.TrimSpace(record.Type))
		if record.Type != string(category.CategoryTypeIncome) &&
			record.Type != string(category.CategoryTypeExpense) &&
			record.Type != string(category.CategoryTypeTransfer) {
			return nil, errors.New("category type must be INCOME, EXPENSE, or TRANSFER")
		}
		createdAt, err := normalizeUTCTimestamp(record.CreatedAt)
		if err != nil {
			return nil, err
		}
		record.CreatedAt = createdAt
		return json.Marshal(record)
	case EntityTransaction:
		if err := requireRecordFields(raw, "id", "walletId", "walletName", "type", "amount", "currency", "categoryId", "categoryName", "date", "createdAt"); err != nil {
			return nil, err
		}
		var record TransactionRecord
		if err := decodeStrict(raw, &record, []string{
			"id", "walletId", "walletName", "type", "amount", "currency",
			"categoryId", "categoryName", "description", "imageUrl", "date", "createdAt",
		}); err != nil {
			return nil, fmt.Errorf("invalid transaction record: %w", err)
		}
		if err := validateRecordID(record.ID, expectedID); err != nil {
			return nil, err
		}
		record.ID = expectedID
		walletID, err := normalizeUUID(record.WalletID)
		if err != nil {
			return nil, errors.New("transaction walletId must be a UUID")
		}
		categoryID, err := normalizeUUID(record.CategoryID)
		if err != nil {
			return nil, errors.New("transaction categoryId must be a UUID")
		}
		record.WalletID = walletID
		record.CategoryID = categoryID
		if record.WalletName != "" && !validText(record.WalletName, 256) {
			return nil, errors.New("transaction walletName must not exceed 256 characters")
		}
		if record.CategoryName != "" && !validText(record.CategoryName, 256) {
			return nil, errors.New("transaction categoryName must not exceed 256 characters")
		}
		if math.IsNaN(record.Amount) || math.IsInf(record.Amount, 0) || record.Amount == 0 {
			return nil, errors.New("transaction amount must be finite and non-zero")
		}
		record.Type = strings.ToUpper(strings.TrimSpace(record.Type))
		if record.Type != string(transaction.TransactionTypeIncome) &&
			record.Type != string(transaction.TransactionTypeExpense) &&
			record.Type != string(transaction.TransactionTypeTransfer) {
			return nil, errors.New("transaction type must be INCOME, EXPENSE, or TRANSFER")
		}
		transactionDate, err := utils.ParseDate(record.Date)
		if err != nil {
			return nil, errors.New("transaction date must be RFC3339 or YYYY-MM-DD")
		}
		canonicalDate := transactionDate.UTC().Format(time.RFC3339Nano)
		roundTrippedDate, err := utils.ParseDate(canonicalDate)
		if err != nil || !roundTrippedDate.Equal(transactionDate.UTC()) {
			return nil, errors.New("transaction date must be RFC3339 or YYYY-MM-DD")
		}
		record.Date = canonicalDate
		if !validText(record.Currency, 16) {
			return nil, errors.New("transaction currency must contain 1 to 16 characters")
		}
		if err := transaction.ValidateTransaction(&transaction.Transaction{
			WalletID:   record.WalletID,
			CategoryID: record.CategoryID,
			Type:       transaction.TransactionType(record.Type),
			Amount:     record.Amount,
			Currency:   record.Currency,
			Date:       transactionDate,
		}); err != nil {
			return nil, err
		}
		createdAt, err := normalizeUTCTimestamp(record.CreatedAt)
		if err != nil {
			return nil, err
		}
		record.CreatedAt = createdAt
		return json.Marshal(record)
	default:
		return nil, errors.New("unsupported entityType")
	}
}

func requireRecordFields(raw []byte, fields ...string) error {
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil || values == nil {
		return errors.New("record must be a JSON object")
	}
	for _, field := range fields {
		value, ok := values[field]
		if !ok || len(value) == 0 || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return fmt.Errorf("record field %q is required", field)
		}
	}
	return nil
}

func decodeStrict(raw []byte, target any, allowedFields []string) error {
	var fields map[string]json.RawMessage
	fieldDecoder := json.NewDecoder(bytes.NewReader(raw))
	if err := fieldDecoder.Decode(&fields); err != nil {
		return err
	}
	allowed := make(map[string]struct{}, len(allowedFields))
	for _, field := range allowedFields {
		allowed[field] = struct{}{}
	}
	for field := range fields {
		if _, ok := allowed[field]; !ok {
			return fmt.Errorf("json: unknown field %q", field)
		}
	}

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("record contains trailing JSON")
	}
	return nil
}

func validateRecordID(recordID, expectedID string) error {
	id, err := normalizeUUID(recordID)
	if err != nil {
		return errors.New("record id must be a UUID")
	}
	if id != expectedID {
		return errors.New("record id must match id")
	}
	return nil
}

func parseUTCTimestamp(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || parsed.IsZero() {
		return time.Time{}, errors.New("invalid timestamp")
	}
	_, offset := parsed.Zone()
	if offset != 0 || (!strings.HasSuffix(value, "Z") && !strings.HasSuffix(value, "+00:00")) {
		return time.Time{}, errors.New("timestamp must be UTC")
	}
	return parsed.UTC(), nil
}

func normalizeUTCTimestamp(value string) (string, error) {
	parsed, err := parseUTCTimestamp(value)
	if err != nil {
		return "", errors.New("createdAt must be an RFC3339 UTC timestamp")
	}
	return parsed.Format(time.RFC3339Nano), nil
}

func normalizeUUID(value string) (string, error) {
	parsed, err := uuid.Parse(value)
	if err != nil || len(value) != 36 || !strings.EqualFold(value, parsed.String()) {
		return "", errors.New("invalid UUID")
	}
	return parsed.String(), nil
}

func validText(value string, max int) bool {
	return strings.TrimSpace(value) != "" && utf8.RuneCountInString(value) <= max
}

func entityPriority(entityType EntityType) int {
	switch entityType {
	case EntityWallet:
		return 0
	case EntityCategory:
		return 1
	case EntityTransaction:
		return 2
	default:
		return 3
	}
}

func rejectedResult(operation Operation, code, message string) MutationResult {
	return MutationResult{
		OperationID: operation.OperationID,
		EntityType:  operation.EntityType,
		ID:          operation.ID,
		Status:      StatusRejected,
		Code:        code,
		Message:     message,
	}
}

type cursorState struct {
	Version  int    `json:"v"`
	OwnerID  string `json:"o"`
	Revision int64  `json:"r"`
}

type continuationState struct {
	Version   int    `json:"v"`
	OwnerID   string `json:"o"`
	Cursor    int64  `json:"c"`
	Watermark int64  `json:"w"`
	After     int64  `json:"a"`
}

func encodeCursor(ownerID string, revision int64) (string, error) {
	payload, err := json.Marshal(cursorState{Version: ProtocolVersion, OwnerID: ownerID, Revision: revision})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(payload), nil
}

func decodeCursor(token, ownerID string, currentRevision int64) (int64, error) {
	if token == "" {
		return 0, nil
	}
	var state cursorState
	if err := decodeToken(token, &state); err != nil {
		return 0, errors.New("invalid sync cursor")
	}
	if state.Version != ProtocolVersion || state.OwnerID != ownerID || state.Revision < 0 || state.Revision > currentRevision {
		return 0, errors.New("sync cursor does not match the authenticated account or current revision")
	}
	return state.Revision, nil
}

func encodeContinuation(state continuationState) (string, error) {
	state.Version = ProtocolVersion
	payload, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(payload), nil
}

func decodeContinuation(token, ownerID string) (continuationState, error) {
	var state continuationState
	if err := decodeToken(token, &state); err != nil {
		return state, errors.New("invalid sync continuation")
	}
	if state.Version != ProtocolVersion || state.OwnerID != ownerID || state.Cursor < 0 ||
		state.Watermark < 0 || state.After < 0 {
		return state, errors.New("sync continuation does not match the authenticated account")
	}
	return state, nil
}

func decodeToken(token string, target any) error {
	payload, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("token contains trailing JSON")
	}
	return nil
}
