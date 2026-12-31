package transaction

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tonytkl/satang/clients"
	"github.com/tonytkl/satang/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockTransactionRepository implements TransactionRepository for testing.
type mockTransactionRepository struct {
	prepareCreateTransactionFn   func(transaction *Transaction) clients.WriteOp
	getTransactionFn             func(ctx context.Context, ownerID string, transactionID string) (*Transaction, error)
	listTransactionsOfSubModelFn func(ctx context.Context, subModelName string, targetID string, ownerID string, fromDate time.Time, toDate time.Time, cursor string, limit int32) ([]Transaction, string, error)
	prepareEditTransactionFn     func(ownerID string, transactionID string, changedFields map[string]any) (clients.WriteOp, error)
	deleteTransactionFn          func(ctx context.Context, ownerID string, transactionID string) error
}

var _ Repository = (*mockTransactionRepository)(nil)

func (m *mockTransactionRepository) GetTransaction(ctx context.Context, ownerID string, transactionID string) (*Transaction, error) {
	if m.getTransactionFn != nil {
		return m.getTransactionFn(ctx, ownerID, transactionID)
	}
	return nil, nil
}

func (m *mockTransactionRepository) PrepareEditTransaction(ownerID string, transactionID string, changedFields map[string]any) (clients.WriteOp, error) {
	if m.prepareEditTransactionFn != nil {
		return m.prepareEditTransactionFn(ownerID, transactionID, changedFields)
	}
	return clients.WriteOp{}, nil
}

func (m *mockTransactionRepository) DeleteTransaction(ctx context.Context, ownerID string, transactionID string) error {
	if m.deleteTransactionFn != nil {
		return m.deleteTransactionFn(ctx, ownerID, transactionID)
	}
	return nil
}

func (m *mockTransactionRepository) ListTransactionsOfSubModel(ctx context.Context, subModelName string, targetID string, ownerID string, fromDate time.Time, toDate time.Time, cursor string, limit int32) ([]Transaction, string, error) {
	if m.listTransactionsOfSubModelFn != nil {
		return m.listTransactionsOfSubModelFn(ctx, subModelName, targetID, ownerID, fromDate, toDate, cursor, limit)
	}
	return nil, "", nil
}

func TestPrepareCreateTransactionSuccess(t *testing.T) {
	service := NewService(&mockTransactionRepository{})
	testDate := time.Date(2026, time.April, 15, 10, 0, 0, 0, time.UTC)

	created, op, err := service.PrepareCreateTransaction(
		"wallet-1",
		"My Wallet",
		"category-1",
		"Groceries",
		"Weekly grocery shopping",
		"USD",
		"https://example.com/image.png",
		"expense",
		100.0,
		testDate,
		"user-1",
	)

	require.NoError(t, err)
	assert.Equal(t, clients.WritePut, op.Kind)
	assert.Equal(t, "transactions", op.Table)
	tx, ok := op.Item.(*Transaction)
	require.True(t, ok, "item type = %T, want *Transaction", op.Item)
	assert.Equal(t, *tx, created)
	assert.Equal(t, -100.0, tx.Amount)
	assert.Equal(t, "USD", tx.Currency)
	assert.Equal(t, "wallet-1", tx.WalletID)
	assert.Equal(t, "My Wallet", tx.WalletName)
	assert.Equal(t, "category-1", tx.CategoryID)
	assert.Equal(t, "Groceries", tx.CategoryName)
	assert.Equal(t, TransactionTypeExpense, tx.Type)
	assert.Equal(t, "user-1", tx.OwnerID)
}

func TestPrepareCreateTransactionInvalidType(t *testing.T) {
	service := NewService(&mockTransactionRepository{})
	testDate := time.Date(2026, time.April, 15, 10, 0, 0, 0, time.UTC)

	created, op, err := service.PrepareCreateTransaction(
		"wallet-1",
		"My Wallet",
		"category-1",
		"Groceries",
		"Weekly grocery shopping",
		"USD",
		"https://example.com/image.png",
		"invalid",
		100.0,
		testDate,
		"user-1",
	)

	require.Error(t, err)
	assert.Equal(t, Transaction{}, created)
	assert.Equal(t, clients.WriteOp{}, op)
}

func TestPrepareCreateTransactionReturnsRepositoryChanges(t *testing.T) {
	service := NewService(&mockTransactionRepository{
		prepareCreateTransactionFn: func(tx *Transaction) clients.WriteOp {
			tx.PK = "repository-populated"
			return clients.WriteOp{Item: tx}
		},
	})

	created, op, err := service.PrepareCreateTransaction(
		"wallet-1", "My Wallet", "category-1", "Groceries", "", "USD", "",
		"expense", 100, time.Date(2026, time.April, 15, 10, 0, 0, 0, time.UTC), "user-1",
	)

	require.NoError(t, err)
	tx, ok := op.Item.(*Transaction)
	require.True(t, ok)
	assert.Equal(t, *tx, created)
	assert.Equal(t, "repository-populated", created.PK)
}

