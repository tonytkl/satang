package clients

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tonytkl/satang/utils"
)

type testTransaction struct {
	ID     string `dynamodbav:"id"`
	UserID string `dynamodbav:"user_id"`
	Amount int    `dynamodbav:"amount"`
}

func TestDynamoDBGetItem(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any) {
		assert.Equal(t, "DynamoDB_20120810.GetItem", request.Header.Get("X-Amz-Target"))
		assert.Equal(t, "transactions", payload["TableName"])

		key := payload["Key"].(map[string]any)
		assert.Equal(t, "txn-1", key["id"].(map[string]any)["S"])

		writeJSON(t, writer, map[string]any{
			"Item": map[string]any{
				"id":      map[string]any{"S": "txn-1"},
				"user_id": map[string]any{"S": "user-1"},
				"amount":  map[string]any{"N": "42"},
			},
		})
	})

	var got testTransaction
	err := client.GetItem(context.Background(), "transactions", map[string]any{"id": "txn-1"}, &got)
	require.NoError(t, err)
	assert.Equal(t, testTransaction{ID: "txn-1", UserID: "user-1", Amount: 42}, got)
}

func TestDynamoDBGetItemNotFound(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any) {
		assert.Equal(t, "DynamoDB_20120810.GetItem", request.Header.Get("X-Amz-Target"))
		assert.Equal(t, "transactions", payload["TableName"])
		writeJSON(t, writer, map[string]any{})
	})

	var got testTransaction
	err := client.GetItem(context.Background(), "transactions", map[string]any{"id": "missing"}, &got)
	require.ErrorIs(t, err, ErrItemNotFound)
}

func TestDynamoDBGetItemConsistent(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, _ *http.Request, payload map[string]any) {
		assert.Equal(t, true, payload["ConsistentRead"])
		writeJSON(t, writer, map[string]any{
			"Item": map[string]any{
				"id":      map[string]any{"S": "txn-1"},
				"user_id": map[string]any{"S": "user-1"},
				"amount":  map[string]any{"N": "42"},
			},
		})
	})

	var got testTransaction
	err := client.GetItemConsistent(context.Background(), "transactions", map[string]any{"id": "txn-1"}, &got)
	require.NoError(t, err)
	assert.Equal(t, "txn-1", got.ID)
}

func TestDynamoDBQueryItemsConsistent(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, _ *http.Request, payload map[string]any) {
		assert.Equal(t, true, payload["ConsistentRead"])
		assert.Equal(t, float64(10), payload["Limit"])
		assert.Equal(t, "PK = :ownerPK AND SK BETWEEN :from AND :through", payload["KeyConditionExpression"])
		writeJSON(t, writer, map[string]any{
			"Items": []map[string]any{
				{"id": map[string]any{"S": "txn-1"}, "user_id": map[string]any{"S": "user-1"}, "amount": map[string]any{"N": "42"}},
			},
			"LastEvaluatedKey": map[string]any{
				"PK": map[string]any{"S": "USER#user-1"},
				"SK": map[string]any{"S": "SYNC#CHANGE#00000000000000000011"},
			},
		})
	})

	var got []testTransaction
	more, err := client.QueryItemsConsistent(
		context.Background(),
		"transactions",
		"PK = :ownerPK AND SK BETWEEN :from AND :through",
		map[string]any{":ownerPK": "USER#user-1", ":from": "SYNC#CHANGE#1", ":through": "SYNC#CHANGE#10"},
		10,
		&got,
	)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, "txn-1", got[0].ID)
	assert.True(t, more)
}

func TestDynamoDBTransactWrite(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any) {
		assert.Equal(t, "DynamoDB_20120810.TransactWriteItems", request.Header.Get("X-Amz-Target"))

		items := payload["TransactItems"].([]any)
		require.Len(t, items, 2)

		put := items[0].(map[string]any)["Put"].(map[string]any)
		assert.Equal(t, "transactions", put["TableName"])
		assert.Equal(t, "attribute_not_exists(id)", put["ConditionExpression"])
		assert.Equal(t, "txn-1", put["Item"].(map[string]any)["id"].(map[string]any)["S"])

		update := items[1].(map[string]any)["Update"].(map[string]any)
		assert.Equal(t, "SET amount = amount + :delta", update["UpdateExpression"])
		assert.Equal(t, "txn-2", update["Key"].(map[string]any)["id"].(map[string]any)["S"])

		writeJSON(t, writer, map[string]any{})
	})

	err := client.TransactWrite(context.Background(),
		WriteOp{Kind: WritePut, Table: "transactions", Item: testTransaction{ID: "txn-1"}, Condition: "attribute_not_exists(id)"},
		WriteOp{Kind: WriteUpdate, Table: "transactions", Key: map[string]any{"id": "txn-2"}, UpdateExpr: "SET amount = amount + :delta", Values: map[string]any{":delta": 5}},
	)
	require.NoError(t, err)
}

func TestDynamoDBTransactWriteRequiresOps(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any) {
		t.Fatal("no request expected")
	})

	require.Error(t, client.TransactWrite(context.Background()))
}

