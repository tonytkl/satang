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
