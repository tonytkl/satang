package user

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/tonytkl/satang/clients"
)

type Service interface {
	SyncProfile(ctx context.Context, id, name, email string) error
}

type service struct {
	repository Repository
}

func NewService(repository Repository) Service {
	return &service{repository: repository}
}

func (service *service) SyncProfile(ctx context.Context, id, name, email string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return errors.New("user ID is required")
	}
	name = strings.TrimSpace(name)
	email = strings.TrimSpace(email)

	profile, err := service.repository.GetByID(ctx, id)
	if err != nil {
		if !errors.Is(err, clients.ErrItemNotFound) {
			return fmt.Errorf("load user profile: %w", err)
		}
		profile = NewUser(id, name, email)
	} else {
		if profile == nil {
			return errors.New("load user profile: repository returned an empty profile")
		}
		updates := NewUser(id, "", "")
		changed := false
		if name != "" && profile.Name != name {
			updates.Name = name
			changed = true
		}
		if email != "" && profile.Email != email {
			updates.Email = email
			updates.GSIPK = "USER_EMAIL#" + email
			changed = true
		}
		if !changed {
			return nil
		}
		profile = updates
	}

	if err := service.repository.Save(ctx, profile); err != nil {
		return fmt.Errorf("persist user profile: %w", err)
	}
	return nil
}
