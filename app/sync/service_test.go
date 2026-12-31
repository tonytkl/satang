package sync

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tonytkl/satang/utils"
)

const (
	testWalletID      = "fd610d5b-e4ee-45af-bbb9-2e371b0f8ab8"
	testCategoryID    = "320e69a0-9587-45af-b17b-8ee8eed2606c"
	testTransactionID = "504621f9-48e8-47d8-a8bc-9d8e6e60f2e7"
)

func validWalletOperation(id, operationID string) Operation {
	return Operation{
		OperationID: operationID,
		EntityType:  EntityWallet,
		Action:      ActionUpsert,
		ID:          id,
		UpdatedAt:   "2026-07-12T10:15:30Z",
		Record: json.RawMessage(`{"id":"` + id + `","name":"Daily","currency":"THB",` +
			`"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
	}
}

type serviceRepositoryStub struct {
	revision         int64
	revisionCalls    int
	revisionErrors   map[int]error
	applyError       error
	changesError     error
	overrideChanges  []Change
	useChangesResult bool
	applied          []PreparedOperation
	changes          []Change
}

func (stub *serviceRepositoryStub) Apply(_ context.Context, _ string, operation PreparedOperation) (MutationResult, error) {
	if stub.applyError != nil {
		return MutationResult{}, stub.applyError
	}
	stub.applied = append(stub.applied, operation)
	stub.revision++
	stub.changes = append(stub.changes, Change{
		Revision:   stub.revision,
		EntityType: operation.Operation.EntityType,
		ID:         operation.Operation.ID,
		UpdatedAt:  operation.UpdatedAt,
		Deleted:    operation.Operation.Action == ActionDelete,
		Record:     operation.Record,
	})
	return MutationResult{
		OperationID: operation.Operation.OperationID,
		EntityType:  operation.Operation.EntityType,
		ID:          operation.Operation.ID,
		Status:      StatusAccepted,
		Revision:    stub.revision,
	}, nil
}

func (stub *serviceRepositoryStub) Revision(context.Context, string) (int64, error) {
	stub.revisionCalls++
	if err := stub.revisionErrors[stub.revisionCalls]; err != nil {
		return 0, err
	}
	return stub.revision, nil
}

func (stub *serviceRepositoryStub) Changes(_ context.Context, _ string, after, through int64, limit int32) ([]Change, error) {
	if stub.changesError != nil {
		return nil, stub.changesError
	}
	if stub.useChangesResult {
		return stub.overrideChanges, nil
	}
	page := make([]Change, 0, limit)
	for _, change := range stub.changes {
		if change.Revision > after && change.Revision <= through {
			page = append(page, change)
			if int32(len(page)) == limit {
				break
			}
		}
	}
	return page, nil
}

func TestSyncOrdersDependenciesAndKeepsResultOrder(t *testing.T) {
	repository := &serviceRepositoryStub{}
	service := NewService(repository)
	transactionRecord := `{"id":"` + testTransactionID + `","walletId":"` + testWalletID + `","walletName":"Daily","type":"expense","amount":42,"currency":"THB","categoryId":"` + testCategoryID + `","categoryName":"Food","date":"2026-07-12","createdAt":"2026-07-01T04:00:00Z"}`
	response, err := service.Sync(context.Background(), "owner-1", Request{
		Version: ProtocolVersion,
		Operations: []Operation{
			{
				OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
				EntityType:  EntityTransaction,
				Action:      ActionUpsert,
				ID:          testTransactionID,
				UpdatedAt:   "2026-07-12T10:15:30Z",
				Record:      json.RawMessage(transactionRecord),
			},
			{
				OperationID: "45a1535d-f6e2-459b-818c-08c2395a78c0",
				EntityType:  EntityWallet,
				Action:      ActionUpsert,
				ID:          testWalletID,
				UpdatedAt:   "2026-07-12T10:15:31Z",
				Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Daily","currency":"THB",` +
					`"type":"debit","isActive":false,"createdAt":"2026-07-01T04:00:00Z"}`),
			},
			{
				OperationID: "02b6fb3a-e677-49fb-9d54-70b4f5518c9a",
				EntityType:  EntityCategory,
				Action:      ActionUpsert,
				ID:          testCategoryID,
				UpdatedAt:   "2026-07-12T10:15:32Z",
				Record: json.RawMessage(`{"id":"` + testCategoryID + `","name":"Food","type":"expense",` +
					`"isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
			},
		},
	})

	require.NoError(t, err)
	require.Len(t, repository.applied, 3)
	assert.Equal(t, []EntityType{EntityWallet, EntityCategory, EntityTransaction}, []EntityType{
		repository.applied[0].Operation.EntityType,
		repository.applied[1].Operation.EntityType,
		repository.applied[2].Operation.EntityType,
	})
	require.Len(t, response.Results, 3)
	assert.Equal(t, EntityTransaction, response.Results[0].EntityType)
	assert.Equal(t, EntityWallet, response.Results[1].EntityType)
	assert.Equal(t, EntityCategory, response.Results[2].EntityType)
	assert.Contains(t, string(repository.applied[0].Record), `"type":"DEBIT"`)
}

func TestMutationResultAlwaysIncludesDeleted(t *testing.T) {
	encoded, err := json.Marshal(MutationResult{
		OperationID: "45a1535d-f6e2-459b-818c-08c2395a78c0",
		EntityType:  EntityWallet,
		ID:          testWalletID,
		Status:      StatusAccepted,
		UpdatedAt:   timePtr(time.Date(2026, 7, 12, 10, 15, 30, 0, time.UTC)),
		Revision:    1,
		Deleted:     false,
		Record:      json.RawMessage(`{"id":"` + testWalletID + `"}`),
	})

	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"deleted":false`)
}

func timePtr(value time.Time) *time.Time {
	return &value
}

func TestSyncRejectsMalformedRecordWithoutBlockingOtherOperations(t *testing.T) {
	repository := &serviceRepositoryStub{}
	service := NewService(repository)
	response, err := service.Sync(context.Background(), "owner-1", Request{
		Version: ProtocolVersion,
		Operations: []Operation{
			{
				OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
				EntityType:  EntityWallet,
				Action:      ActionUpsert,
				ID:          testWalletID,
				UpdatedAt:   "2026-07-12T10:15:30+07:00",
				Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Daily","currency":"THB",` +
					`"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
			},
			{
				OperationID: "45a1535d-f6e2-459b-818c-08c2395a78c0",
				EntityType:  EntityWallet,
				Action:      ActionUpsert,
				ID:          "fd610d5b-e4ee-45af-bbb9-2e371b0f8ab9",
				UpdatedAt:   "2026-07-12T10:15:31Z",
				Record:      json.RawMessage(`{"id":"fd610d5b-e4ee-45af-bbb9-2e371b0f8ab9","name":"Daily","type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
			},
			{
				OperationID: "02b6fb3a-e677-49fb-9d54-70b4f5518c9a",
				EntityType:  EntityWallet,
				Action:      ActionUpsert,
				ID:          testWalletID,
				UpdatedAt:   "2026-07-12T10:15:32Z",
				Record: json.RawMessage(`{"id":"` + testWalletID + `","name":"Daily","currency":"THB",` +
					`"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
			},
		},
	})

	require.NoError(t, err)
	require.Len(t, response.Results, 3)
	assert.Equal(t, StatusRejected, response.Results[0].Status)
	assert.Equal(t, "invalid_mutation", response.Results[0].Code)
	assert.Equal(t, StatusRejected, response.Results[1].Status)
	assert.Equal(t, StatusAccepted, response.Results[2].Status)
	require.Len(t, repository.applied, 1)
}

func TestSyncRejectsUnroundtrippableTransactionDateBeforeApplyingIt(t *testing.T) {
	walletOperation := validWalletOperation(testWalletID, "df120446-bf16-476e-bac1-3a59b622615f")
	transactionOperation := Operation{
		OperationID: "45a1535d-f6e2-459b-818c-08c2395a78c0",
		EntityType:  EntityTransaction,
		Action:      ActionUpsert,
		ID:          testTransactionID,
		UpdatedAt:   "2026-07-12T10:15:30Z",
		Record: json.RawMessage(`{"id":"` + testTransactionID + `","walletId":"` + testWalletID + `","walletName":"Daily",` +
			`"type":"expense","amount":42,"currency":"THB","categoryId":"` + testCategoryID + `","categoryName":"Food",` +
			`"date":"9999-12-31T23:00:00-01:00","createdAt":"2026-07-01T04:00:00Z"}`),
	}
	repository := &serviceRepositoryStub{}

	response, err := NewService(repository).Sync(context.Background(), "owner-1", Request{
		Version:    ProtocolVersion,
		Operations: []Operation{walletOperation, transactionOperation},
	})
	require.NoError(t, err)
	require.Len(t, response.Results, 2)
	assert.Equal(t, StatusAccepted, response.Results[0].Status)
	assert.Equal(t, StatusRejected, response.Results[1].Status)
	assert.Equal(t, "invalid_mutation", response.Results[1].Code)
	assert.Contains(t, response.Results[1].Message, "transaction date must be RFC3339 or YYYY-MM-DD")
	require.Len(t, repository.applied, 1)
	assert.Equal(t, testWalletID, repository.applied[0].Operation.ID)
}

func TestSyncPagesThroughFixedWatermark(t *testing.T) {
	changes := make([]Change, 15)
	for index := range changes {
		changes[index] = Change{Revision: int64(index + 1), EntityType: EntityWallet, ID: testWalletID}
	}
	repository := &serviceRepositoryStub{revision: 15, changes: changes}
	service := NewService(repository)
	first, err := service.Sync(context.Background(), "owner-1", Request{Version: ProtocolVersion})
	require.NoError(t, err)
	require.Len(t, first.Changes, MaxChangesPerPage)
	require.NotEmpty(t, first.Continuation)
	assert.NotEmpty(t, first.Cursor)
	assert.Equal(t, int64(10), first.Changes[len(first.Changes)-1].Revision)

	repository.revision = 16
	repository.changes = append(repository.changes, Change{Revision: 16, EntityType: EntityCategory, ID: testCategoryID})
	second, err := service.Sync(context.Background(), "owner-1", Request{
		Version:      ProtocolVersion,
		Cursor:       first.Cursor,
		Continuation: first.Continuation,
	})
	require.NoError(t, err)
	require.Len(t, second.Changes, 5)
	assert.Empty(t, second.Continuation)
	assert.Equal(t, int64(15), second.Changes[len(second.Changes)-1].Revision)

	next, err := service.Sync(context.Background(), "owner-1", Request{Version: ProtocolVersion, Cursor: second.Cursor})
	require.NoError(t, err)
	require.Len(t, next.Changes, 1)
	assert.Equal(t, int64(16), next.Changes[0].Revision)
}

func TestSyncRejectsCursorFromAnotherOwner(t *testing.T) {
	service := NewService(&serviceRepositoryStub{revision: 5})
	cursor, err := encodeCursor("owner-2", 1)
	require.NoError(t, err)
	_, err = service.Sync(context.Background(), "owner-1", Request{
		Version: ProtocolVersion,
		Cursor:  cursor,
	})
	require.Error(t, err)
	assert.Equal(t, 400, utils.ErrorStatusCode(err))
}

func TestSyncRejectsInvalidRequestBeforeRepositoryAccess(t *testing.T) {
	tests := []struct {
		name    string
		ownerID string
		request Request
	}{
		{
			name:    "missing owner",
			ownerID: " ",
			request: Request{Version: ProtocolVersion},
		},
		{
			name:    "unsupported version",
			ownerID: "owner-1",
			request: Request{Version: ProtocolVersion + 1},
		},
		{
			name:    "too many operations",
			ownerID: "owner-1",
			request: Request{Version: ProtocolVersion, Operations: make([]Operation, MaxOperations+1)},
		},
		{
			name:    "oversized cursor",
			ownerID: "owner-1",
			request: Request{Version: ProtocolVersion, Cursor: strings.Repeat("x", 2049)},
		},
		{
			name:    "oversized continuation",
			ownerID: "owner-1",
			request: Request{Version: ProtocolVersion, Continuation: strings.Repeat("x", 2049)},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repository := &serviceRepositoryStub{}
			_, err := NewService(repository).Sync(context.Background(), test.ownerID, test.request)
			require.Error(t, err)
			assert.Equal(t, 400, utils.ErrorStatusCode(err))
			assert.Zero(t, repository.revisionCalls)
		})
	}
}

func TestSyncRejectsInvalidCursorAndContinuationState(t *testing.T) {
	cursorAtThree, err := encodeCursor("owner-1", 3)
	require.NoError(t, err)
	makeContinuation := func(ownerID string, cursor, watermark, after int64) string {
		token, err := encodeContinuation(continuationState{
			OwnerID: ownerID, Cursor: cursor, Watermark: watermark, After: after,
		})
		require.NoError(t, err)
		return token
	}
	tests := []struct {
		name    string
		cursor  string
		cont    string
		wantErr string
	}{
		{name: "malformed cursor", cursor: "not-a-token", wantErr: "invalid sync cursor"},
		{name: "future cursor", cursor: func() string {
			token, _ := encodeCursor("owner-1", 11)
			return token
		}(), wantErr: "current revision"},
		{name: "continuation without cursor", cont: "ignored", wantErr: "continuation requires"},
		{name: "malformed continuation", cursor: cursorAtThree, cont: "not-a-token", wantErr: "invalid sync continuation"},
		{name: "continuation from another owner", cursor: cursorAtThree, cont: makeContinuation("owner-2", 3, 5, 4), wantErr: "authenticated account"},
		{name: "continuation cursor mismatch", cursor: cursorAtThree, cont: makeContinuation("owner-1", 2, 5, 4), wantErr: "invalid sync continuation state"},
		{name: "continuation watermark in future", cursor: cursorAtThree, cont: makeContinuation("owner-1", 3, 11, 4), wantErr: "invalid sync continuation state"},
		{name: "continuation before durable cursor", cursor: cursorAtThree, cont: makeContinuation("owner-1", 3, 5, 2), wantErr: "invalid sync continuation state"},
		{name: "continuation at watermark", cursor: cursorAtThree, cont: makeContinuation("owner-1", 3, 5, 5), wantErr: "invalid sync continuation state"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := Request{Version: ProtocolVersion, Cursor: test.cursor, Continuation: test.cont}
			_, err := NewService(&serviceRepositoryStub{revision: 10}).Sync(context.Background(), "owner-1", request)
			require.Error(t, err)
			assert.Equal(t, 400, utils.ErrorStatusCode(err))
			assert.Contains(t, err.Error(), test.wantErr)
		})
	}
}

func TestSyncRejectsDuplicateOperationIDs(t *testing.T) {
	first := validWalletOperation(testWalletID, "df120446-bf16-476e-bac1-3a59b622615f")
	second := validWalletOperation("fd610d5b-e4ee-45af-bbb9-2e371b0f8ab9", first.OperationID)
	repository := &serviceRepositoryStub{}
	_, err := NewService(repository).Sync(context.Background(), "owner-1", Request{
		Version: ProtocolVersion,
		Operations: []Operation{
			first,
			second,
		},
	})
	require.Error(t, err)
	assert.Equal(t, 400, utils.ErrorStatusCode(err))
	assert.Contains(t, err.Error(), "duplicate operationId")
	assert.Empty(t, repository.applied)
}

func TestSyncRejectsDuplicateOperationIDsRegardlessOfMutationValidation(t *testing.T) {
	operationID := "df120446-bf16-476e-bac1-3a59b622615f"
	valid := validWalletOperation(testWalletID, operationID)
	malformed := validWalletOperation("fd610d5b-e4ee-45af-bbb9-2e371b0f8ab9", strings.ToUpper(operationID))
	malformed.Record = json.RawMessage(`{"id":"fd610d5b-e4ee-45af-bbb9-2e371b0f8ab9","name":"Incomplete"}`)
	tests := []struct {
		name       string
		operations []Operation
	}{
		{name: "malformed operation first", operations: []Operation{malformed, valid}},
		{name: "malformed operation second", operations: []Operation{valid, malformed}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repository := &serviceRepositoryStub{}
			_, err := NewService(repository).Sync(context.Background(), "owner-1", Request{
				Version:    ProtocolVersion,
				Operations: test.operations,
			})
			require.Error(t, err)
			assert.Equal(t, 400, utils.ErrorStatusCode(err))
			assert.Contains(t, err.Error(), "duplicate operationId")
			assert.Empty(t, repository.applied)
			assert.Zero(t, repository.revisionCalls)
		})
	}
}

func TestSyncNormalizesOperationIDEvenWhenMutationIsInvalid(t *testing.T) {
	operationID := "DF120446-BF16-476E-BAC1-3A59B622615F"
	operation := validWalletOperation(testWalletID, operationID)
	operation.Record = json.RawMessage(`{"id":"` + testWalletID + `","name":"Incomplete"}`)
	repository := &serviceRepositoryStub{}

	response, err := NewService(repository).Sync(context.Background(), "owner-1", Request{
		Version:    ProtocolVersion,
		Operations: []Operation{operation},
	})
	require.NoError(t, err)
	require.Len(t, response.Results, 1)
	assert.Equal(t, strings.ToLower(operationID), response.Results[0].OperationID)
	assert.Equal(t, StatusRejected, response.Results[0].Status)
	assert.Empty(t, repository.applied)
}

func TestSyncReturnsInvalidEntityAsPerOperationRejection(t *testing.T) {
	invalid := validWalletOperation(testWalletID, "df120446-bf16-476e-bac1-3a59b622615f")
	invalid.EntityType = "unknown"
	valid := validWalletOperation("fd610d5b-e4ee-45af-bbb9-2e371b0f8ab9", "45a1535d-f6e2-459b-818c-08c2395a78c0")
	repository := &serviceRepositoryStub{}

	response, err := NewService(repository).Sync(context.Background(), "owner-1", Request{
		Version:    ProtocolVersion,
		Operations: []Operation{invalid, valid},
	})
	require.NoError(t, err)
	require.Len(t, response.Results, 2)
	assert.Equal(t, StatusRejected, response.Results[0].Status)
	assert.Equal(t, "invalid_mutation", response.Results[0].Code)
	assert.Equal(t, StatusAccepted, response.Results[1].Status)
	require.Len(t, repository.applied, 1)
}

func TestSyncPropagatesRepositoryFailures(t *testing.T) {
	operation := validWalletOperation(testWalletID, "df120446-bf16-476e-bac1-3a59b622615f")
	tests := []struct {
		name       string
		repository *serviceRepositoryStub
		operations []Operation
	}{
		{
			name: "initial revision",
			repository: &serviceRepositoryStub{
				revisionErrors: map[int]error{1: errors.New("initial revision failed")},
			},
		},
		{
			name:       "mutation",
			repository: &serviceRepositoryStub{applyError: errors.New("mutation failed")},
			operations: []Operation{operation},
		},
		{
			name: "watermark revision",
			repository: &serviceRepositoryStub{
				revisionErrors: map[int]error{2: errors.New("watermark failed")},
			},
		},
		{
			name:       "journal page",
			repository: &serviceRepositoryStub{changesError: errors.New("journal failed")},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := NewService(test.repository).Sync(context.Background(), "owner-1", Request{
				Version: ProtocolVersion, Operations: test.operations,
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "failed")
		})
	}
}

func TestSyncRejectsJournalOutsideRequestedRevisionRange(t *testing.T) {
	repository := &serviceRepositoryStub{
		useChangesResult: true,
		overrideChanges:  []Change{{Revision: 1, EntityType: EntityWallet, ID: testWalletID}},
	}
	_, err := NewService(repository).Sync(context.Background(), "owner-1", Request{Version: ProtocolVersion})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "beyond its watermark")
}

func TestSyncRejectsMissingJournalRevision(t *testing.T) {
	_, err := NewService(&serviceRepositoryStub{revision: 1}).Sync(context.Background(), "owner-1", Request{
		Version: ProtocolVersion,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing a revision")
}

func TestPrepareOperationRejectsInvalidInputs(t *testing.T) {
	tests := []struct {
		name      string
		mutate    func(*Operation)
		wantError string
	}{
		{
			name:      "invalid operation ID",
			mutate:    func(operation *Operation) { operation.OperationID = "not-a-uuid" },
			wantError: "operationId must be a UUID",
		},
		{
			name:      "invalid entity ID",
			mutate:    func(operation *Operation) { operation.ID = "not-a-uuid" },
			wantError: "id must be a UUID",
		},
		{
			name:      "non-UTC edit timestamp",
			mutate:    func(operation *Operation) { operation.UpdatedAt = "2026-07-12T17:15:30+07:00" },
			wantError: "updatedAt must be an RFC3339 UTC timestamp",
		},
		{
			name:      "malformed edit timestamp",
			mutate:    func(operation *Operation) { operation.UpdatedAt = "not-a-timestamp" },
			wantError: "updatedAt must be an RFC3339 UTC timestamp",
		},
		{
			name:      "unknown entity type",
			mutate:    func(operation *Operation) { operation.EntityType = "other" },
			wantError: "entityType must be wallet, category, or transaction",
		},
		{
			name:      "unknown action",
			mutate:    func(operation *Operation) { operation.Action = "restore" },
			wantError: "action must be upsert or delete",
		},
		{
			name: "delete with record",
			mutate: func(operation *Operation) {
				operation.Action = ActionDelete
				operation.Record = json.RawMessage(`{}`)
			},
			wantError: "delete operations must not include a record",
		},
		{
			name: "upsert without record",
			mutate: func(operation *Operation) {
				operation.Record = nil
			},
			wantError: "upsert operations require a record",
		},
		{
			name: "record over byte limit",
			mutate: func(operation *Operation) {
				operation.Record = json.RawMessage(strings.Repeat("x", MaxRecordBytes+1))
			},
			wantError: "record must not exceed 16384 bytes",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			operation := validWalletOperation(testWalletID, "df120446-bf16-476e-bac1-3a59b622615f")
			test.mutate(&operation)
			_, err := prepareOperation(operation)
			require.EqualError(t, err, test.wantError)
		})
	}
}

func TestPrepareOperationAcceptsDeleteWithoutRecord(t *testing.T) {
	operation := validWalletOperation(testWalletID, "df120446-bf16-476e-bac1-3a59b622615f")
	operation.Action = ActionDelete
	operation.Record = nil

	prepared, err := prepareOperation(operation)
	require.NoError(t, err)
	assert.Equal(t, ActionDelete, prepared.Operation.Action)
	assert.Empty(t, prepared.Record)
}

func TestPrepareRecordRejectsInvalidDomainFields(t *testing.T) {
	tests := []struct {
		name       string
		entityType EntityType
		id         string
		record     map[string]any
		wantError  string
	}{
		{
			name:       "wallet name",
			entityType: EntityWallet,
			id:         testWalletID,
			record:     walletRecordFields("", "THB", "DEBIT"),
			wantError:  "wallet name must contain 1 to 256 characters",
		},
		{
			name:       "wallet currency",
			entityType: EntityWallet,
			id:         testWalletID,
			record:     walletRecordFields("Daily", "", "DEBIT"),
			wantError:  "wallet currency must contain 1 to 16 characters",
		},
		{
			name:       "wallet type",
			entityType: EntityWallet,
			id:         testWalletID,
			record:     walletRecordFields("Daily", "THB", "UNKNOWN"),
			wantError:  "wallet type must be DEBIT, CREDIT, or INVESTMENT",
		},
		{
			name:       "category name",
			entityType: EntityCategory,
			id:         testCategoryID,
			record:     categoryRecordFields("", "EXPENSE"),
			wantError:  "category name must contain 1 to 256 characters",
		},
		{
			name:       "category type",
			entityType: EntityCategory,
			id:         testCategoryID,
			record:     categoryRecordFields("Food", "UNKNOWN"),
			wantError:  "category type must be INCOME, EXPENSE, or TRANSFER",
		},
		{
			name:       "transaction wallet ID",
			entityType: EntityTransaction,
			id:         testTransactionID,
			record:     transactionRecordFields("not-a-uuid", testCategoryID, "EXPENSE", 10, "THB", "2026-07-12"),
			wantError:  "transaction walletId must be a UUID",
		},
		{
			name:       "transaction category ID",
			entityType: EntityTransaction,
			id:         testTransactionID,
			record:     transactionRecordFields(testWalletID, "not-a-uuid", "EXPENSE", 10, "THB", "2026-07-12"),
			wantError:  "transaction categoryId must be a UUID",
		},
		{
			name:       "transaction wallet name length",
			entityType: EntityTransaction,
			id:         testTransactionID,
			record:     transactionRecordFields(testWalletID, testCategoryID, "EXPENSE", 10, "THB", "2026-07-12", strings.Repeat("x", 257), "Food"),
			wantError:  "transaction walletName must not exceed 256 characters",
		},
		{
			name:       "transaction category name length",
			entityType: EntityTransaction,
			id:         testTransactionID,
			record:     transactionRecordFields(testWalletID, testCategoryID, "EXPENSE", 10, "THB", "2026-07-12", "Daily", strings.Repeat("x", 257)),
			wantError:  "transaction categoryName must not exceed 256 characters",
		},
		{
			name:       "transaction amount",
			entityType: EntityTransaction,
			id:         testTransactionID,
			record:     transactionRecordFields(testWalletID, testCategoryID, "EXPENSE", 0, "THB", "2026-07-12"),
			wantError:  "transaction amount must be finite and non-zero",
		},
		{
			name:       "transaction type",
			entityType: EntityTransaction,
			id:         testTransactionID,
			record:     transactionRecordFields(testWalletID, testCategoryID, "UNKNOWN", 10, "THB", "2026-07-12"),
			wantError:  "transaction type must be INCOME, EXPENSE, or TRANSFER",
		},
		{
			name:       "transaction date",
			entityType: EntityTransaction,
			id:         testTransactionID,
			record:     transactionRecordFields(testWalletID, testCategoryID, "EXPENSE", 10, "THB", "not-a-date"),
			wantError:  "transaction date must be RFC3339 or YYYY-MM-DD",
		},
		{
			name:       "transaction currency",
			entityType: EntityTransaction,
			id:         testTransactionID,
			record:     transactionRecordFields(testWalletID, testCategoryID, "EXPENSE", 10, "", "2026-07-12"),
			wantError:  "transaction currency must contain 1 to 16 characters",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload := marshalTestRecord(t, test.record)
			_, err := prepareRecord(test.entityType, test.id, payload)
			require.EqualError(t, err, test.wantError)
		})
	}
}

func TestPrepareRecordRejectsNonUTCTransactionCreatedAt(t *testing.T) {
	record := transactionRecordFields(testWalletID, testCategoryID, "EXPENSE", 10, "THB", "2026-07-12")
	record["createdAt"] = "2026-07-01T11:00:00+07:00"
	_, err := prepareRecord(EntityTransaction, testTransactionID, marshalTestRecord(t, record))
	require.EqualError(t, err, "createdAt must be an RFC3339 UTC timestamp")
}

func TestPrepareRecordNormalizesExpenseAmount(t *testing.T) {
	record := transactionRecordFields(
		testWalletID, testCategoryID, "EXPENSE", 42, "THB", "2026-07-12",
	)

	prepared, err := prepareRecord(EntityTransaction, testTransactionID, marshalTestRecord(t, record))
	require.NoError(t, err)

	var normalized TransactionRecord
	require.NoError(t, json.Unmarshal(prepared, &normalized))
	assert.Equal(t, -42.0, normalized.Amount)
}

func TestPrepareRecordTransactionDateMustRoundTripAfterUTCNormalization(t *testing.T) {
	tests := []struct {
		name        string
		date        string
		wantErr     string
		wantDateUTC string
	}{
		{
			name:    "offset normalization exceeds supported year",
			date:    "9999-12-31T23:00:00-01:00",
			wantErr: "transaction date must be RFC3339 or YYYY-MM-DD",
		},
		{
			name:        "same wall time in UTC",
			date:        "9999-12-31T23:00:00Z",
			wantDateUTC: "9999-12-31T23:00:00Z",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload := marshalTestRecord(t, transactionRecordFields(
				testWalletID, testCategoryID, "EXPENSE", 10, "THB", test.date,
			))
			prepared, err := prepareRecord(EntityTransaction, testTransactionID, payload)
			if test.wantErr != "" {
				require.EqualError(t, err, test.wantErr)
				return
			}

			require.NoError(t, err)
			var normalized TransactionRecord
			require.NoError(t, json.Unmarshal(prepared, &normalized))
			assert.Equal(t, test.wantDateUTC, normalized.Date)
			_, err = utils.ParseDate(normalized.Date)
			require.NoError(t, err)
		})
	}
}

func TestPrepareRecordRejectsInvalidRecordShapeAndID(t *testing.T) {
	tests := []struct {
		name      string
		entity    EntityType
		id        string
		raw       json.RawMessage
		wantError string
	}{
		{
			name:      "non-object record",
			entity:    EntityWallet,
			id:        testWalletID,
			raw:       json.RawMessage(`[]`),
			wantError: "record must be a JSON object",
		},
		{
			name:   "invalid record UUID",
			entity: EntityWallet,
			id:     testWalletID,
			raw: json.RawMessage(`{"id":"not-a-uuid","name":"Daily","currency":"THB",` +
				`"type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`),
			wantError: "record id must be a UUID",
		},
		{
			name:      "unsupported entity",
			entity:    "other",
			id:        testWalletID,
			raw:       json.RawMessage(`{}`),
			wantError: "unsupported entityType",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := prepareRecord(test.entity, test.id, test.raw)
			require.EqualError(t, err, test.wantError)
		})
	}
}

func TestPrepareRecordRejectsCaseVariantWireFields(t *testing.T) {
	tests := []struct {
		name       string
		entityType EntityType
		id         string
		record     map[string]any
		wantError  string
	}{
		{
			name:       "wallet isActive",
			entityType: EntityWallet,
			id:         testWalletID,
			record: func() map[string]any {
				record := walletRecordFields("Daily", "THB", "DEBIT")
				record["IsActive"] = false
				return record
			}(),
			wantError: `invalid wallet record: json: unknown field "IsActive"`,
		},
		{
			name:       "category isActive",
			entityType: EntityCategory,
			id:         testCategoryID,
			record: func() map[string]any {
				record := categoryRecordFields("Food", "EXPENSE")
				record["IsActive"] = false
				return record
			}(),
			wantError: `invalid category record: json: unknown field "IsActive"`,
		},
		{
			name:       "transaction walletName",
			entityType: EntityTransaction,
			id:         testTransactionID,
			record: func() map[string]any {
				record := transactionRecordFields(testWalletID, testCategoryID, "EXPENSE", 10, "THB", "2026-07-12")
				record["WalletName"] = "Override"
				return record
			}(),
			wantError: `invalid transaction record: json: unknown field "WalletName"`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := prepareRecord(test.entityType, test.id, marshalTestRecord(t, test.record))
			require.EqualError(t, err, test.wantError)
		})
	}
}

func TestPrepareRecordAcceptsCanonicalFalseIsActive(t *testing.T) {
	walletFields := walletRecordFields("Daily", "THB", "DEBIT")
	walletFields["isActive"] = false
	preparedWallet, err := prepareRecord(EntityWallet, testWalletID, marshalTestRecord(t, walletFields))
	require.NoError(t, err)
	var wallet WalletRecord
	require.NoError(t, json.Unmarshal(preparedWallet, &wallet))
	assert.False(t, wallet.IsActive)

	categoryFields := categoryRecordFields("Food", "EXPENSE")
	categoryFields["isActive"] = false
	preparedCategory, err := prepareRecord(EntityCategory, testCategoryID, marshalTestRecord(t, categoryFields))
	require.NoError(t, err)
	var category CategoryRecord
	require.NoError(t, json.Unmarshal(preparedCategory, &category))
	assert.False(t, category.IsActive)
}

func TestDecodeStrictRejectsTrailingJSON(t *testing.T) {
	var decoded map[string]any
	err := decodeStrict([]byte(`{} {}`), &decoded, nil)
	require.EqualError(t, err, "record contains trailing JSON")
}

func TestDecodeTokenRejectsTrailingJSON(t *testing.T) {
	token := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1}{"v":2}`))
	var decoded cursorState
	err := decodeToken(token, &decoded)
	require.EqualError(t, err, "token contains trailing JSON")
}

func TestPrepareOperationRequiresCompleteAndMatchingRecord(t *testing.T) {
	tests := []struct {
		name      string
		record    string
		wantError string
	}{
		{
			name:      "missing full-record field",
			record:    `{"id":"` + testWalletID + `","name":"Daily","type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`,
			wantError: `record field "currency" is required`,
		},
		{
			name:      "record ID mismatch",
			record:    `{"id":"` + testCategoryID + `","name":"Food","type":"EXPENSE","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`,
			wantError: "record id must match id",
		},
		{
			name:      "unknown fields rejected",
			record:    `{"id":"` + testWalletID + `","balance":1,"name":"Daily","currency":"THB","type":"DEBIT","isActive":true,"createdAt":"2026-07-01T04:00:00Z"}`,
			wantError: `invalid wallet record: json: unknown field "balance"`,
		},
		{
			name:      "createdAt must be UTC",
			record:    `{"id":"` + testWalletID + `","name":"Daily","currency":"THB","type":"DEBIT","isActive":true,"createdAt":"2026-07-01T11:00:00+07:00"}`,
			wantError: "createdAt must be an RFC3339 UTC timestamp",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			operation := Operation{
				OperationID: "df120446-bf16-476e-bac1-3a59b622615f",
				EntityType:  EntityWallet,
				Action:      ActionUpsert,
				ID:          testWalletID,
				UpdatedAt:   time.Date(2026, 7, 12, 10, 15, 30, 0, time.UTC).Format(time.RFC3339),
				Record:      json.RawMessage(test.record),
			}
			if test.name == "record ID mismatch" {
				operation.EntityType = EntityCategory
			}
			_, err := prepareOperation(operation)
			require.EqualError(t, err, test.wantError)
		})
	}
}

func walletRecordFields(name, currency, walletType string) map[string]any {
	return map[string]any{
		"id":        testWalletID,
		"name":      name,
		"currency":  currency,
		"type":      walletType,
		"isActive":  true,
		"createdAt": "2026-07-01T04:00:00Z",
	}
}

func categoryRecordFields(name, categoryType string) map[string]any {
	return map[string]any{
		"id":        testCategoryID,
		"name":      name,
		"type":      categoryType,
		"isActive":  true,
		"createdAt": "2026-07-01T04:00:00Z",
	}
}

func transactionRecordFields(walletID, categoryID, txType string, amount float64, currency, date string, names ...string) map[string]any {
	walletName, categoryName := "Daily", "Food"
	if len(names) > 0 {
		walletName = names[0]
	}
	if len(names) > 1 {
		categoryName = names[1]
	}
	return map[string]any{
		"id":           testTransactionID,
		"walletId":     walletID,
		"walletName":   walletName,
		"type":         txType,
		"amount":       amount,
		"currency":     currency,
		"categoryId":   categoryID,
		"categoryName": categoryName,
		"date":         date,
		"createdAt":    "2026-07-01T04:00:00Z",
	}
}

func marshalTestRecord(t *testing.T, fields map[string]any) json.RawMessage {
	t.Helper()
	payload, err := json.Marshal(fields)
	require.NoError(t, err)
	return payload
}
