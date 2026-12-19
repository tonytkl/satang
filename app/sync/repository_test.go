package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tonytkl/satang/clients"
	"github.com/tonytkl/satang/utils"
)

type syncDynamoStub struct {
	items        map[string]any
	readErrors   map[string]error
	queryError   error
	writeBatches [][]clients.WriteOp
	writeErrors  []error
	writeErr     error
}

type dynamoClientOnly struct {
	clients.DynamoDBClient
}

type consistentDynamoClient struct {
	clients.DynamoDBClient
	clients.ConsistentReader
}

type transactionalDynamoClient struct {
	clients.DynamoDBClient
	clients.ConsistentReader
	clients.TransactionalWriter
}

func newSyncDynamoStub() *syncDynamoStub {
	return &syncDynamoStub{
		items:      make(map[string]any),
		readErrors: make(map[string]error),
	}
}

func (stub *syncDynamoStub) GetItemConsistent(_ context.Context, _ string, key map[string]any, out any) error {
	pk, sk := key["PK"].(string), key["SK"].(string)
	if err := stub.readErrors[sk]; err != nil {
		return err
	}
	item, ok := stub.items[itemKey(pk, sk)]
	if !ok {
		return clients.ErrItemNotFound
	}
	attributes, err := attributevalue.MarshalMap(item)
	if err != nil {
		return err
	}
	return attributevalue.UnmarshalMap(attributes, out)
}

func (stub *syncDynamoStub) QueryItemsConsistent(_ context.Context, _ string, _ string, values map[string]any, limit int32, out any) (bool, error) {
	if stub.queryError != nil {
		return false, stub.queryError
	}
	pk := values[":ownerPK"].(string)
	from, through := values[":from"].(string), values[":through"].(string)
	items := make([]journalItem, 0)
	for _, raw := range stub.items {
		item, ok := raw.(journalItem)
		if ok && item.PK == pk && item.SK >= from && item.SK <= through {
			items = append(items, item)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].SK < items[j].SK })
	if int32(len(items)) > limit {
		items = items[:limit]
	}
	attributes := make([]map[string]types.AttributeValue, 0, len(items))
	for _, item := range items {
		values, err := attributevalue.MarshalMap(item)
		if err != nil {
			return false, err
		}
		attributes = append(attributes, values)
	}
	return false, attributevalue.UnmarshalListOfMaps(attributes, out)
}

func (stub *syncDynamoStub) TransactWrite(_ context.Context, ops ...clients.WriteOp) error {
	batch := append([]clients.WriteOp(nil), ops...)
	stub.writeBatches = append(stub.writeBatches, batch)
	if len(stub.writeErrors) > 0 {
		err := stub.writeErrors[0]
		stub.writeErrors = stub.writeErrors[1:]
		return err
	}
	return stub.writeErr
}

func TestNewRepositoryRequiresSyncCapabilitiesAndTable(t *testing.T) {
	_, err := NewRepository(dynamoClientOnly{}, "items")
	require.EqualError(t, err, "sync repository requires strongly consistent DynamoDB reads")

	_, err = NewRepository(consistentDynamoClient{ConsistentReader: newSyncDynamoStub()}, "items")
	require.EqualError(t, err, "sync repository requires DynamoDB transactional writes")

	db := transactionalDynamoClient{
		ConsistentReader:    newSyncDynamoStub(),
		TransactionalWriter: newSyncDynamoStub(),
	}
	_, err = NewRepository(db, "  ")
	require.EqualError(t, err, "sync table name is required")

	repository, err := NewRepository(db, "items")
	require.NoError(t, err)
	assert.NotNil(t, repository)
}

func TestRevisionReturnsZeroWhenMissingAndRejectsInvalidReads(t *testing.T) {
	stub := newSyncDynamoStub()
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
	revision, err := repository.Revision(context.Background(), "owner-1")
	require.NoError(t, err)
	assert.Zero(t, revision)

	pk := utils.GetPartitionKey("USER", "owner-1")
	stub.items[itemKey(pk, revisionKeySK)] = revisionItem{PK: pk, SK: revisionKeySK, Revision: 8}
	revision, err = repository.Revision(context.Background(), "owner-1")
	require.NoError(t, err)
	assert.Equal(t, int64(8), revision)

	stub.items[itemKey(pk, revisionKeySK)] = revisionItem{PK: pk, SK: revisionKeySK, Revision: -1}
	_, err = repository.Revision(context.Background(), "owner-1")
	require.EqualError(t, err, "stored sync revision is invalid")

	stub.readErrors[revisionKeySK] = fmt.Errorf("read failed")
	_, err = repository.Revision(context.Background(), "owner-1")
	require.ErrorContains(t, err, "get sync revision: read failed")
}

