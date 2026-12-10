package user

import (
	"context"
	"errors"
	"fmt"

	"github.com/tonytkl/satang/clients"
)

type Repository interface {
	Save(ctx context.Context, user *User) error
	GetByID(ctx context.Context, id string) (*User, error)
}

type dynamoRepository struct {
	db        clients.DynamoDBClient
	tableName string
}

func NewRepository(db clients.DynamoDBClient, tableName string) Repository {
	return &dynamoRepository{db: db, tableName: tableName}
}

func (repository *dynamoRepository) Save(ctx context.Context, user *User) error {
	if user == nil {
		return errors.New("user is required")
	}
	if user.ID == "" {
		return errors.New("user ID is required")
	}
	if err := repository.db.PutItem(ctx, repository.tableName, user); err != nil {
		return fmt.Errorf("save user: %w", err)
	}
	return nil
}

func (repository *dynamoRepository) GetByID(ctx context.Context, id string) (*User, error) {
	if id == "" {
		return nil, errors.New("user ID is required")
	}

	user := &User{}
	if err := repository.db.GetItem(ctx, repository.tableName, map[string]any{
		"PK": "USER#" + id,
		"SK": metadataSortKey,
	}, user); err != nil {
		return nil, fmt.Errorf("get user: %w", err)
	}
	return user, nil
}
