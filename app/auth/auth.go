package auth

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/aws/aws-lambda-go/events"
	"github.com/tonytkl/satang/user"
	"github.com/tonytkl/satang/utils"
)

type Identity struct {
	ID    string
	Name  string
	Email string
}

type Handler func(context.Context, events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error)

func UserFromRequest(request events.APIGatewayV2HTTPRequest) (Identity, error) {
	var claims map[string]string
	if request.RequestContext.Authorizer != nil && request.RequestContext.Authorizer.JWT != nil {
		claims = request.RequestContext.Authorizer.JWT.Claims
	}
	if claims == nil {
		claims = map[string]string{}
	}
	id := strings.TrimSpace(claims["sub"])
	if id == "" && os.Getenv("ENVIRONMENT") == "local" {
		id = strings.TrimSpace(os.Getenv("LOCAL_USER_ID"))
	}
	if id == "" {
		return Identity{}, errors.New("authenticated user sub claim is required")
	}

	return Identity{
		ID:    id,
		Name:  strings.TrimSpace(claims["name"]),
		Email: strings.TrimSpace(claims["email"]),
	}, nil
}

func WithProfileSync(profileService user.Service, next Handler) Handler {
	return func(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
		identity, err := UserFromRequest(request)
		if err != nil {
			return utils.JsonResponse(http.StatusUnauthorized, map[string]string{"message": "Unauthorized"})
		}
		if err := profileService.SyncProfile(ctx, identity.ID, identity.Name, identity.Email); err != nil {
			log.Printf("sync authenticated user profile: %v", err)
			return utils.JsonResponse(utils.ErrorStatusCode(err), map[string]string{"message": "Failed to synchronize user profile"})
		}
		return next(ctx, request)
	}
}