func TestPrepareCreateTransactionValidatesRequiredFields(t *testing.T) {
	testDate := time.Date(2026, time.April, 15, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		walletID   string
		categoryID string
		currency   string
		amount     float64
		date       time.Time
	}{
		{name: "missing amount", walletID: "wallet-1", categoryID: "category-1", currency: "USD", date: testDate},
		{name: "missing currency", walletID: "wallet-1", categoryID: "category-1", amount: 10, date: testDate},
		{name: "missing wallet", categoryID: "category-1", currency: "USD", amount: 10, date: testDate},
		{name: "missing category", walletID: "wallet-1", currency: "USD", amount: 10, date: testDate},
		{name: "missing date", walletID: "wallet-1", categoryID: "category-1", currency: "USD", amount: 10},
	}

	service := NewService(&mockTransactionRepository{})
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := service.PrepareCreateTransaction(
				test.walletID, "My Wallet", test.categoryID, "Groceries", "",
				test.currency, "", "expense", test.amount, test.date, "user-1",
			)
			require.Error(t, err)
		})
	}
}

func TestGetTransactionSuccess(t *testing.T) {
	expectedTx := &Transaction{
		PK:         "USER#1",
		ID:         "tx-1",
		WalletID:   "wallet-1",
		CategoryID: "category-1",
		Amount:     100.0,
		Currency:   "USD",
		Type:       TransactionTypeExpense,
		OwnerID:    "user-1",
	}

	mock := &mockTransactionRepository{
		getTransactionFn: func(ctx context.Context, ownerID string, transactionID string) (*Transaction, error) {
			assert.Equal(t, "user-1", ownerID)
			assert.Equal(t, "tx-1", transactionID)
			return expectedTx, nil
		},
	}

	service := NewService(mock)
	ctx := context.Background()

	tx, err := service.GetTransaction(ctx, "tx-1", "user-1")
	require.NoError(t, err)
	assert.Equal(t, expectedTx, tx)
}

func TestGetTransactionEmptyID(t *testing.T) {
	service := NewService(&mockTransactionRepository{})
	ctx := context.Background()

	tx, err := service.GetTransaction(ctx, "", "")
	require.Error(t, err)
	assert.Nil(t, tx)
}

func TestGetTransactionRepositoryError(t *testing.T) {
	expectedErr := errors.New("database error")
	mock := &mockTransactionRepository{
		getTransactionFn: func(ctx context.Context, ownerID string, transactionID string) (*Transaction, error) {
			return nil, expectedErr
		},
	}

	service := NewService(mock)
	ctx := context.Background()

	tx, err := service.GetTransaction(ctx, "tx-1", "user-1")
	require.ErrorIs(t, err, expectedErr)
	assert.Nil(t, tx)
}

func TestPrepareCreateTransactionAllTypes(t *testing.T) {
	testCases := []struct {
		name     string
		txType   string
		wantType TransactionType
	}{
		{"income", "income", TransactionTypeIncome},
		{"Income uppercase", "INCOME", TransactionTypeIncome},
		{"expense", "expense", TransactionTypeExpense},
		{"Expense uppercase", "EXPENSE", TransactionTypeExpense},
		{"transfer", "transfer", TransactionTypeTransfer},
		{"Transfer uppercase", "TRANSFER", TransactionTypeTransfer},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			service := NewService(&mockTransactionRepository{})
			testDate := time.Date(2026, time.April, 15, 10, 0, 0, 0, time.UTC)

			created, _, err := service.PrepareCreateTransaction(
				"wallet-1",
				"My Wallet",
				"category-1",
				"Test",
				"description",
				"USD",
				"https://example.com/image.png",
				tc.txType,
				100.0,
				testDate,
				"user-1",
			)
			require.NoError(t, err)
			assert.Equal(t, tc.wantType, created.Type)
		})
	}
}

func TestListTransactionsDefaultsAndDelegatesToRepository(t *testing.T) {
	from := time.Date(2026, time.April, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, time.April, 30, 0, 0, 0, 0, time.UTC)

	mock := &mockTransactionRepository{
		listTransactionsOfSubModelFn: func(ctx context.Context, subModelName string, targetID string, ownerID string, fromDate time.Time, toDate time.Time, cursor string, limit int32) ([]Transaction, string, error) {
			assert.Equal(t, "date", subModelName)
			assert.Equal(t, "", targetID)
			assert.Equal(t, "user-1", ownerID)
			assert.Equal(t, from, fromDate)
			assert.Equal(t, to, toDate)
			assert.Equal(t, int32(25), limit)
			assert.Equal(t, "token-1", cursor)
			return []Transaction{{ID: "tx-1"}}, "token-2", nil
		},
	}

	service := NewService(mock)
	txs, token, err := service.ListTransactions(context.Background(), "user-1", from, to, 25, "token-1")
	require.NoError(t, err)
	assert.Len(t, txs, 1)
	assert.Equal(t, "tx-1", txs[0].ID)
	assert.Equal(t, "token-2", token)
}

