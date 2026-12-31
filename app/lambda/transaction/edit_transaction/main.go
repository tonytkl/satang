package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/tonytkl/satang/auth"
	"github.com/tonytkl/satang/category"
	"github.com/tonytkl/satang/clients"
	"github.com/tonytkl/satang/transaction"
	"github.com/tonytkl/satang/user"
	"github.com/tonytkl/satang/utils"
	"github.com/tonytkl/satang/wallet"
)

type editTransactionRequest struct {
	WalletID    *string  `json:"walletId"`
	CategoryID  *string  `json:"categoryId"`
	Description *string  `json:"description"`
	ImageURL    *string  `json:"imageUrl"`
	Type        *string  `json:"type"`
	Amount      *float64 `json:"amount"`
	Date        *string  `json:"date"`
}

type errorResponse struct {
	Message string `json:"message"`
}

type editTransactionLambda struct {
	txService       transaction.Service
	walletService   wallet.Service
	categoryService category.Service
	writer          clients.TransactionalWriter
	tableName       string
}

func main() {
	ctx := context.Background()
	db, err := clients.NewDynamoDBClient(ctx)
	if err != nil {
		panic(fmt.Errorf("create dynamodb client: %w", err))
	}

	tableName := os.Getenv("TABLE_NAME")
	if strings.TrimSpace(tableName) == "" {
		panic("TABLE_NAME is required")
	}

	// Transaction dependency
	txRepository := transaction.NewRepository(db, tableName)
	txService := transaction.NewService(txRepository)

	// Wallet dependency
	walletRepository := wallet.NewRepository(db, tableName)
	walletService := wallet.NewService(walletRepository)

	// Category dependency
	categoryRepository := category.NewRepository(db, tableName)
	categoryService := category.NewService(categoryRepository)
	profileService := user.NewService(user.NewRepository(db, tableName))

	handler := &editTransactionLambda{
		txService:       txService,
		walletService:   walletService,
		categoryService: categoryService,
		writer:          db,
		tableName:       tableName,
	}

	lambda.Start(auth.WithProfileSync(profileService, handler.Handle))
}

