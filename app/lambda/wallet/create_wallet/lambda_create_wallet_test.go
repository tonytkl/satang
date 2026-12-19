package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/aws/aws-lambda-go/events"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tonytkl/satang/clients"
	"github.com/tonytkl/satang/wallet"
)

// MockWalletService is a mock implementation of wallet.Service
// used to validate the lambda request flow.
type MockWalletService struct {
	PrepareCreateWalletFunc func(ownerID string, name string, currency string, walletType string) (wallet.Wallet, clients.WriteOp, error)
}

func (m *MockWalletService) CreateWallet(ctx context.Context, ownerID string, name string, currency string, walletType string) (wallet.Wallet, error) {
	return wallet.Wallet{}, nil
}

func (m *MockWalletService) PrepareCreateWallet(ownerID string, name string, currency string, walletType string) (wallet.Wallet, clients.WriteOp, error) {
	if m.PrepareCreateWalletFunc != nil {
		return m.PrepareCreateWalletFunc(ownerID, name, currency, walletType)
	}
	return wallet.Wallet{}, clients.WriteOp{Table: "wallet"}, nil
}

func (m *MockWalletService) ListWallets(ctx context.Context, ownerID string, cursor string, limit int32) ([]wallet.Wallet, string, error) {
	return nil, "", nil
}

func (m *MockWalletService) GetWallet(ctx context.Context, ownerID string, walletID string) (wallet.Wallet, error) {
	return wallet.Wallet{}, nil
}

func (m *MockWalletService) EditWallet(ctx context.Context, ownerID string, walletID string, changedFields map[string]any) (wallet.Wallet, error) {
	return wallet.Wallet{}, nil
}

func (m *MockWalletService) SetActiveWallet(ctx context.Context, ownerID string, walletID string, isActive bool) error {
	return nil
}

type MockWriter struct {
	ops []clients.WriteOp
	err error
}

func (m *MockWriter) TransactWrite(ctx context.Context, ops ...clients.WriteOp) error {
	m.ops = ops
	return m.err
}

func newHandler(walletService wallet.Service, writer clients.TransactionalWriter) *createWalletLambda {
	return &createWalletLambda{walletService: walletService, writer: writer}
}

func TestHandle_ValidPayload(t *testing.T) {
	payload := createWalletRequest{
		Name:       "Main Wallet",
		Currency:   "USD",
		WalletType: "debit",
	}

	body, err := json.Marshal(payload)
	require.NoError(t, err)

	mockService := &MockWalletService{
		PrepareCreateWalletFunc: func(ownerID string, name string, currency string, walletType string) (wallet.Wallet, clients.WriteOp, error) {
			assert.Equal(t, "1", ownerID)
			assert.Equal(t, "Main Wallet", name)
			assert.Equal(t, "USD", currency)
			assert.Equal(t, "debit", walletType)
			return wallet.Wallet{
				ID:       "wallet-1",
				OwnerID:  ownerID,
				Name:     name,
				Currency: currency,
				Type:     wallet.WalletTypeDebit,
			}, clients.WriteOp{Table: "wallet"}, nil
		},
	}

	handler := newHandler(mockService, &MockWriter{})
	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{Body: string(body)})

	require.NoError(t, err)
	assert.Equal(t, http.StatusCreated, response.StatusCode)
}

func TestHandle_InvalidJSONPayload(t *testing.T) {
	handler := newHandler(&MockWalletService{}, &MockWriter{})
	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{Body: "invalid json"})

	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, response.StatusCode)

	var errResp errorResponse
	err = json.Unmarshal([]byte(response.Body), &errResp)
	require.NoError(t, err)
	assert.Equal(t, "Invalid JSON payload", errResp.Message)
}

func TestHandle_MissingWalletType(t *testing.T) {
	payload := createWalletRequest{
		Name:     "Main Wallet",
		Currency: "USD",
	}

	body, err := json.Marshal(payload)
	require.NoError(t, err)

	handler := newHandler(&MockWalletService{}, &MockWriter{})
	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{Body: string(body)})

	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, response.StatusCode)

	var errResp errorResponse
	err = json.Unmarshal([]byte(response.Body), &errResp)
	require.NoError(t, err)
	assert.Equal(t, "type is required", errResp.Message)
}

