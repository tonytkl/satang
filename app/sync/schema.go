package sync

import (
	"encoding/json"
	"time"
)

const (
	ProtocolVersion   = 1
	MaxOperations     = 10
	MaxRecordBytes    = 16 * 1024
	MaxRequestBytes   = 512 * 1024
	MaxChangesPerPage = 10
)

type EntityType string

const (
	EntityWallet      EntityType = "wallet"
	EntityCategory    EntityType = "category"
	EntityTransaction EntityType = "transaction"
)

type Action string

const (
	ActionUpsert Action = "upsert"
	ActionDelete Action = "delete"
)

type Request struct {
	Version      int         `json:"version"`
	Cursor       string      `json:"cursor,omitempty"`
	Continuation string      `json:"continuation,omitempty"`
	Operations   []Operation `json:"operations"`
}

type Operation struct {
	OperationID string          `json:"operationId"`
	EntityType  EntityType      `json:"entityType"`
	Action      Action          `json:"action"`
	ID          string          `json:"id"`
	UpdatedAt   string          `json:"updatedAt"`
	Record      json.RawMessage `json:"record,omitempty"`
}

type WalletRecord struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Currency  string  `json:"currency"`
	Balance   float64 `json:"balance"`
	Type      string  `json:"type"`
	IsActive  bool    `json:"isActive"`
	CreatedAt string  `json:"createdAt"`
}

type CategoryRecord struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	IsActive  bool   `json:"isActive"`
	CreatedAt string `json:"createdAt"`
}

type TransactionRecord struct {
	ID           string  `json:"id"`
	WalletID     string  `json:"walletId"`
	WalletName   string  `json:"walletName"`
	Type         string  `json:"type"`
	Amount       float64 `json:"amount"`
	Currency     string  `json:"currency"`
	CategoryID   string  `json:"categoryId"`
	CategoryName string  `json:"categoryName"`
	Description  *string `json:"description,omitempty"`
	Date         string  `json:"date"`
	ImageURL     *string `json:"imageUrl,omitempty"`
	CreatedAt    string  `json:"createdAt"`
}

type MutationStatus string

const (
	StatusAccepted MutationStatus = "accepted"
	StatusConflict MutationStatus = "conflict"
	StatusRejected MutationStatus = "rejected"
)

type MutationResult struct {
	OperationID string          `json:"operationId"`
	EntityType  EntityType      `json:"entityType"`
	ID          string          `json:"id"`
	Status      MutationStatus  `json:"status"`
	Code        string          `json:"code,omitempty"`
	Message     string          `json:"message,omitempty"`
	UpdatedAt   *time.Time      `json:"updatedAt,omitempty"`
	Revision    int64           `json:"revision,omitempty"`
	Deleted     bool            `json:"deleted,omitempty"`
	Record      json.RawMessage `json:"record,omitempty"`
}

type Change struct {
	Revision   int64           `json:"revision"`
	EntityType EntityType      `json:"entityType"`
	ID         string          `json:"id"`
	UpdatedAt  time.Time       `json:"updatedAt"`
	Deleted    bool            `json:"deleted"`
	Record     json.RawMessage `json:"record,omitempty"`
}

type Response struct {
	Version      int              `json:"version"`
	Cursor       string           `json:"cursor"`
	Continuation string           `json:"continuation,omitempty"`
	Results      []MutationResult `json:"results"`
	Changes      []Change         `json:"changes"`
}
