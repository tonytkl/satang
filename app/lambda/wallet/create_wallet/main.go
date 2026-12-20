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
	"github.com/tonytkl/satang/auth"
	"github.com/tonytkl/satang/clients"
	"github.com/tonytkl/satang/user"
	"github.com/tonytkl/satang/utils"
	"github.com/tonytkl/satang/wallet"
)

type createWalletRequest struct {
	Name       string `json:"name"`
	Currency   string `json:"currency"`
	WalletType string `json:"walletType"`
}

type errorResponse struct {
	Message string `json:"message"`
}

type createWalletLambda struct {
	walletService wallet.Service
	writer        clients.TransactionalWriter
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

	walletRepository := wallet.NewRepository(db, tableName)
	walletService := wallet.NewService(walletRepository)
	profileService := user.NewService(user.NewRepository(db, tableName))
	handler := &createWalletLambda{walletService: walletService, writer: db}

	lambda.Start(auth.WithProfileSync(profileService, handler.Handle))
}

func (handler *createWalletLambda) Handle(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	var payload createWalletRequest
	if err := json.Unmarshal([]byte(request.Body), &payload); err != nil {
		return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: "Invalid JSON payload"})
	}

	if err := validatePayload(payload); err != nil {
		return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: err.Error()})
	}

	identity, err := auth.UserFromRequest(request)
	if err != nil {
		return utils.JsonResponse(http.StatusUnauthorized, errorResponse{Message: "Unauthorized"})
	}
	ownerID := identity.ID

	createdWallet, walletOp, err := handler.walletService.PrepareCreateWallet(
		ownerID,
		payload.Name,
		payload.Currency,
		payload.WalletType,
	)
	if err != nil {
		return utils.JsonResponse(utils.ErrorStatusCode(err), errorResponse{Message: err.Error()})
	}

	if err := handler.writer.TransactWrite(ctx, walletOp); err != nil {
		return utils.JsonResponse(utils.ErrorStatusCode(err), errorResponse{Message: err.Error()})
	}

	walletResponse := wallet.BuildWalletRead(createdWallet)

	return utils.JsonResponse(http.StatusCreated, walletResponse)
}

func validatePayload(payload createWalletRequest) error {
	if strings.TrimSpace(payload.WalletType) == "" {
		return errors.New("type is required")
	}
	return nil
}
