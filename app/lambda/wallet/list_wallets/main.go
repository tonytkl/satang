package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/tonytkl/satang/auth"
	"github.com/tonytkl/satang/clients"
	"github.com/tonytkl/satang/user"
	"github.com/tonytkl/satang/utils"
	"github.com/tonytkl/satang/wallet"
)

type errorResponse struct {
	Message string `json:"message"`
}

type listWalletsLambda struct {
	service wallet.Service
}

type listWalletsResponse struct {
	Wallets    []wallet.WalletRead `json:"wallets"`
	NextCursor string              `json:"nextCursor"`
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

	handler := listWalletsLambda{service: walletService}

	lambda.Start(auth.WithProfileSync(profileService, handler.Handle))
}

func (handler *listWalletsLambda) Handle(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	identity, err := auth.UserFromRequest(request)
	if err != nil {
		return utils.JsonResponse(http.StatusUnauthorized, errorResponse{Message: "Unauthorized"})
	}
	ownerID := identity.ID

	// Pagination
	cursorQuery := request.QueryStringParameters["cursor"]
	limitQuery := request.QueryStringParameters["limit"]

	var limit int32
	if limitQuery != "" {
		parsedLimit, err := strconv.ParseInt(limitQuery, 10, 32)
		if err != nil {
			return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: "limit must be a valid integer"})
		}

		if parsedLimit < 0 {
			return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: "limit must be greater than or equal to 0"})
		}

		limit = int32(parsedLimit)
	}

	wallets, cursor, err := handler.service.ListWallets(ctx, ownerID, cursorQuery, limit)
	if err != nil {
		return utils.JsonResponse(utils.ErrorStatusCode(err), errorResponse{Message: utils.ErrorMessage(err)})
	}

	responseWallets := wallet.BuildWalletReadList(wallets)

	response := listWalletsResponse{
		Wallets:    responseWallets,
		NextCursor: cursor,
	}
	return utils.JsonResponse(http.StatusOK, response)
}
