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
	updateErr           error
	getErr              error
	table               string
	key                 map[string]any
	updateExpression    string
	expressionValues    map[string]any
	expressionNames     map[string]string
	conditionExpression string
}

func (stub *dynamoDBStub) GetItem(_ context.Context, table string, key map[string]any, out any) error {
	stub.table, stub.key = table, key
	if stub.getErr != nil {
		return stub.getErr
	}
	*out.(*User) = *NewUser("cognito-sub", "Jane", "jane@example.com")
	return nil
}

func (stub *dynamoDBStub) UpdateItem(_ context.Context, table string, key map[string]any, updateExpression string, expressionValues map[string]any, expressionNames map[string]string, conditionExpression string, _ any) error {
	stub.table = table
	stub.key = key
	stub.updateExpression = updateExpression
	stub.expressionValues = expressionValues
	stub.expressionNames = expressionNames
	stub.conditionExpression = conditionExpression
	return stub.updateErr
}

func TestRepositorySavePersistsUser(t *testing.T) {
	db := &dynamoDBStub{}
	profile := NewUser("cognito-sub", "Jane", "jane@example.com")
	err := NewRepository(db, "users").Save(context.Background(), profile)
	require.NoError(t, err)
	assert.Equal(t, "users", db.table)
	assert.Equal(t, map[string]any{"PK": profile.PK, "SK": profile.SK}, db.key)
	assert.NotContains(t, db.updateExpression, "#pk =")
	assert.NotContains(t, db.updateExpression, "#sk =")
	assert.Contains(t, db.updateExpression, "#createdAt = if_not_exists(#createdAt, :createdAt)")
	assert.Contains(t, db.updateExpression, "#name = :name")
	assert.Contains(t, db.updateExpression, "#email = :email")
	assert.Equal(t, profile.Name, db.expressionValues[":name"])
	assert.Equal(t, profile.Email, db.expressionValues[":email"])
	assert.Empty(t, db.conditionExpression)
}

func TestRepositorySavePreservesMissingClaimsAndCreatedAt(t *testing.T) {
	db := &dynamoDBStub{}
	profile := NewUser("cognito-sub", "", "new@example.com")
	err := NewRepository(db, "users").Save(context.Background(), profile)
	require.NoError(t, err)
	assert.NotContains(t, db.updateExpression, "#name =")
	assert.Contains(t, db.updateExpression, "#email = :email")
	assert.Contains(t, db.updateExpression, "#gsiPk = :gsiPk")
	assert.Contains(t, db.updateExpression, "#createdAt = if_not_exists(#createdAt, :createdAt)")
	assert.NotContains(t, db.expressionValues, ":name")
	assert.Equal(t, profile.Email, db.expressionValues[":email"])
	assert.Equal(t, profile.GSIPK, db.expressionValues[":gsiPk"])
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
	db := &dynamoDBStub{updateErr: errors.New("write failed"), getErr: errors.New("read failed")}
	repository := NewRepository(db, "users")
	require.ErrorContains(t, repository.Save(context.Background(), NewUser("sub", "", "")), "save user")
	_, err := repository.GetByID(context.Background(), "sub")
	require.ErrorContains(t, err, "get user")
}
