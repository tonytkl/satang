package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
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
	editFields map[string]any
	editCalled bool
	getCalls   int
}

func (service *editTransactionServiceStub) GetTransaction(context.Context, string, string) (*transaction.Transaction, error) {
	service.getCalls++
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

func TestEditTransactionRequiresChangedReferencesToExist(t *testing.T) {
	tests := []struct {
		name           string
		walletID       string
		categoryID     string
		walletErr      error
		categoryErr    error
		wantStatusCode int
		wantMessage    string
	}{
		{
			name:           "changed wallet does not exist",
			walletID:       "wallet-missing",
			categoryID:     "category-old",
			walletErr:      wallet.ErrWalletNotFound,
			wantStatusCode: 404,
			wantMessage:    "No wallet match given query",
		},
		{
			name:           "changed category does not exist",
			walletID:       "wallet-old",
			categoryID:     "category-missing",
			categoryErr:    category.ErrCategoryNotFound,
			wantStatusCode: 404,
			wantMessage:    "No category match given query",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			txService := &editTransactionServiceStub{
				existing: &transaction.Transaction{
					ID: "tx-1", WalletID: "wallet-old", CategoryID: "category-old",
				},
			}
			handler := &editTransactionLambda{
				txService: txService,
				walletService: &walletLookupStub{
					result: wallet.Wallet{ID: test.walletID, Name: "Wallet"},
					err:    test.walletErr,
				},
				categoryService: &categoryLookupStub{
					result: category.Category{ID: test.categoryID, Name: "Category"},
					err:    test.categoryErr,
				},
				writer:    &transactionalWriterStub{},
				tableName: "transactions",
			}
			body, err := json.Marshal(editTransactionRequest{
				WalletID:   &test.walletID,
				CategoryID: &test.categoryID,
				Amount:     float64Pointer(10),
				Date:       stringPointer("2026-06-01"),
			})
			require.NoError(t, err)

			response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
				PathParameters: map[string]string{"transaction_id": "tx-1"},
				Body:           string(body),
			})
			require.NoError(t, err)
			assert.Equal(t, test.wantStatusCode, response.StatusCode)
			assert.Contains(t, response.Body, test.wantMessage)
			assert.False(t, txService.editCalled)
		})
	}
}

func TestEditTransactionReturnsUpdatedTransaction(t *testing.T) {
	description := "updated description"
	date := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	walletID := "wallet-new"
	categoryID := "category-new"
	txService := &editTransactionServiceStub{
		existing: &transaction.Transaction{
			ID: "tx-1", WalletID: "wallet-old", CategoryID: "category-old",
		},
		updated: &transaction.Transaction{
			ID: "tx-1", WalletID: walletID, WalletName: "New wallet",
			CategoryID: categoryID, CategoryName: "New category",
			Type: transaction.TransactionTypeExpense, Amount: 10, Currency: "USD",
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

	var got transaction.TransactionRead
	require.NoError(t, json.Unmarshal([]byte(response.Body), &got))
	assert.Equal(t, "tx-1", got.ID)
	assert.Equal(t, walletID, got.WalletID)
	assert.Equal(t, "New wallet", got.WalletName)
	assert.Equal(t, categoryID, got.CategoryID)
	assert.Equal(t, "New category", got.CategoryName)
}

func TestEditTransactionChecksReferencesAtomicallyWithUpdate(t *testing.T) {
	walletID := "wallet-new"
	categoryID := "category-new"
	date := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	txService := &editTransactionServiceStub{
		existing: &transaction.Transaction{ID: "tx-1", WalletID: "wallet-old", CategoryID: "category-old"},
		updated: &transaction.Transaction{
			ID: "tx-1", WalletID: walletID, CategoryID: categoryID,
			Type: transaction.TransactionTypeExpense, Amount: 10, Currency: "USD",
			Date: date, OwnerID: "1", CreatedAt: date, UpdatedAt: date,
		},
	}
	writer := &transactionalWriterStub{}
	handler := &editTransactionLambda{
		txService: txService,
		walletService: &walletLookupStub{
			result: wallet.Wallet{ID: walletID, Name: "New wallet"},
		},
		categoryService: &categoryLookupStub{
			result: category.Category{ID: categoryID, Name: "New category"},
		},
		writer:    writer,
		tableName: "transactions",
	}
	body, err := json.Marshal(editTransactionRequest{
		WalletID:   &walletID,
		CategoryID: &categoryID,
		Amount:     float64Pointer(10),
		Date:       stringPointer("2026-06-01"),
	})
	require.NoError(t, err)

	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
		PathParameters: map[string]string{"transaction_id": "tx-1"},
		Body:           string(body),
	})
	require.NoError(t, err)
	assert.Equal(t, 200, response.StatusCode)
	require.Len(t, writer.ops, 3)
	assert.Equal(t, clients.WriteCheck, writer.ops[0].Kind)
	assert.Equal(t, map[string]any{"PK": "USER#1", "SK": "WALLET#" + walletID}, writer.ops[0].Key)
	assert.Equal(t, "attribute_exists(PK)", writer.ops[0].Condition)
	assert.Equal(t, clients.WriteCheck, writer.ops[1].Kind)
	assert.Equal(t, map[string]any{"PK": "USER#1", "SK": "CATEGORY#" + categoryID}, writer.ops[1].Key)
	assert.Equal(t, "attribute_exists(PK)", writer.ops[1].Condition)
	assert.Equal(t, clients.WriteUpdate, writer.ops[2].Kind)
	assert.Equal(t, "attribute_exists(PK) AND attribute_exists(SK) AND ID = :id", writer.ops[2].Condition)
	assert.Equal(t, 2, txService.getCalls)
}

func TestEditTransactionRejectsConcurrentReferenceDeletion(t *testing.T) {
	walletID := "wallet-new"
	categoryID := "category-new"
	tests := []struct {
		name        string
		failedIndex int
		wantMessage string
	}{
		{name: "wallet deleted", failedIndex: 0, wantMessage: "No wallet match given query"},
		{name: "category deleted", failedIndex: 1, wantMessage: "No category match given query"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reasons := []types.CancellationReason{
				{Code: aws.String("None")},
				{Code: aws.String("None")},
				{Code: aws.String("None")},
			}
			reasons[test.failedIndex].Code = aws.String("ConditionalCheckFailed")

			txService := &editTransactionServiceStub{
				existing: &transaction.Transaction{ID: "tx-1", WalletID: "wallet-old", CategoryID: "category-old"},
			}
			handler := &editTransactionLambda{
				txService: txService,
				walletService: &walletLookupStub{
					result: wallet.Wallet{ID: walletID, Name: "New wallet"},
				},
				categoryService: &categoryLookupStub{
					result: category.Category{ID: categoryID, Name: "New category"},
				},
				writer: &transactionalWriterStub{
					err: &types.TransactionCanceledException{CancellationReasons: reasons},
				},
				tableName: "transactions",
			}
			body, err := json.Marshal(editTransactionRequest{
				WalletID:   &walletID,
				CategoryID: &categoryID,
				Amount:     float64Pointer(10),
				Date:       stringPointer("2026-06-01"),
			})
			require.NoError(t, err)

			response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
				PathParameters: map[string]string{"transaction_id": "tx-1"},
				Body:           string(body),
			})
			require.NoError(t, err)
			assert.Equal(t, 404, response.StatusCode)
			assert.Contains(t, response.Body, test.wantMessage)
			assert.Equal(t, 1, txService.getCalls)
		})
	}
}

func float64Pointer(value float64) *float64 {
	return &value
}

func stringPointer(value string) *string {
	return &value
}