func TestDynamoDBTransactWriteCheckRequiresCondition(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any) {
		t.Fatal("no request expected")
	})

	err := client.TransactWrite(context.Background(), WriteOp{
		Kind:  WriteCheck,
		Table: "transactions",
		Key:   map[string]any{"id": "txn-1"},
	})

	require.EqualError(t, err, "write check requires a condition")
}

func TestDynamoDBDeleteItem(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any) {
		assert.Equal(t, "DynamoDB_20120810.DeleteItem", request.Header.Get("X-Amz-Target"))
		assert.Equal(t, "transactions", payload["TableName"])

		key := payload["Key"].(map[string]any)
		assert.Equal(t, "txn-1", key["id"].(map[string]any)["S"])

		writeJSON(t, writer, map[string]any{})
	})

	err := client.DeleteItem(context.Background(), "transactions", map[string]any{"id": "txn-1"})
	require.NoError(t, err)
}

func TestDynamoDBUpdateItem(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any) {
		assert.Equal(t, "DynamoDB_20120810.UpdateItem", request.Header.Get("X-Amz-Target"))
		assert.Equal(t, "transactions", payload["TableName"])
		assert.Equal(t, "SET amount = :amount", payload["UpdateExpression"])
		assert.Equal(t, "attribute_exists(id)", payload["ConditionExpression"])
		assert.Equal(t, "ALL_NEW", payload["ReturnValues"])

		key := payload["Key"].(map[string]any)
		assert.Equal(t, "txn-1", key["id"].(map[string]any)["S"])

		values := payload["ExpressionAttributeValues"].(map[string]any)
		assert.Equal(t, "99", values[":amount"].(map[string]any)["N"])

		writeJSON(t, writer, map[string]any{
			"Attributes": map[string]any{
				"id":      map[string]any{"S": "txn-1"},
				"user_id": map[string]any{"S": "user-1"},
				"amount":  map[string]any{"N": "99"},
			},
		})
	})

	var got testTransaction
	err := client.UpdateItem(
		context.Background(),
		"transactions",
		map[string]any{"id": "txn-1"},
		"SET amount = :amount",
		map[string]any{":amount": 99},
		nil,
		"attribute_exists(id)",
		&got,
	)
	require.NoError(t, err)
	assert.Equal(t, testTransaction{ID: "txn-1", UserID: "user-1", Amount: 99}, got)
}

func TestDynamoDBUpdateItemWithoutOptionalFields(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any) {
		assert.Equal(t, "DynamoDB_20120810.UpdateItem", request.Header.Get("X-Amz-Target"))
		assert.Equal(t, "transactions", payload["TableName"])
		assert.Equal(t, "SET amount = amount + :increment", payload["UpdateExpression"])

		key := payload["Key"].(map[string]any)
		assert.Equal(t, "txn-2", key["id"].(map[string]any)["S"])

		assert.NotContains(t, payload, "ExpressionAttributeValues")
		assert.NotContains(t, payload, "ConditionExpression")

		writeJSON(t, writer, map[string]any{})
	})

	err := client.UpdateItem(
		context.Background(),
		"transactions",
		map[string]any{"id": "txn-2"},
		"SET amount = amount + :increment",
		map[string]any{},
		nil,
		"",
		nil,
	)
	require.NoError(t, err)
}

func TestDynamoDBUpdateItemConditionalCheckFailed(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, _ *http.Request, _ map[string]any) {
		writer.WriteHeader(http.StatusBadRequest)
		writeJSON(t, writer, map[string]any{
			"__type":  "com.amazonaws.dynamodb.v20120810#ConditionalCheckFailedException",
			"message": "The conditional request failed",
		})
	})

	err := client.UpdateItem(
		context.Background(),
		"wallets",
		map[string]any{"PK": "USER#owner-1", "SK": "WALLET#missing"},
		"SET #name = :name",
		map[string]any{":name": "Updated"},
		map[string]string{"#name": "Name"},
		"attribute_exists(PK)",
		nil,
	)

	require.ErrorIs(t, err, ErrItemNotFound)
}

func TestDynamoDBQueryItemsWithIndex(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any) {
		assert.Equal(t, "DynamoDB_20120810.Query", request.Header.Get("X-Amz-Target"))
		assert.Equal(t, "transactions", payload["TableName"])
		assert.Equal(t, "GSI1_PK = :user_id", payload["KeyConditionExpression"])
		assert.Equal(t, "GSI1", payload["IndexName"])

		values := payload["ExpressionAttributeValues"].(map[string]any)
		assert.Equal(t, "user-1", values[":user_id"].(map[string]any)["S"])

		writeJSON(t, writer, map[string]any{
			"Items": []map[string]any{
				{
					"id":      map[string]any{"S": "txn-1"},
					"user_id": map[string]any{"S": "user-1"},
					"amount":  map[string]any{"N": "42"},
				},
				{
					"id":      map[string]any{"S": "txn-2"},
					"user_id": map[string]any{"S": "user-1"},
					"amount":  map[string]any{"N": "100"},
				},
			},
		})
	})

	var got []testTransaction
	_, err := client.QueryItemsWithPagination(
		context.Background(),
		"transactions",
		"GSI1_PK = :user_id",
		map[string]any{":user_id": "user-1"},
		"GSI1",
		"",
		0,
		"",
		&got,
	)
	require.NoError(t, err)

	want := []testTransaction{
		{ID: "txn-1", UserID: "user-1", Amount: 42},
		{ID: "txn-2", UserID: "user-1", Amount: 100},
	}
	assert.Equal(t, want, got)
}

