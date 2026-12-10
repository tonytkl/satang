package auth

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/aws/aws-lambda-go/events"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type profileSyncStub struct {
	id, name, email string
	err             error
	calls           int
}

func (stub *profileSyncStub) SyncProfile(_ context.Context, id, name, email string) error {
	stub.calls++
	stub.id, stub.name, stub.email = id, name, email
	return stub.err
}

func authenticatedRequest() events.APIGatewayV2HTTPRequest {
	return events.APIGatewayV2HTTPRequest{
		RequestContext: events.APIGatewayV2HTTPRequestContext{
			Authorizer: &events.APIGatewayV2HTTPRequestContextAuthorizerDescription{
				JWT: &events.APIGatewayV2HTTPRequestContextAuthorizerJWTDescription{
					Claims: map[string]string{"sub": "cognito-sub", "name": "Jane", "email": "jane@example.com"},
				},
			},
		},
	}
}

func TestUserFromRequestUsesVerifiedJWTClaims(t *testing.T) {
	t.Setenv("ENVIRONMENT", "staging")
	identity, err := UserFromRequest(authenticatedRequest())
	require.NoError(t, err)
	assert.Equal(t, Identity{ID: "cognito-sub", Name: "Jane", Email: "jane@example.com"}, identity)
}

func TestUserFromRequestRejectsMissingSubOutsideLocal(t *testing.T) {
	t.Setenv("ENVIRONMENT", "staging")
	_, err := UserFromRequest(events.APIGatewayV2HTTPRequest{})
	require.ErrorContains(t, err, "sub claim is required")
}

func TestUserFromRequestUsesConfiguredLocalIdentity(t *testing.T) {
	t.Setenv("ENVIRONMENT", "local")
	t.Setenv("LOCAL_USER_ID", "local-user")
	identity, err := UserFromRequest(events.APIGatewayV2HTTPRequest{})
	require.NoError(t, err)
	assert.Equal(t, "local-user", identity.ID)
}

func TestWithProfileSyncSyncsClaimsBeforeHandling(t *testing.T) {
	t.Setenv("ENVIRONMENT", "staging")
	profileService := &profileSyncStub{}
	nextCalled := false
	handler := WithProfileSync(profileService, func(_ context.Context, _ events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
		nextCalled = true
		return events.APIGatewayV2HTTPResponse{StatusCode: http.StatusOK}, nil
	})

	response, err := handler(context.Background(), authenticatedRequest())
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.True(t, nextCalled)
	assert.Equal(t, 1, profileService.calls)
	assert.Equal(t, "cognito-sub", profileService.id)
	assert.Equal(t, "Jane", profileService.name)
	assert.Equal(t, "jane@example.com", profileService.email)
}

func TestWithProfileSyncRejectsMissingIdentity(t *testing.T) {
	t.Setenv("ENVIRONMENT", "staging")
	profileService := &profileSyncStub{}
	nextCalled := false
	handler := WithProfileSync(profileService, func(_ context.Context, _ events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
		nextCalled = true
		return events.APIGatewayV2HTTPResponse{}, nil
	})

	response, err := handler(context.Background(), events.APIGatewayV2HTTPRequest{})
	require.NoError(t, err)
	assert.Equal(t, http.StatusUnauthorized, response.StatusCode)
	assert.False(t, nextCalled)
	assert.Zero(t, profileService.calls)
}

func TestWithProfileSyncReturnsProfileErrors(t *testing.T) {
	t.Setenv("ENVIRONMENT", "staging")
	profileService := &profileSyncStub{err: errors.New("profile write failed")}
	handler := WithProfileSync(profileService, func(_ context.Context, _ events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
		t.Fatal("downstream handler called after failed profile sync")
		return events.APIGatewayV2HTTPResponse{}, nil
	})

	response, err := handler(context.Background(), authenticatedRequest())
	require.NoError(t, err)
	assert.Equal(t, http.StatusInternalServerError, response.StatusCode)
}