func TestApplyTransactionAtomicallyChecksSyncReferencesAndWritesJournal(t *testing.T) {
	stub := newSyncDynamoStub()
	ownerID := "owner-1"
	pk := utils.GetPartitionKey("USER", ownerID)
	stub.items[itemKey(pk, entityKey(EntityWallet, testWalletID))] = syncItem{
		PK: pk, SK: entityKey(EntityWallet, testWalletID), OwnerID: ownerID,
		EntityType: EntityWallet, ID: testWalletID, Revision: 1,
	}
	stub.items[itemKey(pk, entityKey(EntityCategory, testCategoryID))] = syncItem{
		PK: pk, SK: entityKey(EntityCategory, testCategoryID), OwnerID: ownerID,
		EntityType: EntityCategory, ID: testCategoryID, Revision: 2, Deleted: true,
	}
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
	operation, err := prepareOperation(Operation{
		OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
		EntityType:  EntityTransaction,
		Action:      ActionUpsert,
		ID:          testTransactionID,
		UpdatedAt:   "2026-07-12T10:15:30Z",
		Record: json.RawMessage(`{"id":"` + testTransactionID + `","walletId":"` + testWalletID + `","walletName":"Daily",` +
			`"type":"EXPENSE","amount":42,"currency":"THB","categoryId":"` + testCategoryID + `","categoryName":"Food",` +
			`"date":"2026-07-12","createdAt":"2026-07-01T04:00:00Z"}`),
	})
	require.NoError(t, err)

	result, err := repository.Apply(context.Background(), ownerID, operation)
	require.NoError(t, err)
	assert.Equal(t, StatusAccepted, result.Status)
	assert.Equal(t, int64(1), result.Revision)
	require.Len(t, stub.writeBatches, 1)
	ops := stub.writeBatches[0]
	require.Len(t, ops, 6)
	assert.Equal(t, []clients.WriteKind{
		clients.WriteCheck,
		clients.WriteCheck,
		clients.WritePut,
		clients.WritePut,
		clients.WritePut,
		clients.WritePut,
	}, []clients.WriteKind{ops[0].Kind, ops[1].Kind, ops[2].Kind, ops[3].Kind, ops[4].Kind, ops[5].Kind})
	assert.Equal(t, entityKey(EntityWallet, testWalletID), ops[0].Key["SK"])
	assert.Equal(t, entityKey(EntityCategory, testCategoryID), ops[1].Key["SK"])
	assert.Equal(t, "attribute_exists(PK)", ops[0].Condition)
	assert.Equal(t, "attribute_exists(PK)", ops[1].Condition)

	item := ops[2].Item.(syncItem)
	assert.Equal(t, pk, item.PK)
	assert.Equal(t, ownerID, item.OwnerID)
	assert.Equal(t, "USER#owner-1#SYNC_TX", item.GSI1PK)
	assert.Equal(t, "USER#owner-1#SYNC_TX_WALLET#"+testWalletID, item.GSI2PK)
	assert.Equal(t, "USER#owner-1#SYNC_TX_CATEGORY#"+testCategoryID, item.GSI3PK)
	assert.Equal(t, int64(1), item.Revision)
	assert.Equal(t, journalKey(1), ops[4].Item.(journalItem).SK)
	assert.Equal(t, "attribute_not_exists(PK)", ops[5].Condition)
}

func TestApplyEqualTimestampReturnsAuthoritativeConflict(t *testing.T) {
	ownerID := "owner-1"
	pk, sk := utils.GetPartitionKey("USER", ownerID), entityKey(EntityWallet, testWalletID)
	currentTime := time.Date(2026, 7, 12, 10, 15, 30, 0, time.UTC)
	currentRecord, err := json.Marshal(WalletRecord{
		ID: testWalletID, Name: "Server name", Currency: "THB", Balance: 99,
		Type: "DEBIT", IsActive: true, CreatedAt: "2026-07-01T04:00:00Z",
	})
	require.NoError(t, err)
	stub := newSyncDynamoStub()
	stub.items[itemKey(pk, sk)] = syncItem{
		PK: pk, SK: sk, OwnerID: ownerID, EntityType: EntityWallet, ID: testWalletID,
		UpdatedAt: currentTime, Revision: 7, Data: string(currentRecord),
	}
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
	operation, err := prepareOperation(Operation{
		OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
		EntityType:  EntityWallet,
		Action:      ActionUpsert,
		ID:          testWalletID,
		UpdatedAt:   currentTime.Format(time.RFC3339),
		Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Client name","currency":"THB",` +
			`"balance":10,"type":"DEBIT","isActive":true,"createdAt":"2026-07-02T04:00:00Z"}`),
	})
	require.NoError(t, err)

	result, err := repository.Apply(context.Background(), ownerID, operation)
	require.NoError(t, err)
	assert.Equal(t, StatusConflict, result.Status)
	assert.Equal(t, int64(7), result.Revision)
	assert.Contains(t, string(result.Record), "Server name")
	require.Len(t, stub.writeBatches, 1)
	require.Len(t, stub.writeBatches[0], 2)
	assert.Equal(t, clients.WriteCheck, stub.writeBatches[0][0].Kind)
	assert.Equal(t, "Revision = :currentRevision", stub.writeBatches[0][0].Condition)
	assert.Equal(t, clients.WritePut, stub.writeBatches[0][1].Kind)
}

