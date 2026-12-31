package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tonytkl/satang/category"
	"github.com/tonytkl/satang/clients"
	"github.com/tonytkl/satang/transaction"
	"github.com/tonytkl/satang/wallet"
)

type editTransactionServiceStub struct {
	transaction.Service
	existing   *transaction.Transaction
	updated    *transaction.Transaction
	getErr     error
	editFields map[string]any
	editCalled bool
	getCalls   int
}

func (service *editTransactionServiceStub) GetTransaction(context.Context, string, string) (*transaction.Transaction, error) {
	service.getCalls++
	if service.getErr != nil {
		return nil, service.getErr
	}
	if service.getCalls > 1 {
		return service.updated, nil
	}
	return service.existing, nil
}

func (service *editTransactionServiceStub) PrepareEditTransaction(_ string, _ string, fields map[string]any) (clients.WriteOp, error) {
	service.editCalled = true
	service.editFields = fields
	return clients.WriteOp{
		Kind:       clients.WriteUpdate,
		Table:      "transactions",
		Key:        map[string]any{"PK": "USER#1", "SK": "TX#tx-1"},
		UpdateExpr: "SET #n0 = :v0",
		Values:     map[string]any{":v0": "updated"},
		Names:      map[string]string{"#n0": "Description"},
		Condition:  "attribute_exists(PK) AND attribute_exists(SK) AND ID = :id",
	}, nil
}

type transactionalWriterStub struct {
	ops []clients.WriteOp
	err error
}

func (writer *transactionalWriterStub) TransactWrite(_ context.Context, ops ...clients.WriteOp) error {
	writer.ops = append(writer.ops, ops...)
	return writer.err
}

type walletLookupStub struct {
	wallet.Service
	result wallet.Wallet
	err    error
	calls  int
}

func (service *walletLookupStub) GetWallet(context.Context, string, string) (wallet.Wallet, error) {
	service.calls++
	return service.result, service.err
}

type categoryLookupStub struct {
	category.Service
	result category.Category
	err    error
	calls  int
}

func (service *categoryLookupStub) GetCategory(context.Context, string, string) (category.Category, error) {
	service.calls++
	return service.result, service.err
}

func TestEditTransactionReturnsUpdatedTransaction(t *testing.T) {
	description := "updated description"
	date := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	walletID := "wallet-new"
	categoryID := "category-new"
	txService := &editTransactionServiceStub{
		existing: &transaction.Transaction{
			ID: "tx-1", WalletID: "wallet-old", CategoryID: "category-old",
			Type: transaction.TransactionTypeExpense, Amount: -5,
		},
		updated: &transaction.Transaction{
			ID: "tx-1", WalletID: walletID, WalletName: "New wallet",
			CategoryID: categoryID, CategoryName: "New category",
			Type: transaction.TransactionTypeExpense, Amount: -10, Currency: "USD",
			Date: date, OwnerID: "1", CreatedAt: date, UpdatedAt: date,
		},
	}
	handler := &editTransactionLambda{
		txService: txService,
		walletService: &walletLookupStub{
			result: wallet.Wallet{ID: walletID, Name: "New wallet"},
		},
		categoryService: &categoryLookupStub{
			result: category.Category{ID: categoryID, Name: "New category"},
		},
		writer:    &transactionalWriterStub{},
		tableName: "transactions",
	}
	body, err := json.Marshal(editTransactionRequest{
		WalletID:    &walletID,
		CategoryID:  &categoryID,
		Description: &description,
		Amount:      float64Pointer(10),
		Date:        stringPointer("2026-06-01"),
	})
	require.NoError(t, err)

	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
		PathParameters: map[string]string{"transaction_id": "tx-1"},
		Body:           string(body),
	})
	require.NoError(t, err)
	assert.Equal(t, 200, response.StatusCode)
	require.True(t, txService.editCalled)
	assert.Equal(t, walletID, txService.editFields["WalletID"])
	assert.Equal(t, categoryID, txService.editFields["CategoryID"])
	assert.Equal(t, "New wallet", txService.editFields["WalletName"])
	assert.Equal(t, "New category", txService.editFields["CategoryName"])
	assert.Equal(t, -10.0, txService.editFields["Amount"])

	var got transaction.TransactionRead
	require.NoError(t, json.Unmarshal([]byte(response.Body), &got))
	assert.Equal(t, "tx-1", got.ID)
	assert.Equal(t, walletID, got.WalletID)
	assert.Equal(t, "New wallet", got.WalletName)
	assert.Equal(t, categoryID, got.CategoryID)
	assert.Equal(t, "New category", got.CategoryName)
}

