package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-lambda-go/events"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	syncdomain "github.com/tonytkl/satang/sync"
	"github.com/tonytkl/satang/utils"
)

type syncServiceStub struct {
	syncdomain.Service
	ownerID string
	request syncdomain.Request
	result  syncdomain.Response
	err     error
}

func (stub *syncServiceStub) Sync(_ context.Context, ownerID string, request syncdomain.Request) (syncdomain.Response, error) {
	stub.ownerID = ownerID
	stub.request = request
	return stub.result, stub.err
}

func TestHandleUsesAuthenticatedIdentityAndDecodesBase64Body(t *testing.T) {
	stub := &syncServiceStub{result: syncdomain.Response{Version: syncdomain.ProtocolVersion, Cursor: "cursor"}}
	handler := &syncLambda{service: stub}
	body := base64.StdEncoding.EncodeToString([]byte(`{"version":1,"operations":[]}`))

	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
		Body:            body,
		IsBase64Encoded: true,
		RequestContext: events.APIGatewayV2HTTPRequestContext{
			Authorizer: &events.APIGatewayV2HTTPRequestContextAuthorizerDescription{
				JWT: &events.APIGatewayV2HTTPRequestContextAuthorizerJWTDescription{
					Claims: map[string]string{"sub": "authenticated-owner"},
				},
			},
		},
	})

	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, "authenticated-owner", stub.ownerID)
	assert.Equal(t, syncdomain.ProtocolVersion, stub.request.Version)
	assert.Contains(t, response.Body, `"cursor":"cursor"`)
}

func TestHandleRejectsMalformedBody(t *testing.T) {
	handler := &syncLambda{service: &syncServiceStub{}}
	malformed, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{Body: `{`})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, malformed.StatusCode)
}

func TestHandleRejectsOversizedBody(t *testing.T) {
	handler := &syncLambda{service: &syncServiceStub{}}
	oversized, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
		Body: strings.Repeat(" ", syncdomain.MaxRequestBytes+1),
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusRequestEntityTooLarge, oversized.StatusCode)
}

func TestHandleRejectsUnknownEnvelopeFields(t *testing.T) {
	handler := &syncLambda{service: &syncServiceStub{}}
	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
		Body: `{"version":1,"ownerId":"untrusted","operations":[]}`,
	})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, response.StatusCode)

	var payload errorResponse
	require.NoError(t, json.Unmarshal([]byte(response.Body), &payload))
	assert.Equal(t, "Invalid JSON payload", payload.Message)
}

func TestHandleSanitizesNonValidationServiceErrors(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantMsg    string
	}{
		{
			name:       "repository failure",
			err:        errors.New("read current sync revision: get sync revision: get item: internal details"),
			wantStatus: http.StatusInternalServerError,
			wantMsg:    "Failed to synchronize data",
		},
		{
			name:       "timeout",
			err:        context.DeadlineExceeded,
			wantStatus: http.StatusGatewayTimeout,
			wantMsg:    "Failed to synchronize data",
		},
		{
			name:       "validation error",
			err:        utils.ValidationError(errors.New("unsupported sync protocol version 2")),
			wantStatus: http.StatusBadRequest,
			wantMsg:    "unsupported sync protocol version 2",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler := &syncLambda{service: &syncServiceStub{err: test.err}}
			response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{
				Body: `{"version":1,"operations":[]}`,
				RequestContext: events.APIGatewayV2HTTPRequestContext{
					Authorizer: &events.APIGatewayV2HTTPRequestContextAuthorizerDescription{
						JWT: &events.APIGatewayV2HTTPRequestContextAuthorizerJWTDescription{
							Claims: map[string]string{"sub": "authenticated-owner"},
						},
					},
				},
			})

			require.NoError(t, err)
			assert.Equal(t, test.wantStatus, response.StatusCode)
			var payload errorResponse
			require.NoError(t, json.Unmarshal([]byte(response.Body), &payload))
			assert.Equal(t, test.wantMsg, payload.Message)
		})
	}
}
