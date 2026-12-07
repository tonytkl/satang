package transaction

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/tonytkl/satang/clients"
	"github.com/tonytkl/satang/repository"
	"github.com/tonytkl/satang/utils"
)

// ErrTransactionNotFound is returned when no transaction matches the query.
var ErrTransactionNotFound = errors.New("transaction not found")

// Repository defines persistence operations for transactions.
type Repository interface {
	PrepareCreateTransaction(transaction *Transaction) clients.WriteOp
	GetTransaction(ctx context.Context, ownerID string, transactionID string) (*Transaction, error)
	PrepareEditTransaction(ownerID string, transactionID string, changedFields map[string]any) (clients.WriteOp, error)
	DeleteTransaction(ctx context.Context, ownerID string, transactionID string) error
	ListTransactionsOfSubModel(ctx context.Context, subModelName string, targetID string, ownerID string, fromDate time.Time, toDate time.Time, cursor string, limit int32) ([]Transaction, string, error)
}

type transactionRepository struct {
	db             clients.DynamoDBClient
	tableName      string
	baseRepository repository.BaseRepository[*Transaction]
}

// NewRepository creates a transaction repository backed by DynamoDB.
func NewRepository(db clients.DynamoDBClient, tableName string) Repository {
	return &transactionRepository{
		db:             db,
		tableName:      tableName,
		baseRepository: repository.NewBaseRepository(db, tableName, "TX", func() *Transaction { return &Transaction{} }),
	}
}

// PrepareCreateTransaction builds an insert op (fails if the item exists) for use in an atomic write.
func (repository *transactionRepository) PrepareCreateTransaction(transaction *Transaction) clients.WriteOp {
	repository.populateKeys(transaction)

	return clients.WriteOp{
		Kind:      clients.WritePut,
		Table:     repository.tableName,
		Item:      transaction,
		Condition: "attribute_not_exists(PK)",
	}
}

func (repository *transactionRepository) populateKeys(transaction *Transaction) {
	transaction.PK = utils.GetPartitionKey("USER", transaction.OwnerID)
	transaction.SK = utils.GetPartitionKey("TX", transaction.ID)

	populateTransactionIndexes(transaction)

	if transaction.CreatedAt.IsZero() {
		transaction.SetCreatedAt(time.Now().UTC())
	}
	if transaction.UpdatedAt.IsZero() {
		transaction.SetUpdatedAt(transaction.CreatedAt)
	}
}

func populateTransactionIndexes(transaction *Transaction) {
	sortingKey := utils.GetPartitionKeyWithDate("TX", transaction.Date, transaction.ID)

	transaction.GSI_ByDatePK = utils.GetPartitionKey("USER", transaction.OwnerID)
	transaction.GSI_ByDateSK = sortingKey
	transaction.GSI_ByCategoryPK = utils.GetPartitionKeySubModel("USER", transaction.OwnerID, "TX_CATEGORY", transaction.CategoryID)
	transaction.GSI_ByCategorySK = sortingKey
	transaction.GSI_ByWalletPK = utils.GetPartitionKeySubModel("USER", transaction.OwnerID, "TX_WALLET", transaction.WalletID)
	transaction.GSI_ByWalletSK = sortingKey
}

func (repository *transactionRepository) GetTransaction(ctx context.Context, ownerID string, transactionID string) (*Transaction, error) {
	return repository.baseRepository.Get(ctx, ownerID, transactionID)
}

// PrepareEditTransaction builds a conditional update for an atomic edit transaction.
func (repository *transactionRepository) PrepareEditTransaction(ownerID string, transactionID string, changedFields map[string]any) (clients.WriteOp, error) {
	updatedFields, err := repository.updatedFields(ownerID, transactionID, changedFields)
	if err != nil {
		return clients.WriteOp{}, err
	}
	if ownerID == "" {
		return clients.WriteOp{}, errors.New("owner ID is required")
	}
	if transactionID == "" {
		return clients.WriteOp{}, errors.New("item ID is required")
	}
	if len(changedFields) == 0 {
		return clients.WriteOp{}, utils.ValidationError(errors.New("Update payload is required"))
	}

	raw := make(map[string]any, len(updatedFields)+1)
	for key, value := range updatedFields {
		raw[key] = value
	}
	raw["UpdatedAt"] = time.Now().UTC()

	delete(raw, "PK")
	delete(raw, "SK")
	delete(raw, "ID")
	delete(raw, "OwnerID")
	delete(raw, "CreatedAt")

	attributes := make([]string, 0, len(raw))
	for attribute := range raw {
		attributes = append(attributes, attribute)
	}
	sort.Strings(attributes)

	setParts := make([]string, 0, len(attributes))
	values := map[string]any{":id": transactionID}
	names := make(map[string]string, len(attributes))
	for index, attribute := range attributes {
		namePlaceholder := fmt.Sprintf("#n%d", index)
		valuePlaceholder := fmt.Sprintf(":v%d", index)
		setParts = append(setParts, namePlaceholder+" = "+valuePlaceholder)
		names[namePlaceholder] = attribute
		values[valuePlaceholder] = raw[attribute]
	}

	return clients.WriteOp{
		Kind:       clients.WriteUpdate,
		Table:      repository.tableName,
		Key:        map[string]any{"PK": utils.GetPartitionKey("USER", ownerID), "SK": utils.GetPartitionKey("TX", transactionID)},
		UpdateExpr: "SET " + strings.Join(setParts, ","),
		Values:     values,
		Names:      names,
		Condition:  "attribute_exists(PK) AND attribute_exists(SK) AND ID = :id",
	}, nil
}