func TestApplyTombstoneCannotBeRestored(t *testing.T) {
	ownerID := "owner-1"
	pk, sk := utils.GetPartitionKey("USER", ownerID), entityKey(EntityWallet, testWalletID)
	stub := newSyncDynamoStub()
	stub.items[itemKey(pk, sk)] = syncItem{
		PK: pk, SK: sk, OwnerID: ownerID, EntityType: EntityWallet, ID: testWalletID,
		UpdatedAt: time.Date(2026, 7, 12, 10, 15, 30, 0, time.UTC), Revision: 3, Deleted: true,
	}
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
	operation, err := prepareOperation(Operation{
		OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
		EntityType:  EntityWallet,
		Action:      ActionUpsert,
		ID:          testWalletID,
		UpdatedAt:   "2026-07-13T10:15:30Z",
		Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Daily","currency":"THB",` +
			`"balance":10,"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
	})
	require.NoError(t, err)

	result, err := repository.Apply(context.Background(), ownerID, operation)
	require.NoError(t, err)
	assert.Equal(t, StatusRejected, result.Status)
	assert.Equal(t, "tombstone_permanent", result.Code)
	assert.Empty(t, stub.writeBatches)
}

func TestApplyStaleOrEqualUpsertAgainstTombstoneReturnsConflict(t *testing.T) {
	currentTime := time.Date(2026, 7, 12, 10, 15, 30, 0, time.UTC)
	tests := []struct {
		name      string
		updatedAt string
	}{
		{name: "older", updatedAt: currentTime.Add(-time.Second).Format(time.RFC3339)},
		{name: "equal", updatedAt: currentTime.Format(time.RFC3339)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ownerID := "owner-1"
			pk, sk := utils.GetPartitionKey("USER", ownerID), entityKey(EntityWallet, testWalletID)
			stub := newSyncDynamoStub()
			stub.items[itemKey(pk, sk)] = syncItem{
				PK: pk, SK: sk, OwnerID: ownerID, EntityType: EntityWallet, ID: testWalletID,
				UpdatedAt: currentTime, Revision: 3, Deleted: true,
			}
			repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
			operation, err := prepareOperation(Operation{
				OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
				EntityType:  EntityWallet,
				Action:      ActionUpsert,
				ID:          testWalletID,
				UpdatedAt:   test.updatedAt,
				Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Daily","currency":"THB",` +
					`"balance":10,"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
			})
			require.NoError(t, err)

			result, err := repository.Apply(context.Background(), ownerID, operation)
			require.NoError(t, err)
			assert.Equal(t, StatusConflict, result.Status)
			assert.Equal(t, int64(3), result.Revision)
			assert.True(t, result.Deleted)
			require.Len(t, stub.writeBatches, 1)
			require.Len(t, stub.writeBatches[0], 2)
		})
	}
}

func TestApplyCreatesPermanentTombstoneForUnknownID(t *testing.T) {
	stub := newSyncDynamoStub()
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
	operation, err := prepareOperation(Operation{
		OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
		EntityType:  EntityWallet,
		Action:      ActionDelete,
		ID:          testWalletID,
		UpdatedAt:   "2026-07-12T10:15:30Z",
	})
	require.NoError(t, err)

	result, err := repository.Apply(context.Background(), "owner-1", operation)
	require.NoError(t, err)
	assert.Equal(t, StatusAccepted, result.Status)
	assert.True(t, result.Deleted)
	require.Len(t, stub.writeBatches, 1)
	ops := stub.writeBatches[0]
	require.Len(t, ops, 4)
	item := ops[0].Item.(syncItem)
	assert.True(t, item.Deleted)
	assert.Empty(t, item.Data)
	journal := ops[2].Item.(journalItem)
	assert.True(t, journal.Deleted)
	assert.Empty(t, journal.Data)
}

func TestApplyUpdatesExistingEntityAndRevisionConditionally(t *testing.T) {
	ownerID := "owner-1"
	pk, sk := utils.GetPartitionKey("USER", ownerID), entityKey(EntityWallet, testWalletID)
	currentRecord, err := json.Marshal(WalletRecord{
		ID: testWalletID, Name: "Daily", Currency: "THB", Balance: 10,
		Type: "DEBIT", IsActive: true, CreatedAt: "2026-07-01T04:00:00Z",
	})
	require.NoError(t, err)
	stub := newSyncDynamoStub()
	stub.items[itemKey(pk, sk)] = syncItem{
		PK: pk, SK: sk, OwnerID: ownerID, EntityType: EntityWallet, ID: testWalletID,
		UpdatedAt: time.Date(2026, 7, 11, 10, 0, 0, 0, time.UTC), Revision: 5, Data: string(currentRecord),
	}
	stub.items[itemKey(pk, revisionKeySK)] = revisionItem{PK: pk, SK: revisionKeySK, Revision: 5}
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
	operation, err := prepareOperation(Operation{
		OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
		EntityType:  EntityWallet,
		Action:      ActionUpsert,
		ID:          testWalletID,
		UpdatedAt:   "2026-07-12T10:15:30Z",
		Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Updated","currency":"THB",` +
			`"balance":20,"type":"DEBIT","isActive":false,"createdAt":"2026-07-01T04:00:00Z"}`),
	})
	require.NoError(t, err)

	result, err := repository.Apply(context.Background(), ownerID, operation)
	require.NoError(t, err)
	assert.Equal(t, StatusAccepted, result.Status)
	assert.Equal(t, int64(6), result.Revision)
	require.Len(t, stub.writeBatches, 1)
	ops := stub.writeBatches[0]
	require.Len(t, ops, 4)
	assert.Equal(t, clients.WritePut, ops[0].Kind)
	assert.Equal(t, "Revision = :currentRevision", ops[0].Condition)
	assert.Equal(t, int64(5), ops[0].Values[":currentRevision"])
	assert.Equal(t, clients.WriteUpdate, ops[1].Kind)
	assert.Equal(t, "Revision = :currentRevision", ops[1].Condition)
	assert.Equal(t, int64(5), ops[1].Values[":currentRevision"])
	assert.Equal(t, int64(6), ops[1].Values[":nextRevision"])
}

