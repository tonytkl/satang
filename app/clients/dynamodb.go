// Package clients provides repository-friendly AWS clients for Satang.
//
// This package includes a DynamoDB wrapper that hides low-level AWS SDK
// implementation details and exposes a small, testable interface.
package clients

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/joho/godotenv"
	"github.com/tonytkl/satang/utils"
)

// DynamoDBClient defines the public methods supported by the DynamoDB wrapper.
// Repository implementations can depend on this interface so the AWS SDK is
// isolated from higher-level application code.
type DynamoDBClient interface {
	PutItem(ctx context.Context, table string, item any) error
	UpdateItem(ctx context.Context, table string, key map[string]any, updateExpression string, expressionValues map[string]any, expressionNames map[string]string, conditionExpression string, out any) error
	GetItem(ctx context.Context, table string, key map[string]any, out any) error
	DeleteItem(ctx context.Context, table string, key map[string]any) error
	QueryItemsWithPagination(ctx context.Context, table string, keyConditionExpression string, expressionValues map[string]any, indexName string, filterExpression string, limit int32, cursor string, out any) (string, error)
	ScanItems(ctx context.Context, table string, filterExpression string, expressionValues map[string]any, out any) error
}

// ConsistentReader provides strongly consistent reads for sync state and journals.
type ConsistentReader interface {
	GetItemConsistent(ctx context.Context, table string, key map[string]any, out any) error
	QueryItemsConsistent(ctx context.Context, table string, keyConditionExpression string, expressionValues map[string]any, limit int32, out any) (bool, error)
}

// WriteKind identifies the action performed by a WriteOp.
type WriteKind int

const (
	WritePut WriteKind = iota
	WriteUpdate
	WriteDelete
	WriteCheck
)

// WriteOp describes one action of an atomic multi-item write.
// Item is used by WritePut; Key is used by the other kinds.
type WriteOp struct {
	Kind       WriteKind
	Table      string
	Item       any
	Key        map[string]any
	UpdateExpr string
	Values     map[string]any
	Names      map[string]string
	Condition  string
}

// TransactionalWriter commits several write operations atomically.
type TransactionalWriter interface {
	TransactWrite(ctx context.Context, ops ...WriteOp) error
}

// DynamoDB is a thin wrapper around the AWS SDK v2 DynamoDB client.
// It marshals items using the attributevalue package and translates DynamoDB
// operations into repository-friendly method calls.
type DynamoDB struct {
	client *dynamodb.Client
}

// ErrItemNotFound is returned when a GetItem request returns no item.
var ErrItemNotFound = errors.New("dynamodb: item not found")

var loadDotenvOnce sync.Once
var loadDotenvErr error

// NewDynamoDBClient creates a DynamoDB wrapper using the default AWS config.
// It loads credentials and region from the environment, shared config, or IAM.
func NewDynamoDBClient(ctx context.Context) (*DynamoDB, error) {
	if err := loadDotEnv(); err != nil {
		return nil, err
	}

	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}

	return &DynamoDB{client: dynamodb.NewFromConfig(cfg, func(o *dynamodb.Options) {
		if endpoint, ok := localDynamoDBEndpoint(); ok {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})}, nil
}

// NewDynamoDBClientWithConfig creates a DynamoDB wrapper from an existing AWS config.
// Use this when the AWS configuration is created externally or modified before use.
func NewDynamoDBClientWithConfig(cfg aws.Config) *DynamoDB {
	_ = loadDotEnv()

	return &DynamoDB{client: dynamodb.NewFromConfig(cfg, func(o *dynamodb.Options) {
		if endpoint, ok := localDynamoDBEndpoint(); ok {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})}
}

// PutItem stores an item in the specified DynamoDB table.
func (d *DynamoDB) PutItem(ctx context.Context, table string, item any) error {
	attrItem, err := attributevalue.MarshalMap(item)
	if err != nil {
		return fmt.Errorf("marshal item: %w", err)
	}

	_, err = d.client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: &table,
		Item:      attrItem,
	})
	if err != nil {
		return fmt.Errorf("put item: %w", err)
	}

	return nil
}