func (repository *transactionRepository) updatedFields(ownerID string, transactionID string, changedFields map[string]any) (map[string]any, error) {
	updatedFields := make(map[string]any, len(changedFields)+5)
	for key, value := range changedFields {
		updatedFields[key] = value
	}

	indexFields := &Transaction{
		ID:      transactionID,
		OwnerID: ownerID,
	}
	walletID, hasWallet := updatedFields["WalletID"].(string)
	if hasWallet {
		indexFields.WalletID = walletID
	}
	categoryID, hasCategory := updatedFields["CategoryID"].(string)
	if hasCategory {
		indexFields.CategoryID = categoryID
	}

	dateValue, hasDate := updatedFields["Date"]
	if hasDate {
		transactionDate, ok := dateValue.(time.Time)
		if !ok {
			return nil, errors.New("Date must be time.Time")
		}

		indexFields.Date = transactionDate
	}

	populateTransactionIndexes(indexFields)
	if hasWallet {
		updatedFields["GSI_ByWalletPK"] = indexFields.GSI_ByWalletPK
	}
	if hasCategory {
		updatedFields["GSI_ByCategoryPK"] = indexFields.GSI_ByCategoryPK
	}
	if hasDate {
		updatedFields["GSI_ByDateSK"] = indexFields.GSI_ByDateSK
		updatedFields["GSI_ByCategorySK"] = indexFields.GSI_ByCategorySK
		updatedFields["GSI_ByWalletSK"] = indexFields.GSI_ByWalletSK
	}

	return updatedFields, nil
}

func (repository *transactionRepository) DeleteTransaction(ctx context.Context, ownerID string, transactionID string) error {
	return repository.baseRepository.Delete(ctx, ownerID, transactionID)
}

// ListByGSI lists transactions using the provided GSI name and partition key prefix.
func (repository *transactionRepository) ListTransactionsOfSubModel(ctx context.Context, subModelName string, targetID string, ownerID string, fromDate time.Time, toDate time.Time, cursor string, limit int32) ([]Transaction, string, error) {
	// Getting partition keys based on models
	indexName, indexPartitionKey, indexSortingKey, err := getIndexPartitionKeyAndSortingKey(subModelName)
	if err != nil {
		return nil, "", err
	}

	// Forming datetime config
	if fromDate.After(toDate) {
		return nil, "", errors.New("from date must not be after to date")
	}
	fromSK := utils.GetPartitionKeyWithDate("TX", fromDate, "")
	toSK := utils.GetPartitionKeyWithDate("TX", toDate, "")

	// Forming query expression
	queryExpression := indexPartitionKey + " = :indexPK AND " + indexSortingKey + " BETWEEN :from AND :to"
	var expressionValues map[string]any
	if strings.ToUpper(subModelName) == "DATE" {
		expressionValues = map[string]any{
			":indexPK": utils.GetPartitionKey("USER", ownerID),
			":from":    fromSK,
			":to":      toSK,
		}
	} else {
		expressionValues = map[string]any{
			":indexPK": utils.GetPartitionKeySubModel("USER", ownerID, "TX_"+strings.ToUpper(subModelName), targetID),
			":from":    fromSK,
			":to":      toSK,
		}
	}

	transactions := []Transaction{}

	encodedNextCursor, err := repository.db.QueryItemsWithPagination(
		ctx,
		repository.tableName,
		queryExpression,
		expressionValues,
		indexName,
		"", // no filter
		limit,
		cursor,
		&transactions,
	)

	if err != nil {
		return nil, "", fmt.Errorf("query transaction by ID: %w", err)
	}

	return transactions, encodedNextCursor, nil
}

// getIndexPartitionKeyAndSortingKey resolves a submodel name to its DynamoDB GSI name and key attributes.
func getIndexPartitionKeyAndSortingKey(model string) (string, string, string, error) {
	switch model {
	case "date":
		return "GSI1", "GSI1_PK", "GSI1_SK", nil
	case "wallet":
		return "GSI2", "GSI2_PK", "GSI2_SK", nil
	case "category":
		return "GSI3", "GSI3_PK", "GSI3_SK", nil
	default:
		return "", "", "", fmt.Errorf("unsupported model name: %s", model)
	}
}