func TestApplyRejectsChangingCreatedAt(t *testing.T) {
	ownerID := "owner-1"
	pk, sk := utils.GetPartitionKey("USER", ownerID), entityKey(EntityWallet, testWalletID)
	currentRecord, err := json.Marshal(WalletRecord{
		ID: testWalletID, Name: "Daily", Currency: "THB", Balance: 10,
		Type: "DEBIT", IsActive: true, CreatedAt: "2026-07-01T04:00:00Z",
	})
	require.NoError(t, err)
	stub := newSyncDynamoStub()
	stub.items[itemKey(pk, sk)] = syncItem{
		PK: pk, SK: sk, OwnerID: ownerID, EntityType: EntityWallet, ID: testWalletID,
		UpdatedAt: time.Date(2026, 7, 11, 10, 0, 0, 0, time.UTC), Revision: 5, Data: string(currentRecord),
	}
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
	operation, err := prepareOperation(Operation{
		OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
		EntityType:  EntityWallet,
		Action:      ActionUpsert,
		ID:          testWalletID,
		UpdatedAt:   "2026-07-12T10:15:30Z",
		Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Updated","currency":"THB",` +
			`"balance":20,"type":"DEBIT","isActive":false,"createdAt":"2026-07-02T04:00:00Z"}`),
	})
	require.NoError(t, err)

	result, err := repository.Apply(context.Background(), ownerID, operation)
	require.NoError(t, err)
	assert.Equal(t, StatusRejected, result.Status)
	assert.Equal(t, "created_at_immutable", result.Code)
	assert.Empty(t, stub.writeBatches)
}

func TestApplyStaleOrEqualUpsertWithChangedCreatedAtReturnsConflict(t *testing.T) {
	currentTime := time.Date(2026, 7, 12, 10, 15, 30, 0, time.UTC)
	tests := []struct {
		name      string
		updatedAt string
	}{
		{name: "older", updatedAt: currentTime.Add(-time.Second).Format(time.RFC3339)},
		{name: "equal", updatedAt: currentTime.Format(time.RFC3339)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ownerID := "owner-1"
			pk, sk := utils.GetPartitionKey("USER", ownerID), entityKey(EntityWallet, testWalletID)
			currentRecord, err := json.Marshal(WalletRecord{
				ID: testWalletID, Name: "Server", Currency: "THB", Balance: 99,
				Type: "DEBIT", IsActive: true, CreatedAt: "2026-07-01T04:00:00Z",
			})
			require.NoError(t, err)
			stub := newSyncDynamoStub()
			stub.items[itemKey(pk, sk)] = syncItem{
				PK: pk, SK: sk, OwnerID: ownerID, EntityType: EntityWallet, ID: testWalletID,
				UpdatedAt: currentTime, Revision: 7, Data: string(currentRecord),
			}
			repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
			operation, err := prepareOperation(Operation{
				OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
				EntityType:  EntityWallet,
				Action:      ActionUpsert,
				ID:          testWalletID,
				UpdatedAt:   test.updatedAt,
				Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Client","currency":"THB",` +
					`"balance":10,"type":"DEBIT","isActive":true,"createdAt":"2026-07-02T04:00:00Z"}`),
			})
			require.NoError(t, err)

			result, err := repository.Apply(context.Background(), ownerID, operation)
			require.NoError(t, err)
			assert.Equal(t, StatusConflict, result.Status)
			assert.Equal(t, int64(7), result.Revision)
			assert.Contains(t, string(result.Record), "Server")
			require.Len(t, stub.writeBatches, 1)
			require.Len(t, stub.writeBatches[0], 2)
		})
	}
}

