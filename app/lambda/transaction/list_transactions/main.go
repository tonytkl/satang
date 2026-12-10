package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/tonytkl/satang/auth"
	"github.com/tonytkl/satang/clients"
	"github.com/tonytkl/satang/transaction"
	"github.com/tonytkl/satang/user"
	"github.com/tonytkl/satang/utils"
)

type errorResponse struct {
	Message string `json:"message"`
}

type listTransactionsLambda struct {
	service transaction.Service
}

type listTransactionsResponse struct {
	Transactions []transaction.TransactionRead `json:"transactions"`
	NextCursor   string                        `json:"nextCursor"`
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

	repository := transaction.NewRepository(db, tableName)
	transactionService := transaction.NewService(repository)
	profileService := user.NewService(user.NewRepository(db, tableName))

	handler := listTransactionsLambda{service: transactionService}

	lambda.Start(auth.WithProfileSync(profileService, handler.Handle))
}

func (handler *listTransactionsLambda) Handle(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	identity, err := auth.UserFromRequest(request)
	if err != nil {
		return utils.JsonResponse(http.StatusUnauthorized, errorResponse{Message: "Unauthorized"})
	}
	ownerID := identity.ID

	// Date filter
	fromDateQuery := request.QueryStringParameters["fromDate"]
	toDateQuery := request.QueryStringParameters["toDate"]

	// Pagination
	cursorQuery := request.QueryStringParameters["cursor"]
	limitQuery := request.QueryStringParameters["limit"]

	var limit int32
	if limitQuery != "" {
		parsedLimit, err := strconv.ParseInt(limitQuery, 10, 32)
		if err != nil {
			return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: "limit must be a valid integer"})
		}
		limit = int32(parsedLimit)
	}

	// Set from date
	now := time.Now()
	var fromDate time.Time
	if fromDateQuery == "" {
		fromDate = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	} else {
		var err error
		fromDate, err = utils.ParseDate(fromDateQuery)
		if err != nil {
			return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: err.Error()})
		}
	}

	var toDate time.Time
	if toDateQuery == "" {
		toDate = now
	} else {
		var err error
		toDate, err = utils.ParseDate(toDateQuery)
		if err != nil {
			return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: err.Error()})
		}
	}
	transactions, cursor, err := handler.service.ListTransactions(ctx, ownerID, fromDate, toDate, limit, cursorQuery)
	if err != nil {
		return utils.JsonResponse(utils.ErrorStatusCode(err), errorResponse{Message: utils.ErrorMessage(err)})
	}

	responseTransactions, err := transaction.BuildTransactionRead(transactions)
	if err != nil {
		return utils.JsonResponse(http.StatusInternalServerError, errorResponse{Message: err.Error()})
	}

	response := listTransactionsResponse{
		Transactions: responseTransactions,
		NextCursor:   cursor,
	}
	return utils.JsonResponse(http.StatusOK, response)
}