// UpdateItem updates an existing item using a DynamoDB update expression.
// expressionValues should map placeholders like ":amount" to concrete values.
func (d *DynamoDB) UpdateItem(ctx context.Context, table string, key map[string]any, updateExpression string, expressionValues map[string]any, expressionNames map[string]string, conditionExpression string, out any) error {
	attrKey, err := attributevalue.MarshalMap(key)
	if err != nil {
		return fmt.Errorf("marshal key: %w", err)
	}

	attrValues, err := marshalExpressionValues(expressionValues)
	if err != nil {
		return fmt.Errorf("marshal expression values: %w", err)
	}

	input := &dynamodb.UpdateItemInput{
		TableName:        &table,
		Key:              attrKey,
		UpdateExpression: &updateExpression,
		ReturnValues:     types.ReturnValueAllNew,
	}

	input.ExpressionAttributeNames = expressionNames

	if len(attrValues) > 0 {
		input.ExpressionAttributeValues = attrValues
	}

	if conditionExpression != "" {
		input.ConditionExpression = &conditionExpression
	}

	result, err := d.client.UpdateItem(ctx, input)
	if err != nil {
		var conditionalCheckFailed *types.ConditionalCheckFailedException
		if errors.As(err, &conditionalCheckFailed) {
			return fmt.Errorf("%w: %v", ErrItemNotFound, err)
		}
		return fmt.Errorf("update item: %w", err)
	}
	if out != nil {
		if len(result.Attributes) == 0 {
			return errors.New("update item returned no attributes")
		}
		if err := attributevalue.UnmarshalMap(result.Attributes, out); err != nil {
			return fmt.Errorf("unmarshal updated item: %w", err)
		}
	}

	return nil
}

// GetItem retrieves a single item from DynamoDB and unmarshals it into out.
// The out parameter must be a pointer to the desired destination type.
func (d *DynamoDB) GetItem(ctx context.Context, table string, key map[string]any, out any) error {
	return d.getItem(ctx, table, key, out, false)
}

// GetItemConsistent retrieves a single item using a strongly consistent read.
func (d *DynamoDB) GetItemConsistent(ctx context.Context, table string, key map[string]any, out any) error {
	return d.getItem(ctx, table, key, out, true)
}

func (d *DynamoDB) getItem(ctx context.Context, table string, key map[string]any, out any, consistent bool) error {
	attrKey, err := attributevalue.MarshalMap(key)
	if err != nil {
		return fmt.Errorf("marshal key: %w", err)
	}

	result, err := d.client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      &table,
		Key:            attrKey,
		ConsistentRead: aws.Bool(consistent),
	})
	if err != nil {
		return fmt.Errorf("get item: %w", err)
	}

	if len(result.Item) == 0 {
		return ErrItemNotFound
	}

	if err := attributevalue.UnmarshalMap(result.Item, out); err != nil {
		return fmt.Errorf("unmarshal item: %w", err)
	}

	return nil
}

// QueryItemsConsistent queries the base table with a strongly consistent read.
// The return value indicates whether DynamoDB has another page.
func (d *DynamoDB) QueryItemsConsistent(ctx context.Context, table string, keyConditionExpression string, expressionValues map[string]any, limit int32, out any) (bool, error) {
	attrValues, err := marshalExpressionValues(expressionValues)
	if err != nil {
		return false, fmt.Errorf("marshal expression values: %w", err)
	}

	input := &dynamodb.QueryInput{
		TableName:                 &table,
		KeyConditionExpression:    &keyConditionExpression,
		ExpressionAttributeValues: attrValues,
		ConsistentRead:            aws.Bool(true),
	}
	if limit > 0 {
		input.Limit = aws.Int32(limit)
	}

	result, err := d.client.Query(ctx, input)
	if err != nil {
		return false, fmt.Errorf("query items consistently: %w", err)
	}
	if err := attributevalue.UnmarshalListOfMaps(result.Items, out); err != nil {
		return false, fmt.Errorf("unmarshal consistent query results: %w", err)
	}
	return len(result.LastEvaluatedKey) != 0, nil
}

// DeleteItem removes an item from the specified table by its key.
func (d *DynamoDB) DeleteItem(ctx context.Context, table string, key map[string]any) error {
	attrKey, err := attributevalue.MarshalMap(key)
	if err != nil {
		return fmt.Errorf("marshal key: %w", err)
	}

	_, err = d.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &table,
		Key:       attrKey,
	})
	if err != nil {
		return fmt.Errorf("delete item: %w", err)
	}

	return nil
}