func TestApplyRejectsInconsistentStoredEntityAndPropagatesReadErrors(t *testing.T) {
	operation, err := prepareOperation(Operation{
		OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
		EntityType:  EntityWallet,
		Action:      ActionUpsert,
		ID:          testWalletID,
		UpdatedAt:   "2026-07-12T10:15:30Z",
		Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Daily","currency":"THB",` +
			`"balance":20,"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
	})
	require.NoError(t, err)
	ownerID := "owner-1"
	pk, sk := utils.GetPartitionKey("USER", ownerID), entityKey(EntityWallet, testWalletID)
	tests := []struct {
		name    string
		stub    func() *syncDynamoStub
		wantErr string
	}{
		{
			name: "receipt read failure",
			stub: func() *syncDynamoStub {
				stub := newSyncDynamoStub()
				stub.readErrors[receiptKey(operation.Operation.OperationID)] = fmt.Errorf("receipt read failed")
				return stub
			},
			wantErr: "get sync operation receipt: receipt read failed",
		},
		{
			name: "entity read failure",
			stub: func() *syncDynamoStub {
				stub := newSyncDynamoStub()
				stub.readErrors[sk] = fmt.Errorf("entity read failed")
				return stub
			},
			wantErr: "get synchronized record: entity read failed",
		},
		{
			name: "entity owner mismatch",
			stub: func() *syncDynamoStub {
				stub := newSyncDynamoStub()
				stub.items[itemKey(pk, sk)] = syncItem{
					PK: pk, SK: sk, OwnerID: "owner-2", EntityType: EntityWallet,
					ID: testWalletID, Revision: 1,
				}
				return stub
			},
			wantErr: "stored synchronized record is inconsistent",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stub := test.stub()
			repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
			_, err := repository.Apply(context.Background(), ownerID, operation)
			require.ErrorContains(t, err, test.wantErr)
		})
	}
}

func TestApplyRetriesTransactionalContentionAndReturnsTerminalErrors(t *testing.T) {
	operation, err := prepareOperation(Operation{
		OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
		EntityType:  EntityWallet,
		Action:      ActionUpsert,
		ID:          testWalletID,
		UpdatedAt:   "2026-07-12T10:15:30Z",
		Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Daily","currency":"THB",` +
			`"balance":20,"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
	})
	require.NoError(t, err)

	t.Run("retry then succeed", func(t *testing.T) {
		stub := newSyncDynamoStub()
		stub.writeErrors = []error{dynamoCanceled("ConditionalCheckFailed", "conditional race"), nil}
		repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
		result, err := repository.Apply(context.Background(), "owner-1", operation)
		require.NoError(t, err)
		assert.Equal(t, StatusAccepted, result.Status)
		assert.Len(t, stub.writeBatches, 2)
	})

	t.Run("retry limit", func(t *testing.T) {
		stub := newSyncDynamoStub()
		for attempt := 0; attempt < maxWriteTries; attempt++ {
			message := "transaction conflict"
			if attempt == maxWriteTries-1 {
				message = "last transaction conflict"
			}
			stub.writeErrors = append(stub.writeErrors, dynamoCanceled("TransactionConflict", message))
		}
		repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
		_, err := repository.Apply(context.Background(), "owner-1", operation)
		require.ErrorContains(t, err, "sync write contention exceeded retry limit")
		require.ErrorContains(t, err, "last transaction conflict")
		assert.Len(t, stub.writeBatches, maxWriteTries)
	})

	t.Run("non-retryable write failure", func(t *testing.T) {
		stub := newSyncDynamoStub()
		stub.writeErr = fmt.Errorf("write failed")
		repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
		_, err := repository.Apply(context.Background(), "owner-1", operation)
		require.ErrorContains(t, err, "commit sync operation: write failed")
		assert.Len(t, stub.writeBatches, 1)
	})
}

func TestApplyRetriesConflictingReceiptWriteAndReportsReceiptFailure(t *testing.T) {
	ownerID := "owner-1"
	pk, sk := utils.GetPartitionKey("USER", ownerID), entityKey(EntityWallet, testWalletID)
	current := syncItem{
		PK: pk, SK: sk, OwnerID: ownerID, EntityType: EntityWallet, ID: testWalletID,
		UpdatedAt: time.Date(2026, 7, 12, 10, 15, 30, 0, time.UTC), Revision: 7,
		Data: `{"id":"` + testWalletID + `","name":"Server","currency":"THB","balance":99,` +
			`"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`,
	}
	operation, err := prepareOperation(Operation{
		OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
		EntityType:  EntityWallet,
		Action:      ActionUpsert,
		ID:          testWalletID,
		UpdatedAt:   "2026-07-12T10:15:30Z",
		Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Client","currency":"THB",` +
			`"balance":10,"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
	})
	require.NoError(t, err)

	t.Run("retry then report conflict", func(t *testing.T) {
		stub := newSyncDynamoStub()
		stub.items[itemKey(pk, sk)] = current
		stub.writeErrors = []error{dynamoCanceled("ConditionalCheckFailed", "conflict receipt race"), nil}
		repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
		result, err := repository.Apply(context.Background(), ownerID, operation)
		require.NoError(t, err)
		assert.Equal(t, StatusConflict, result.Status)
		assert.Len(t, stub.writeBatches, 2)
	})

	t.Run("retry limit preserves last cause", func(t *testing.T) {
		stub := newSyncDynamoStub()
		stub.items[itemKey(pk, sk)] = current
		for attempt := 0; attempt < maxWriteTries; attempt++ {
			message := "conditional conflict"
			if attempt == maxWriteTries-1 {
				message = "last conflict receipt race"
			}
			stub.writeErrors = append(stub.writeErrors, dynamoCanceled("ConditionalCheckFailed", message))
		}
		repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
		_, err := repository.Apply(context.Background(), ownerID, operation)
		require.ErrorContains(t, err, "sync write contention exceeded retry limit")
		require.ErrorContains(t, err, "last conflict receipt race")
		assert.Len(t, stub.writeBatches, maxWriteTries)
	})

	t.Run("malformed conflict result", func(t *testing.T) {
		stub := newSyncDynamoStub()
		current.Data = "invalid"
		stub.items[itemKey(pk, sk)] = current
		repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
		operation.Operation.Action = ActionDelete
		_, err := repository.Apply(context.Background(), ownerID, operation)
		require.ErrorContains(t, err, "marshal sync result receipt")
		assert.Empty(t, stub.writeBatches)
	})
}

func TestApplyClassifiesPermanentAndThrottledCancellationsOnBothWritePaths(t *testing.T) {
	operation, err := prepareOperation(Operation{
		OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
		EntityType:  EntityWallet,
		Action:      ActionUpsert,
		ID:          testWalletID,
		UpdatedAt:   "2026-07-12T10:15:30Z",
		Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Daily","currency":"THB",` +
			`"balance":20,"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
	})
	require.NoError(t, err)

	tests := []struct {
		name       string
		conflict   bool
		noReasons  bool
		code       string
		wantStatus int
		message    string
	}{
		{name: "cancellation without reasons", noReasons: true, wantStatus: 500, message: "reason unavailable"},
		{name: "accepted write validation failure", code: "ValidationError", wantStatus: 500, message: "invalid transaction expression"},
		{name: "accepted write throttled", code: "ThrottlingError", wantStatus: 429, message: "write throughput exceeded"},
		{name: "conflict receipt validation failure", conflict: true, code: "ValidationError", wantStatus: 500, message: "invalid transaction expression"},
		{name: "conflict receipt throttled", conflict: true, code: "ProvisionedThroughputExceeded", wantStatus: 429, message: "write throughput exceeded"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stub := newSyncDynamoStub()
			canceled := dynamoCanceled(test.code, test.message)
			if test.noReasons {
				canceled.CancellationReasons = nil
			}
			stub.writeErrors = []error{canceled}
			if test.conflict {
				ownerID := "owner-1"
				pk, sk := utils.GetPartitionKey("USER", ownerID), entityKey(EntityWallet, testWalletID)
				stub.items[itemKey(pk, sk)] = syncItem{
					PK: pk, SK: sk, OwnerID: ownerID, EntityType: EntityWallet, ID: testWalletID,
					UpdatedAt: operation.UpdatedAt, Revision: 7, Data: string(operation.Record),
				}
			}
			repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}

			_, err := repository.Apply(context.Background(), "owner-1", operation)
			require.ErrorContains(t, err, test.message)
			assert.Equal(t, test.wantStatus, utils.ErrorStatusCode(err))
			assert.Len(t, stub.writeBatches, 1)
		})
	}
}

func TestApplyRejectsMalformedPreparedRecordsAndReceipts(t *testing.T) {
	updatedAt := time.Date(2026, 7, 12, 10, 15, 30, 0, time.UTC)
	tests := []struct {
		name       string
		entityType EntityType
		id         string
		record     json.RawMessage
		wantErr    string
	}{
		{
			name:       "invalid wallet JSON result receipt",
			entityType: EntityWallet,
			id:         testWalletID,
			record:     json.RawMessage(`invalid`),
			wantErr:    "marshal sync result receipt",
		},
		{
			name:       "invalid transaction JSON",
			entityType: EntityTransaction,
			id:         testTransactionID,
			record:     json.RawMessage(`invalid`),
			wantErr:    "decode prepared transaction",
		},
		{
			name:       "invalid transaction date",
			entityType: EntityTransaction,
			id:         testTransactionID,
			record: json.RawMessage(`{"id":"` + testTransactionID + `","walletId":"` + testWalletID + `",` +
				`"type":"EXPENSE","amount":42,"currency":"THB","categoryId":"` + testCategoryID + `",` +
				`"date":"not-a-date","createdAt":"2026-07-01T04:00:00Z"}`),
			wantErr: "parse prepared transaction date",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stub := newSyncDynamoStub()
			repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
			operation := PreparedOperation{
				Operation: Operation{
					OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
					EntityType:  test.entityType,
					Action:      ActionUpsert,
					ID:          test.id,
				},
				UpdatedAt: updatedAt,
				Record:    test.record,
			}
			_, err := repository.Apply(context.Background(), "owner-1", operation)
			require.ErrorContains(t, err, test.wantErr)
			assert.Empty(t, stub.writeBatches)
		})
	}

	t.Run("malformed stored receipt", func(t *testing.T) {
		stub := newSyncDynamoStub()
		repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
		operation, err := prepareOperation(Operation{
			OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
			EntityType:  EntityWallet,
			Action:      ActionUpsert,
			ID:          testWalletID,
			UpdatedAt:   "2026-07-12T10:15:30Z",
			Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Daily","currency":"THB",` +
				`"balance":20,"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
		})
		require.NoError(t, err)
		fingerprint, err := operationFingerprint(operation)
		require.NoError(t, err)
		pk := utils.GetPartitionKey("USER", "owner-1")
		stub.items[itemKey(pk, receiptKey(operation.Operation.OperationID))] = receiptItem{
			PK: pk, SK: receiptKey(operation.Operation.OperationID),
			Fingerprint: fingerprint, Outcome: "not-json",
		}

		_, err = repository.Apply(context.Background(), "owner-1", operation)
		require.ErrorContains(t, err, "decode sync operation receipt")
	})
}

func TestCheckCreatedAtRejectsMalformedOrInvalidTimestamps(t *testing.T) {
	validCurrent := syncItem{Data: `{"createdAt":"2026-07-01T04:00:00Z"}`}
	validIncoming := json.RawMessage(`{"createdAt":"2026-07-01T04:00:00Z"}`)
	tests := []struct {
		name     string
		current  syncItem
		incoming json.RawMessage
		wantErr  string
	}{
		{
			name:     "invalid stored JSON",
			current:  syncItem{Data: "invalid"},
			incoming: validIncoming,
			wantErr:  "decode stored creation timestamp",
		},
		{
			name:     "invalid incoming JSON",
			current:  validCurrent,
			incoming: json.RawMessage("invalid"),
			wantErr:  "decode incoming creation timestamp",
		},
		{
			name:     "invalid stored timestamp",
			current:  syncItem{Data: `{"createdAt":"yesterday"}`},
			incoming: validIncoming,
			wantErr:  "stored creation timestamp is invalid",
		},
		{
			name:     "invalid incoming timestamp",
			current:  validCurrent,
			incoming: json.RawMessage(`{"createdAt":"yesterday"}`),
			wantErr:  "incoming creation timestamp is invalid",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := checkCreatedAt(test.current, test.incoming)
			require.ErrorContains(t, err, test.wantErr)
		})
	}
}

func TestApplyReplaysReceiptOnlyForSameOperationPayload(t *testing.T) {
	ownerID := "owner-1"
	stub := newSyncDynamoStub()
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
	operation, err := prepareOperation(Operation{
		OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
		EntityType:  EntityWallet,
		Action:      ActionUpsert,
		ID:          testWalletID,
		UpdatedAt:   "2026-07-12T10:15:30Z",
		Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Daily","currency":"THB",` +
			`"balance":10,"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
	})
	require.NoError(t, err)
	fingerprint, err := operationFingerprint(operation)
	require.NoError(t, err)
	want := MutationResult{
		OperationID: operation.Operation.OperationID,
		EntityType:  EntityWallet,
		ID:          testWalletID,
		Status:      StatusAccepted,
		Revision:    4,
	}
	outcome, err := json.Marshal(want)
	require.NoError(t, err)
	pk := utils.GetPartitionKey("USER", ownerID)
	stub.items[itemKey(pk, receiptKey(operation.Operation.OperationID))] = receiptItem{
		PK: pk, SK: receiptKey(operation.Operation.OperationID), OperationID: operation.Operation.OperationID,
		Fingerprint: fingerprint, Outcome: string(outcome),
	}

	got, err := repository.Apply(context.Background(), ownerID, operation)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Empty(t, stub.writeBatches)

	operation.UpdatedAt = operation.UpdatedAt.Add(time.Second)
	got, err = repository.Apply(context.Background(), ownerID, operation)
	require.NoError(t, err)
	assert.Equal(t, StatusRejected, got.Status)
	assert.Equal(t, "operation_id_reused", got.Code)
}

func TestChangesReadsOrderedJournalWithinRequestedRevisionRange(t *testing.T) {
	ownerID := "owner-1"
	pk := utils.GetPartitionKey("USER", ownerID)
	stub := newSyncDynamoStub()
	for revision := int64(1); revision <= 4; revision++ {
		item := journalItem{
			PK: pk, SK: journalKey(revision), OwnerID: ownerID,
			EntityType: EntityWallet, ID: testWalletID, Revision: revision,
		}
		stub.items[itemKey(pk, item.SK)] = item
	}
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}

	changes, err := repository.Changes(context.Background(), ownerID, 1, 4, 2)
	require.NoError(t, err)
	require.Len(t, changes, 2)
	assert.Equal(t, int64(2), changes[0].Revision)
	assert.Equal(t, int64(3), changes[1].Revision)
}

func TestChangesShortCircuitsEmptyRangeAndRejectsInvalidRanges(t *testing.T) {
	stub := newSyncDynamoStub()
	stub.queryError = fmt.Errorf("query should not run")
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
	changes, err := repository.Changes(context.Background(), "owner-1", 3, 3, 10)
	require.NoError(t, err)
	assert.Empty(t, changes)

	tests := []struct {
		name    string
		after   int64
		through int64
		limit   int32
	}{
		{name: "negative after", after: -1, through: 3, limit: 10},
		{name: "through before after", after: 3, through: 2, limit: 10},
		{name: "zero limit", after: 1, through: 3, limit: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := repository.Changes(context.Background(), "owner-1", test.after, test.through, test.limit)
			require.EqualError(t, err, "invalid sync journal range")
		})
	}
}

func TestChangesPropagatesQueryErrors(t *testing.T) {
	stub := newSyncDynamoStub()
	stub.queryError = fmt.Errorf("query failure")
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
	_, err := repository.Changes(context.Background(), "owner-1", 0, 1, 10)
	require.ErrorContains(t, err, "query sync journal: query failure")
}

func TestChangesRejectsInconsistentJournalRows(t *testing.T) {
	tests := []struct {
		name string
		item journalItem
	}{
		{
			name: "wrong owner",
			item: journalItem{
				PK: "USER#owner-1", SK: journalKey(2), OwnerID: "owner-2",
				EntityType: EntityWallet, ID: testWalletID, Revision: 2,
			},
		},
		{
			name: "revision gap",
			item: journalItem{
				PK: "USER#owner-1", SK: journalKey(3), OwnerID: "owner-1",
				EntityType: EntityWallet, ID: testWalletID, Revision: 3,
			},
		},
		{
			name: "sort key does not match revision",
			item: journalItem{
				PK: "USER#owner-1", SK: journalKey(3), OwnerID: "owner-1",
				EntityType: EntityWallet, ID: testWalletID, Revision: 2,
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stub := newSyncDynamoStub()
			stub.items[itemKey(test.item.PK, test.item.SK)] = test.item
			repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
			_, err := repository.Changes(context.Background(), "owner-1", 1, 3, 10)
			require.EqualError(t, err, "sync journal is incomplete or inconsistent")
		})
	}
}

func TestChangesPreservesTombstonesWithoutRecord(t *testing.T) {
	ownerID := "owner-1"
	pk := utils.GetPartitionKey("USER", ownerID)
	item := journalItem{
		PK: pk, SK: journalKey(1), OwnerID: ownerID, EntityType: EntityWallet,
		ID: testWalletID, Revision: 1, Deleted: true,
	}
	stub := newSyncDynamoStub()
	stub.items[itemKey(pk, item.SK)] = item
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}

	changes, err := repository.Changes(context.Background(), ownerID, 0, 1, 10)
	require.NoError(t, err)
	require.Len(t, changes, 1)
	assert.True(t, changes[0].Deleted)
	assert.Empty(t, changes[0].Record)
}

func itemKey(pk, sk string) string { return fmt.Sprintf("%s|%s", pk, sk) }

func dynamoCanceled(code, message string) *types.TransactionCanceledException {
	return &types.TransactionCanceledException{
		Message: aws.String(message),
		CancellationReasons: []types.CancellationReason{
			{Code: aws.String(code)},
		},
	}
}

func TestFailedReferenceCheckReturnsPerOperationRejection(t *testing.T) {
	stub := newSyncDynamoStub()
	stub.writeErr = &types.TransactionCanceledException{
		CancellationReasons: []types.CancellationReason{
			{Code: aws.String("None")},
			{Code: aws.String("ConditionalCheckFailed")},
			{Code: aws.String("None")},
		},
	}
	repository := &dynamoRepository{reader: stub, writer: stub, table: "items"}
	operation, err := prepareOperation(Operation{
		OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
		EntityType:  EntityTransaction,
		Action:      ActionUpsert,
		ID:          testTransactionID,
		UpdatedAt:   "2026-07-12T10:15:30Z",
		Record: json.RawMessage(`{"id":"` + testTransactionID + `","walletId":"` + testWalletID + `","walletName":"Daily","type":"EXPENSE",` +
			`"amount":42,"currency":"THB","categoryId":"` + testCategoryID + `","categoryName":"Food","date":"2026-07-12","createdAt":"2026-07-01T04:00:00Z"}`),
	})
	require.NoError(t, err)

	result, err := repository.Apply(context.Background(), "owner-1", operation)
	require.NoError(t, err)
	assert.Equal(t, StatusRejected, result.Status)
	assert.Equal(t, "unknown_reference", result.Code)
	assert.Contains(t, result.Message, "categoryId")
}