func (handler *editTransactionLambda) Handle(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	txID := strings.TrimSpace(request.PathParameters["transaction_id"])
	if txID == "" {
		return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: "Transaction ID is required"})
	}
	var payload editTransactionRequest

	if err := json.Unmarshal([]byte(request.Body), &payload); err != nil {
		return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: "Invalid JSON payload"})
	}

	// Validate payload
	if err := validatePayload(payload); err != nil {
		return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: err.Error()})
	}

	identity, err := auth.UserFromRequest(request)
	if err != nil {
		return utils.JsonResponse(http.StatusUnauthorized, errorResponse{Message: "Unauthorized"})
	}
	ownerID := identity.ID

	existingTX, err := handler.txService.GetTransaction(ctx, txID, ownerID)
	if err != nil {
		if errors.Is(err, transaction.ErrTransactionNotFound) {
			return utils.JsonResponse(http.StatusNotFound, errorResponse{Message: "No transaction match given query"})
		}
		return utils.JsonResponse(utils.ErrorStatusCode(err), errorResponse{Message: "Failed to query transaction"})
	}
	if existingTX == nil {
		return utils.JsonResponse(http.StatusNotFound, errorResponse{Message: "No transaction match given query"})
	}

	// Validate category
	var changedCategory category.Category
	categoryID := existingTX.CategoryID
	categoryChanged := payload.CategoryID != nil
	if categoryChanged {
		categoryID = *payload.CategoryID
		changedCategory, err = handler.categoryService.GetCategory(ctx, ownerID, categoryID)
		if err != nil {
			if errors.Is(err, category.ErrCategoryNotFound) {
				return utils.JsonResponse(http.StatusNotFound, errorResponse{Message: "No category match given query"})
			}
			return utils.JsonResponse(http.StatusInternalServerError, errorResponse{Message: "Failed to query category"})
		}
	}

	// Validate wallet
	var changedWallet wallet.Wallet
	walletID := existingTX.WalletID
	walletChanged := payload.WalletID != nil
	if walletChanged {
		walletID = *payload.WalletID
		changedWallet, err = handler.walletService.GetWallet(ctx, ownerID, walletID)
		if err != nil {
			if errors.Is(err, wallet.ErrWalletNotFound) {
				return utils.JsonResponse(http.StatusNotFound, errorResponse{Message: "No wallet match given query"})
			}
			return utils.JsonResponse(http.StatusInternalServerError, errorResponse{Message: "Failed to query wallet"})
		}
	}

	changedFields, err := mapChangedFields(&payload)
	if err != nil {
		return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: err.Error()})
	}

	if categoryChanged {
		changedFields["CategoryName"] = changedCategory.Name
	}
	if walletChanged {
		changedFields["WalletName"] = changedWallet.Name
	}
	if payload.Type != nil || payload.Amount != nil {
		transactionType := existingTX.Type
		amount := existingTX.Amount
		if payload.Type != nil {
			transactionType = transaction.TransactionType(strings.ToUpper(strings.TrimSpace(*payload.Type)))
		}
		if payload.Amount != nil {
			amount = *payload.Amount
		}
		changedFields["Amount"] = transaction.NormalizeAmount(transactionType, amount)
	}

	transactionUpdate, err := handler.txService.PrepareEditTransaction(ownerID, txID, changedFields)
	if err != nil {
		return utils.JsonResponse(utils.ErrorStatusCode(err), errorResponse{Message: err.Error()})
	}

	walletCheck := clients.WriteOp{
		Kind:  clients.WriteCheck,
		Table: handler.tableName,
		Key: map[string]any{
			"PK": utils.GetPartitionKey("USER", ownerID),
			"SK": utils.GetPartitionKey("WALLET", walletID),
		},
		Condition: "attribute_exists(PK)",
	}
	categoryCheck := clients.WriteOp{
		Kind:  clients.WriteCheck,
		Table: handler.tableName,
		Key: map[string]any{
			"PK": utils.GetPartitionKey("USER", ownerID),
			"SK": utils.GetPartitionKey("CATEGORY", categoryID),
		},
		Condition: "attribute_exists(PK)",
	}
	if err := handler.writer.TransactWrite(ctx, walletCheck, categoryCheck, transactionUpdate); err != nil {
		var canceled *types.TransactionCanceledException
		if errors.As(err, &canceled) {
			referenceChecks := []string{
				"No wallet match given query",
				"No category match given query",
			}
			for i, message := range referenceChecks {
				if i < len(canceled.CancellationReasons) &&
					canceled.CancellationReasons[i].Code != nil &&
					*canceled.CancellationReasons[i].Code == "ConditionalCheckFailed" {
					return utils.JsonResponse(http.StatusNotFound, errorResponse{Message: message})
				}
			}
			if len(canceled.CancellationReasons) > 2 &&
				canceled.CancellationReasons[2].Code != nil &&
				*canceled.CancellationReasons[2].Code == "ConditionalCheckFailed" {
				return utils.JsonResponse(http.StatusNotFound, errorResponse{Message: "No transaction match given query"})
			}
		}
		return utils.JsonResponse(utils.ErrorStatusCode(err), errorResponse{Message: err.Error()})
	}

	updatedTransaction, err := handler.txService.GetTransaction(ctx, txID, ownerID)
	if err != nil {
		if errors.Is(err, transaction.ErrTransactionNotFound) {
			return utils.JsonResponse(http.StatusNotFound, errorResponse{Message: "No transaction match given query"})
		}
		return utils.JsonResponse(utils.ErrorStatusCode(err), errorResponse{Message: "Failed to query transaction"})
	}
	if updatedTransaction == nil {
		return utils.JsonResponse(http.StatusInternalServerError, errorResponse{Message: "Failed to update transaction"})
	}

	response, err := transaction.BuildTransactionRead([]transaction.Transaction{*updatedTransaction})
	if err != nil {
		return utils.JsonResponse(http.StatusInternalServerError, errorResponse{Message: err.Error()})
	}

	return utils.JsonResponse(http.StatusOK, response[0])
}

func validatePayload(payload editTransactionRequest) error {
	if payload.WalletID == nil &&
		payload.CategoryID == nil &&
		payload.Description == nil &&
		payload.ImageURL == nil &&
		payload.Type == nil &&
		payload.Amount == nil &&
		payload.Date == nil {
		return errors.New("Update payload is required")
	}
	if payload.Amount != nil && *payload.Amount == 0 {
		return errors.New("Transaction amount cannot be zero")
	}
	if payload.WalletID != nil && strings.TrimSpace(*payload.WalletID) == "" {
		return errors.New("walletId is required")
	}
	if payload.CategoryID != nil && strings.TrimSpace(*payload.CategoryID) == "" {
		return errors.New("categoryId is required")
	}
	if payload.Type != nil && strings.TrimSpace(*payload.Type) == "" {
		return errors.New("type is required")
	}
	return nil
}

func mapChangedFields(payload *editTransactionRequest) (map[string]any, error) {
	changedFields := make(map[string]any, 7)

	if payload.WalletID != nil {
		changedFields["WalletID"] = *payload.WalletID
	}

	if payload.CategoryID != nil {
		changedFields["CategoryID"] = *payload.CategoryID
	}
	if payload.Description != nil {
		changedFields["Description"] = payload.Description
	}
	if payload.ImageURL != nil {
		changedFields["ImageURL"] = payload.ImageURL
	}
	if payload.Type != nil {
		changedFields["Type"] = *payload.Type
	}
	if payload.Amount != nil {
		changedFields["Amount"] = *payload.Amount
	}
	if payload.Date != nil {
		date, err := utils.ParseDate(*payload.Date)
		if err != nil {
			return nil, errors.New("Invalid transaction date")
		}
		changedFields["Date"] = date
	}

	return changedFields, nil
}