// QueryItemsWithPagination runs a DynamoDB Query operation with optional pagination.
// Argument examples:
//   - table: "transactions"
//   - keyConditionExpression: "PK = :ownerPK AND begins_with(SK, :prefix)"
//   - expressionValues: map[string]any{":ownerPK": "USER#u1", ":prefix": "TX#"}
//   - indexName: "GSI1" for GSI queries, or "" for table primary index
//   - filterExpression: "#type = :type" or "" when no filter is needed
//   - limit: 20 to cap page size, or 0 for default behavior
//   - cursor: cursor returned by previous call, or "" for first page
//   - out: pointer to destination slice, for example &[]Transaction{}
func (d *DynamoDB) QueryItemsWithPagination(ctx context.Context, table string, keyConditionExpression string, expressionValues map[string]any, indexName string, filterExpression string, limit int32, cursor string, out any) (string, error) {
	attrValues, err := marshalExpressionValues(expressionValues)
	if err != nil {
		return "", fmt.Errorf("marshal expression values: %w", err)
	}

	input := &dynamodb.QueryInput{
		TableName:                 &table,
		KeyConditionExpression:    &keyConditionExpression,
		ExpressionAttributeValues: attrValues,
	}

	if indexName != "" {
		input.IndexName = aws.String(indexName)
	}

	if filterExpression != "" {
		input.FilterExpression = &filterExpression
	}
	if limit > 0 {
		input.Limit = aws.Int32(limit)
	}
	if cursor != "" {
		exclusiveStartKey, err := decodeCursor(cursor)
		if err != nil {
			return "", utils.InvalidCursorError(fmt.Errorf("decode cursor: %w", err))
		}
		input.ExclusiveStartKey = exclusiveStartKey
	}

	result, err := d.client.Query(ctx, input)
	if err != nil {
		return "", fmt.Errorf("query items: %w", err)
	}

	if err := attributevalue.UnmarshalListOfMaps(result.Items, out); err != nil {
		return "", fmt.Errorf("unmarshal query results: %w", err)
	}

	nextCursor, err := encodeCursor(result.LastEvaluatedKey)
	if err != nil {
		return "", fmt.Errorf("encode cursor: %w", err)
	}

	return nextCursor, nil
}

// ScanItems runs a DynamoDB Scan operation and unmarshals the matching items into out.
// If filterExpression is empty, the scan returns all items from the table.
func (d *DynamoDB) ScanItems(ctx context.Context, table, filterExpression string, expressionValues map[string]any, out any) error {
	attrValues, err := marshalExpressionValues(expressionValues)
	if err != nil {
		return fmt.Errorf("marshal expression values: %w", err)
	}

	input := &dynamodb.ScanInput{
		TableName:                 &table,
		ExpressionAttributeValues: attrValues,
	}
	if filterExpression != "" {
		input.FilterExpression = &filterExpression
	}

	result, err := d.client.Scan(ctx, input)
	if err != nil {
		return fmt.Errorf("scan items: %w", err)
	}

	if err := attributevalue.UnmarshalListOfMaps(result.Items, out); err != nil {
		return fmt.Errorf("unmarshal scan results: %w", err)
	}

	return nil
}

// TransactWrite applies all ops atomically: either every op succeeds or none is applied.
// DynamoDB allows at most 100 ops per call and one op per item key.
func (d *DynamoDB) TransactWrite(ctx context.Context, ops ...WriteOp) error {
	if len(ops) == 0 {
		return errors.New("transact write: no operations")
	}

	items := make([]types.TransactWriteItem, 0, len(ops))
	for _, op := range ops {
		item, err := op.toTransactWriteItem()
		if err != nil {
			return err
		}
		items = append(items, item)
	}

	if _, err := d.client.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items}); err != nil {
		return fmt.Errorf("transact write items: %w", err)
	}

	return nil
}

