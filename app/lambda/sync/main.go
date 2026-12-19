package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/tonytkl/satang/auth"
	"github.com/tonytkl/satang/clients"
	syncdomain "github.com/tonytkl/satang/sync"
	"github.com/tonytkl/satang/user"
	"github.com/tonytkl/satang/utils"
)

type errorResponse struct {
	Message string `json:"message"`
}

type syncLambda struct {
	service syncdomain.Service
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
	repository, err := syncdomain.NewRepository(db, tableName)
	if err != nil {
		panic(fmt.Errorf("create sync repository: %w", err))
	}
	profileService := user.NewService(user.NewRepository(db, tableName))
	handler := &syncLambda{service: syncdomain.NewService(repository)}

	lambda.Start(auth.WithProfileSync(profileService, handler.Handle))
}

func (handler *syncLambda) Handle(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	body := []byte(request.Body)
	if request.IsBase64Encoded {
		decoded, err := base64.StdEncoding.DecodeString(request.Body)
		if err != nil {
			return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: "Invalid encoded request body"})
		}
		body = decoded
	}
	if len(body) > syncdomain.MaxRequestBytes {
		return utils.JsonResponse(http.StatusRequestEntityTooLarge, errorResponse{Message: "Sync request is too large"})
	}

	var payload syncdomain.Request
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: "Invalid JSON payload"})
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return utils.JsonResponse(http.StatusBadRequest, errorResponse{Message: "Invalid JSON payload"})
	}

	identity, err := auth.UserFromRequest(request)
	if err != nil {
		return utils.JsonResponse(http.StatusUnauthorized, errorResponse{Message: "Unauthorized"})
	}
	response, err := handler.service.Sync(ctx, identity.ID, payload)
	if err != nil {
		status := utils.ErrorStatusCode(err)
		message := "Failed to synchronize data"
		if status == http.StatusBadRequest {
			message = utils.ErrorMessage(err)
		}
		return utils.JsonResponse(status, errorResponse{Message: message})
	}
	return utils.JsonResponse(http.StatusOK, response)
}