func TestHandle_ServiceErrorReturnsInternalServerError(t *testing.T) {
	payload := createWalletRequest{
		Name:       "Main Wallet",
		Currency:   "USD",
		WalletType: "debit",
	}

	body, err := json.Marshal(payload)
	require.NoError(t, err)

	mockService := &MockWalletService{
		PrepareCreateWalletFunc: func(ownerID string, name string, currency string, walletType string) (wallet.Wallet, clients.WriteOp, error) {
			return wallet.Wallet{}, clients.WriteOp{}, assert.AnError
		},
	}

	writer := &MockWriter{}
	handler := newHandler(mockService, writer)
	response, err := handler.Handle(context.Background(), events.APIGatewayV2HTTPRequest{Body: string(body)})

	require.NoError(t, err)
	assert.Equal(t, http.StatusInternalServerError, response.StatusCode)

	var errResp errorResponse
	err = json.Unmarshal([]byte(response.Body), &errResp)
	require.NoError(t, err)
	assert.Equal(t, assert.AnError.Error(), errResp.Message)
	assert.Nil(t, writer.ops)
}

var _ wallet.Service = (*MockWalletService)(nil)

func TestHandle_CreatesWalletWithoutTransaction(t *testing.T) {
	body, err := json.Marshal(createWalletRequest{Name: "Main Wallet", WalletType: "debit"})
	require.NoError(t, err)

	walletService := &MockWalletService{
		PrepareCreateWalletFunc: func(ownerID string, name string, currency string, walletType string) (wallet.Wallet, clients.WriteOp, error) {
			return wallet.Wallet{ID: "wallet-1", OwnerID: ownerID, Name: name, Currency: "THB", Type: wallet.WalletTypeDebit}, clients.WriteOp{Table: "wallet"}, nil
		},
	}

	writer := &MockWriter{}
	response, err := newHandler(walletService, writer).Handle(context.Background(), events.APIGatewayV2HTTPRequest{Body: string(body)})

	require.NoError(t, err)
	assert.Equal(t, http.StatusCreated, response.StatusCode)
	require.Len(t, writer.ops, 1)
	assert.Equal(t, "wallet", writer.ops[0].Table)
}

func TestHandle_CommitErrorReturnsInternalServerError(t *testing.T) {
	body, err := json.Marshal(createWalletRequest{Name: "Main Wallet", WalletType: "debit"})
	require.NoError(t, err)

	writer := &MockWriter{err: assert.AnError}
	response, err := newHandler(&MockWalletService{}, writer).Handle(context.Background(), events.APIGatewayV2HTTPRequest{Body: string(body)})

	require.NoError(t, err)
	assert.Equal(t, http.StatusInternalServerError, response.StatusCode)
}

func TestHandle_RetryableErrors(t *testing.T) {
	tests := []struct {
		name      string
		walletErr error
		writeErr  error
	}{
		{name: "wallet preparation", walletErr: context.DeadlineExceeded},
		{name: "wallet write", writeErr: context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			walletService := &MockWalletService{PrepareCreateWalletFunc: func(string, string, string, string) (wallet.Wallet, clients.WriteOp, error) {
				return wallet.Wallet{}, clients.WriteOp{}, tt.walletErr
			}}
			response, err := newHandler(walletService, &MockWriter{err: tt.writeErr}).Handle(context.Background(), events.APIGatewayV2HTTPRequest{Body: `{"name":"Main","walletType":"debit"}`})
			require.NoError(t, err)
			assert.Equal(t, http.StatusGatewayTimeout, response.StatusCode)
		})
	}
}

func TestHandle_InvalidWalletType(t *testing.T) {
	response, err := newHandler(wallet.NewService(nil), &MockWriter{}).Handle(context.Background(), events.APIGatewayV2HTTPRequest{Body: `{"walletType":"invalid"}`})
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, response.StatusCode)
}

func TestValidatePayload_EmptyWalletType(t *testing.T) {
	err := validatePayload(createWalletRequest{WalletType: "   "})
	require.Error(t, err)
	assert.Equal(t, "type is required", err.Error())
}

func TestValidatePayload_ValidWalletType(t *testing.T) {
	err := validatePayload(createWalletRequest{WalletType: "credit"})
	require.NoError(t, err)
}