func TestDynamoDBQueryItemsWithPagination(t *testing.T) {
	cursor, err := encodeCursor(map[string]types.AttributeValue{
		"PK": &types.AttributeValueMemberS{Value: "USER#user-1"},
		"SK": &types.AttributeValueMemberS{Value: "TX#2026-04-01#tx-1"},
	})
	require.NoError(t, err)

	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any) {
		assert.Equal(t, "DynamoDB_20120810.Query", request.Header.Get("X-Amz-Target"))
		assert.Equal(t, "transactions", payload["TableName"])
		assert.Equal(t, float64(10), payload["Limit"])

		startKey := payload["ExclusiveStartKey"].(map[string]any)
		assert.Equal(t, "USER#user-1", startKey["PK"].(map[string]any)["S"])
		assert.Equal(t, "TX#2026-04-01#tx-1", startKey["SK"].(map[string]any)["S"])

		writeJSON(t, writer, map[string]any{
			"Items": []map[string]any{
				{
					"id":      map[string]any{"S": "txn-3"},
					"user_id": map[string]any{"S": "user-1"},
					"amount":  map[string]any{"N": "200"},
				},
			},
			"LastEvaluatedKey": map[string]any{
				"PK": map[string]any{"S": "USER#user-1"},
				"SK": map[string]any{"S": "TX#2026-04-02#tx-2"},
			},
		})
	})

	var got []testTransaction
	returnedCursor, err := client.QueryItemsWithPagination(
		context.Background(),
		"transactions",
		"user_id = :user_id",
		map[string]any{":user_id": "user-1"},
		"",
		"",
		10,
		cursor,
		&got,
	)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, testTransaction{ID: "txn-3", UserID: "user-1", Amount: 200}, got[0])
	assert.NotEmpty(t, returnedCursor)
}

func TestDynamoDBQueryItemsWithPaginationInvalidCursor(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any) {
		writeJSON(t, writer, map[string]any{})
	})

	var got []testTransaction
	_, err := client.QueryItemsWithPagination(
		context.Background(),
		"transactions",
		"user_id = :user_id",
		map[string]any{":user_id": "user-1"},
		"",
		"",
		10,
		"random",
		&got,
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "decode cursor")
	assert.Equal(t, http.StatusBadRequest, utils.ErrorStatusCode(err))
}

func TestDynamoDBScanItems(t *testing.T) {
	client := newTestClient(t, func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any) {
		assert.Equal(t, "DynamoDB_20120810.Scan", request.Header.Get("X-Amz-Target"))
		assert.Equal(t, "transactions", payload["TableName"])
		assert.Equal(t, "user_id = :user_id", payload["FilterExpression"])

		values := payload["ExpressionAttributeValues"].(map[string]any)
		assert.Equal(t, "user-1", values[":user_id"].(map[string]any)["S"])

		writeJSON(t, writer, map[string]any{
			"Items": []map[string]any{
				{
					"id":      map[string]any{"S": "txn-1"},
					"user_id": map[string]any{"S": "user-1"},
					"amount":  map[string]any{"N": "42"},
				},
			},
		})
	})

	var got []testTransaction
	err := client.ScanItems(
		context.Background(),
		"transactions",
		"user_id = :user_id",
		map[string]any{":user_id": "user-1"},
		&got,
	)
	require.NoError(t, err)

	want := []testTransaction{{ID: "txn-1", UserID: "user-1", Amount: 42}}
	assert.Equal(t, want, got)
}

func newTestClient(t *testing.T, handler func(t *testing.T, writer http.ResponseWriter, request *http.Request, payload map[string]any)) *DynamoDB {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/x-amz-json-1.0")

		defer request.Body.Close()

		payload := map[string]any{}
		err := json.NewDecoder(request.Body).Decode(&payload)
		require.NoError(t, err)

		handler(t, writer, request, payload)
	}))
	t.Cleanup(server.Close)

	t.Setenv("ENVIRONMENT", "local")
	t.Setenv("AWS_DYNAMODB_ENDPOINT", server.URL)

	return NewDynamoDBClientWithConfig(aws.Config{
		Region:      "us-east-1",
		HTTPClient:  server.Client(),
		Credentials: aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider("test", "test", "test")),
	})
}

func writeJSON(t *testing.T, writer http.ResponseWriter, body map[string]any) {
	t.Helper()

	err := json.NewEncoder(writer).Encode(body)
	require.NoError(t, err)
}

func equalTransactions(got, want []testTransaction) bool {
	if len(got) != len(want) {
		return false
	}

	for index := range got {
		if got[index] != want[index] {
			return false
		}
	}

	return true
}
