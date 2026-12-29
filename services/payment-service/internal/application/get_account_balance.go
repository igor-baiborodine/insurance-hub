package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/domain"
)

// GetAccountBalance returns one Payment account with its balance on the current UTC business date.
type GetAccountBalance struct {
	accounts AccountStore
	now      func() time.Time
}

// NewGetAccountBalance wires the dated-balance query. The clock defines the UTC business date.
func NewGetAccountBalance(accounts AccountStore, now func() time.Time) (*GetAccountBalance, error) {
	if accounts == nil || now == nil {
		return nil, errors.New("get account balance: all dependencies are required")
	}
	return &GetAccountBalance{accounts: accounts, now: now}, nil
}

// Execute returns one account with its exact balance on the current UTC business date.
func (useCase *GetAccountBalance) Execute(
	ctx context.Context,
	accountNumber string,
) (domain.AccountBalance, error) {
	instant := useCase.now().UTC()
	businessDate := time.Date(
		instant.Year(), instant.Month(), instant.Day(), 0, 0, 0, 0, time.UTC,
	)
	account, err := useCase.accounts.ReadAccountBalance(ctx, accountNumber, businessDate)
	if err != nil {
		return domain.AccountBalance{}, fmt.Errorf("read payment account balance: %w", err)
	}
	return account, nil
}
