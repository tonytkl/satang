package user

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tonytkl/satang/clients"
)

type mockRepository struct {
	profile *User
	getErr  error
	saveErr error
	saved   *User
}

func (repository *mockRepository) Save(_ context.Context, profile *User) error {
	repository.saved = profile
	return repository.saveErr
}

func (repository *mockRepository) GetByID(_ context.Context, _ string) (*User, error) {
	return repository.profile, repository.getErr
}

func TestSyncProfileCreatesProfile(t *testing.T) {
	repository := &mockRepository{getErr: clients.ErrItemNotFound}
	err := NewService(repository).SyncProfile(context.Background(), "cognito-sub", "Jane", "jane@example.com")
	require.NoError(t, err)
	require.NotNil(t, repository.saved)
	assert.Equal(t, "cognito-sub", repository.saved.ID)
	assert.Equal(t, "Jane", repository.saved.Name)
	assert.Equal(t, "USER_EMAIL#jane@example.com", repository.saved.GSIPK)
}

func TestSyncProfilePreservesClaimsWhenOptionalAttributesAreMissing(t *testing.T) {
	profile := NewUser("cognito-sub", "Jane", "jane@example.com")
	repository := &mockRepository{profile: profile}
	err := NewService(repository).SyncProfile(context.Background(), "cognito-sub", "", "")
	require.NoError(t, err)
	assert.Nil(t, repository.saved)
}

func TestSyncProfileReturnsUnexpectedReadErrors(t *testing.T) {
	repository := &mockRepository{getErr: errors.New("read failed")}
	err := NewService(repository).SyncProfile(context.Background(), "cognito-sub", "", "")
	require.ErrorContains(t, err, "load user profile")
	assert.Nil(t, repository.saved)
}

func TestSyncProfileUpdatesChangedClaims(t *testing.T) {
	profile := NewUser("cognito-sub", "Jane", "jane@example.com")
	repository := &mockRepository{profile: profile}
	err := NewService(repository).SyncProfile(context.Background(), "cognito-sub", "Janet", "janet@example.com")
	require.NoError(t, err)
	assert.Equal(t, "Janet", repository.saved.Name)
	assert.Equal(t, "janet@example.com", repository.saved.Email)
	assert.Equal(t, "USER_EMAIL#janet@example.com", repository.saved.GSIPK)
}

func TestSyncProfileOnlyPersistsChangedClaims(t *testing.T) {
	profile := NewUser("cognito-sub", "Jane", "jane@example.com")
	repository := &mockRepository{profile: profile}

	err := NewService(repository).SyncProfile(context.Background(), "cognito-sub", "", "janet@example.com")

	require.NoError(t, err)
	require.NotNil(t, repository.saved)
	assert.Empty(t, repository.saved.Name)
	assert.Equal(t, "janet@example.com", repository.saved.Email)
	assert.Equal(t, "USER_EMAIL#janet@example.com", repository.saved.GSIPK)
}
