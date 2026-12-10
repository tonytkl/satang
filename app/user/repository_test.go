package user

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tonytkl/satang/clients"
)

type dynamoDBStub struct {
	clients.DynamoDBClient
	putErr error
	getErr error
	table  string
	item   any
	key    map[string]any
}

func (stub *dynamoDBStub) PutItem(_ context.Context, table string, item any) error {
	stub.table, stub.item = table, item
	return stub.putErr
}

func (stub *dynamoDBStub) GetItem(_ context.Context, table string, key map[string]any, out any) error {
	stub.table, stub.key = table, key
	if stub.getErr != nil {
		return stub.getErr
	}
	*out.(*User) = *NewUser("cognito-sub", "Jane", "jane@example.com")
	return nil
}

func TestRepositorySavePersistsUser(t *testing.T) {
	db := &dynamoDBStub{}
	profile := NewUser("cognito-sub", "Jane", "jane@example.com")
	err := NewRepository(db, "users").Save(context.Background(), profile)
	require.NoError(t, err)
	assert.Equal(t, "users", db.table)
	assert.Same(t, profile, db.item)
}

func TestRepositoryGetByIDUsesUserKeys(t *testing.T) {
	db := &dynamoDBStub{}
	profile, err := NewRepository(db, "users").GetByID(context.Background(), "cognito-sub")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"PK": "USER#cognito-sub",
		"SK": "METADATA",
	}, db.key)
	assert.Equal(t, "METADATA", profile.SK)
	assert.Equal(t, "cognito-sub", profile.ID)
}

func TestRepositoryReturnsDynamoDBErrors(t *testing.T) {
	db := &dynamoDBStub{putErr: errors.New("write failed"), getErr: errors.New("read failed")}
	repository := NewRepository(db, "users")
	require.ErrorContains(t, repository.Save(context.Background(), NewUser("sub", "", "")), "save user")
	_, err := repository.GetByID(context.Background(), "sub")
	require.ErrorContains(t, err, "get user")
}
