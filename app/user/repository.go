package user

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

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

	now := time.Now().UTC()
	createdAt := user.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	updatedAt := user.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = now
	}

	expressionNames := map[string]string{
		"#id":        "ID",
		"#gsiSk":     "GSI1_SK",
		"#createdAt": "CreatedAt",
		"#updatedAt": "UpdatedAt",
	}
	expressionValues := map[string]any{
		":id":        user.ID,
		":gsiSk":     user.GSISK,
		":createdAt": createdAt,
		":updatedAt": updatedAt,
	}
	setParts := []string{
		"#id = :id",
		"#gsiSk = :gsiSk",
		"#createdAt = if_not_exists(#createdAt, :createdAt)",
		"#updatedAt = :updatedAt",
	}
	if user.Name != "" {
		expressionNames["#name"] = "Name"
		expressionValues[":name"] = user.Name
		setParts = append(setParts, "#name = :name")
	}
	if user.Email != "" {
		expressionNames["#email"] = "Email"
		expressionNames["#gsiPk"] = "GSI1_PK"
		expressionValues[":email"] = user.Email
		expressionValues[":gsiPk"] = user.GSIPK
		setParts = append(setParts, "#email = :email", "#gsiPk = :gsiPk")
	}

	if err := repository.db.UpdateItem(
		ctx,
		repository.tableName,
		map[string]any{"PK": user.PK, "SK": user.SK},
		"SET "+strings.Join(setParts, ", "),
		expressionValues,
		expressionNames,
		"",
		nil,
	); err != nil {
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