func TestListTransactionsValidation(t *testing.T) {
	service := NewService(&mockTransactionRepository{})
	from := time.Date(2026, time.April, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, time.April, 30, 0, 0, 0, 0, time.UTC)

	_, _, err := service.ListTransactions(context.Background(), "", from, to, 10, "")
	require.EqualError(t, err, "owner ID is required")

	_, _, err = service.ListTransactions(context.Background(), "user-1", time.Time{}, to, 10, "")
	require.NoError(t, err)

	_, _, err = service.ListTransactions(context.Background(), "user-1", from, to, -1, "")
	require.EqualError(t, err, "limit must be greater than or equal to 0")
}

func TestListTransactionsOfCategoryDelegatesToRepository(t *testing.T) {
	from := time.Date(2026, time.April, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, time.April, 30, 0, 0, 0, 0, time.UTC)

	mock := &mockTransactionRepository{
		listTransactionsOfSubModelFn: func(ctx context.Context, subModelName string, targetID string, ownerID string, fromDate time.Time, toDate time.Time, cursor string, limit int32) ([]Transaction, string, error) {
			assert.Equal(t, "category", subModelName)
			assert.Equal(t, "category-1", targetID)
			assert.Equal(t, "user-1", ownerID)
			assert.Equal(t, from, fromDate)
			assert.Equal(t, to, toDate)
			assert.Equal(t, int32(15), limit)
			assert.Equal(t, "token-1", cursor)
			return []Transaction{{ID: "tx-2"}}, "token-3", nil
		},
	}

	service := NewService(mock)
	txs, token, err := service.ListTransactionsOfCategory(context.Background(), "user-1", from, to, 15, "token-1", "category-1")
	require.NoError(t, err)
	assert.Len(t, txs, 1)
	assert.Equal(t, "tx-2", txs[0].ID)
	assert.Equal(t, "token-3", token)
}

func TestListTransactionsOfWalletDelegatesToRepository(t *testing.T) {
	from := time.Date(2026, time.April, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, time.April, 30, 0, 0, 0, 0, time.UTC)

	mock := &mockTransactionRepository{
		listTransactionsOfSubModelFn: func(ctx context.Context, subModelName string, targetID string, ownerID string, fromDate time.Time, toDate time.Time, cursor string, limit int32) ([]Transaction, string, error) {
			assert.Equal(t, "wallet", subModelName)
			assert.Equal(t, "wallet-1", targetID)
			assert.Equal(t, "user-1", ownerID)
			assert.Equal(t, from, fromDate)
			assert.Equal(t, to, toDate)
			assert.Equal(t, int32(20), limit)
			assert.Equal(t, "token-2", cursor)
			return []Transaction{{ID: "tx-3"}}, "token-4", nil
		},
	}

	service := NewService(mock)
	txs, token, err := service.ListTransactionsOfWallet(context.Background(), "user-1", from, to, 20, "token-2", "wallet-1")
	require.NoError(t, err)
	assert.Len(t, txs, 1)
	assert.Equal(t, "tx-3", txs[0].ID)
	assert.Equal(t, "token-4", token)
}

func TestPrepareEditTransactionNormalizesType(t *testing.T) {
	wantOp := clients.WriteOp{Kind: clients.WriteUpdate, Table: "transactions"}
	mock := &mockTransactionRepository{
		prepareEditTransactionFn: func(ownerID string, transactionID string, changedFields map[string]any) (clients.WriteOp, error) {
			assert.Equal(t, "user-1", ownerID)
			assert.Equal(t, "tx-1", transactionID)
			assert.Equal(t, TransactionTypeIncome, changedFields["Type"])
			assert.Equal(t, 100.0, changedFields["Amount"])
			return wantOp, nil
		},
	}

	service := NewService(mock)
	op, err := service.PrepareEditTransaction("user-1", "tx-1", map[string]any{
		"Type": "income", "Amount": -100.0,
	})
	require.NoError(t, err)
	assert.Equal(t, wantOp, op)

	_, err = service.PrepareEditTransaction("user-1", "tx-1", map[string]any{"OwnerID": "user-2"})
	require.EqualError(t, err, "Owner ID is not updateable")
}

func TestPrepareEditTransactionInvalidTypeIsValidationError(t *testing.T) {
	service := NewService(&mockTransactionRepository{})

	_, err := service.PrepareEditTransaction("user-1", "tx-1", map[string]any{"Type": "invalid"})

	require.Error(t, err)
	assert.Equal(t, 400, utils.ErrorStatusCode(err))
}

func TestDeleteTransactionDelegatesToRepository(t *testing.T) {
	mock := &mockTransactionRepository{
		deleteTransactionFn: func(ctx context.Context, ownerID string, transactionID string) error {
			assert.Equal(t, "user-1", ownerID)
			assert.Equal(t, "tx-1", transactionID)
			return nil
		},
	}

	service := NewService(mock)
	err := service.DeleteTransaction(context.Background(), "user-1", "tx-1")
	require.NoError(t, err)
}

func (m *mockTransactionRepository) PrepareCreateTransaction(transaction *Transaction) clients.WriteOp {
	if m.prepareCreateTransactionFn != nil {
		return m.prepareCreateTransactionFn(transaction)
	}
	return clients.WriteOp{Kind: clients.WritePut, Table: "transactions", Item: transaction}
}