func (op WriteOp) toTransactWriteItem() (types.TransactWriteItem, error) {
	var item types.TransactWriteItem

	var condition *string
	if op.Condition != "" {
		condition = &op.Condition
	}

	values, err := marshalExpressionValues(op.Values)
	if err != nil {
		return item, fmt.Errorf("marshal expression values: %w", err)
	}
	// DynamoDB rejects empty expression maps.
	if len(values) == 0 {
		values = nil
	}
	names := op.Names
	if len(names) == 0 {
		names = nil
	}

	if op.Kind == WritePut {
		attrItem, err := attributevalue.MarshalMap(op.Item)
		if err != nil {
			return item, fmt.Errorf("marshal item: %w", err)
		}
		item.Put = &types.Put{
			TableName:                 aws.String(op.Table),
			Item:                      attrItem,
			ConditionExpression:       condition,
			ExpressionAttributeNames:  names,
			ExpressionAttributeValues: values,
		}
		return item, nil
	}

	attrKey, err := attributevalue.MarshalMap(op.Key)
	if err != nil {
		return item, fmt.Errorf("marshal key: %w", err)
	}

	switch op.Kind {
	case WriteUpdate:
		item.Update = &types.Update{
			TableName:                 aws.String(op.Table),
			Key:                       attrKey,
			UpdateExpression:          aws.String(op.UpdateExpr),
			ConditionExpression:       condition,
			ExpressionAttributeNames:  names,
			ExpressionAttributeValues: values,
		}
	case WriteDelete:
		item.Delete = &types.Delete{
			TableName:                 aws.String(op.Table),
			Key:                       attrKey,
			ConditionExpression:       condition,
			ExpressionAttributeNames:  names,
			ExpressionAttributeValues: values,
		}
	case WriteCheck:
		if op.Condition == "" {
			return item, errors.New("write check requires a condition")
		}
		item.ConditionCheck = &types.ConditionCheck{
			TableName:                 aws.String(op.Table),
			Key:                       attrKey,
			ConditionExpression:       condition,
			ExpressionAttributeNames:  names,
			ExpressionAttributeValues: values,
		}
	default:
		return item, fmt.Errorf("unknown write kind %d", op.Kind)
	}

	return item, nil
}

func marshalExpressionValues(values map[string]any) (map[string]types.AttributeValue, error) {
	attrValues := make(map[string]types.AttributeValue, len(values))
	for key, value := range values {
		attrValue, err := attributevalue.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("marshal expression value %s: %w", key, err)
		}
		attrValues[key] = attrValue
	}
	return attrValues, nil
}

func loadDotEnv() error {
	loadDotenvOnce.Do(func() {
		if _, err := os.Stat(".env"); err != nil {
			if os.IsNotExist(err) {
				return
			}

			loadDotenvErr = fmt.Errorf("stat .env: %w", err)
			return
		}

		if err := godotenv.Load(); err != nil {
			loadDotenvErr = fmt.Errorf("load .env: %w", err)
		}
	})

	return loadDotenvErr
}

func localDynamoDBEndpoint() (string, bool) {
	if os.Getenv("ENVIRONMENT") != "local" {
		return "", false
	}

	endpoint := os.Getenv("AWS_DYNAMODB_ENDPOINT")
	if endpoint == "" {
		return "http://localhost:8000", true
	}

	return endpoint, true
}

func encodeCursor(lastEvaluatedKey map[string]types.AttributeValue) (string, error) {
	if len(lastEvaluatedKey) == 0 {
		return "", nil
	}

	decoded := map[string]any{}
	if err := attributevalue.UnmarshalMap(lastEvaluatedKey, &decoded); err != nil {
		return "", fmt.Errorf("unmarshal last evaluated key: %w", err)
	}

	jsonBytes, err := json.Marshal(decoded)
	if err != nil {
		return "", fmt.Errorf("marshal last evaluated key: %w", err)
	}

	return base64.StdEncoding.EncodeToString(jsonBytes), nil
}

func decodeCursor(cursor string) (map[string]types.AttributeValue, error) {
	jsonBytes, err := base64.StdEncoding.DecodeString(cursor)
	if err != nil {
		return nil, fmt.Errorf("base64 decode cursor: %w", err)
	}

	decoded := map[string]any{}
	if err := json.Unmarshal(jsonBytes, &decoded); err != nil {
		return nil, fmt.Errorf("unmarshal cursor payload: %w", err)
	}

	lastEvaluatedKey, err := attributevalue.MarshalMap(decoded)
	if err != nil {
		return nil, fmt.Errorf("marshal cursor key: %w", err)
	}

	return lastEvaluatedKey, nil
}