func TestEditTransactionAcceptsPartialPatch(t *testing.T) {
	date := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	txService := &editTransactionServiceStub{
		existing: &transaction.Transaction{
			ID: "tx-1", WalletID: "wallet-existing", CategoryID: "category-existing",
			Type: transaction.TransactionTypeExpense, Amount: -5,
		},
		updated: &transaction.Transaction{
			ID: "tx-1", WalletID: "wallet-existing", WalletName: "Existing wallet",
			CategoryID: "category-existing", CategoryName: "Existing category",
			Type: transaction.TransactionTypeExpense, Amount: -20, Currency: "USD",
			Date: date, OwnerID: "1", CreatedAt: date, UpdatedAt: date,
		},
	}
	walletService := &walletLookupStub{}
	categoryService := &categoryLookupStub{}
	writer := &transactionalWriterStub{}
	handler := &editTransactionLambda{
		txService:       txService,
		walletService:   walletService,
		categoryService: categoryService,
		writer:          writer,
		tableName:       "transactions",
	}

	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
		PathParameters: map[string]string{"transaction_id": "tx-1"},
		Body:           `{"amount":20}`,
	})
	require.NoError(t, err)
	assert.Equal(t, 200, response.StatusCode)
	assert.Equal(t, map[string]any{"Amount": float64(-20)}, txService.editFields)
	assert.Zero(t, walletService.calls)
	assert.Zero(t, categoryService.calls)
	require.Len(t, writer.ops, 3)
	assert.Equal(t, map[string]any{"PK": "USER#1", "SK": "WALLET#wallet-existing"}, writer.ops[0].Key)
	assert.Equal(t, map[string]any{"PK": "USER#1", "SK": "CATEGORY#category-existing"}, writer.ops[1].Key)
}

func TestEditTransactionNormalizesAmountWhenChangingType(t *testing.T) {
	date := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	txService := &editTransactionServiceStub{
		existing: &transaction.Transaction{
			ID: "tx-1", WalletID: "wallet-existing", CategoryID: "category-existing",
			Type: transaction.TransactionTypeExpense, Amount: -20,
		},
		updated: &transaction.Transaction{
			ID: "tx-1", WalletID: "wallet-existing", CategoryID: "category-existing",
			Type: transaction.TransactionTypeIncome, Amount: 20, Currency: "USD",
			Date: date, OwnerID: "1", CreatedAt: date, UpdatedAt: date,
		},
	}
	handler := &editTransactionLambda{
		txService:       txService,
		walletService:   &walletLookupStub{},
		categoryService: &categoryLookupStub{},
		writer:          &transactionalWriterStub{},
		tableName:       "transactions",
	}

	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
		PathParameters: map[string]string{"transaction_id": "tx-1"},
		Body:           `{"type":"income"}`,
	})
	require.NoError(t, err)
	assert.Equal(t, 200, response.StatusCode)
	assert.Equal(t, map[string]any{
		"Type": "income", "Amount": 20.0,
	}, txService.editFields)
}

func TestEditTransactionLooksUpPresentReferenceIDs(t *testing.T) {
	date := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	txService := &editTransactionServiceStub{
		existing: &transaction.Transaction{
			ID: "tx-1", WalletID: "wallet-1", CategoryID: "category-1",
		},
		updated: &transaction.Transaction{
			ID: "tx-1", WalletID: "wallet-1", WalletName: "Primary wallet",
			CategoryID: "category-1", CategoryName: "Primary category",
			Type: transaction.TransactionTypeExpense, Amount: 20, Currency: "USD",
			Date: date, OwnerID: "1", CreatedAt: date, UpdatedAt: date,
		},
	}
	walletService := &walletLookupStub{
		result: wallet.Wallet{ID: "wallet-1", Name: "Primary wallet"},
	}
	categoryService := &categoryLookupStub{
		result: category.Category{ID: "category-1", Name: "Primary category"},
	}
	writer := &transactionalWriterStub{}
	handler := &editTransactionLambda{
		txService:       txService,
		walletService:   walletService,
		categoryService: categoryService,
		writer:          writer,
		tableName:       "transactions",
	}

	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
		PathParameters: map[string]string{"transaction_id": "tx-1"},
		Body:           `{"walletId":"wallet-1","categoryId":"category-1","amount":20}`,
	})

	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, 1, walletService.calls)
	assert.Equal(t, 1, categoryService.calls)
	assert.Equal(t, "Primary wallet", txService.editFields["WalletName"])
	assert.Equal(t, "Primary category", txService.editFields["CategoryName"])
	require.Len(t, writer.ops, 3)
}

func TestEditTransactionReturnsNotFoundForMissingTransaction(t *testing.T) {
	txService := &editTransactionServiceStub{
		getErr: transaction.ErrTransactionNotFound,
	}
	handler := &editTransactionLambda{
		txService: txService,
		writer:    &transactionalWriterStub{},
	}

	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
		PathParameters: map[string]string{"transaction_id": "tx-missing"},
		Body:           `{"amount":20}`,
	})

	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, response.StatusCode)
	assert.Contains(t, response.Body, "No transaction match given query")
	assert.False(t, txService.editCalled)
}

func float64Pointer(value float64) *float64 {
	return &value
}

func TestEditTransactionRejectsZeroDateBeforePreparingUpdate(t *testing.T) {
	txService := &editTransactionServiceStub{
		existing: &transaction.Transaction{
			ID: "tx-1", WalletID: "wallet-existing", CategoryID: "category-existing",
		},
	}
	writer := &transactionalWriterStub{}
	handler := &editTransactionLambda{
		txService: txService,
		writer:    writer,
	}

	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
		PathParameters: map[string]string{"transaction_id": "tx-1"},
		Body:           `{"date":"0001-01-01"}`,
	})
	require.NoError(t, err)
	assert.Equal(t, 400, response.StatusCode)
	assert.False(t, txService.editCalled)
	assert.Empty(t, writer.ops)
}

func stringPointer(value string) *string {
	return &value
}
