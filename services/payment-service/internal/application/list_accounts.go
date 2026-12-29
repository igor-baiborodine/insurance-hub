// Package application owns Payment use cases, the ports they consume and their failures.
package application

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/domain"
)

var (
	// ErrAccountNotFound reports that no Payment account has the submitted account number.
	ErrAccountNotFound = errors.New("payment account not found")
	// ErrStorageUnavailable reports that Payment cannot start a storage operation.
	ErrStorageUnavailable = errors.New("payment storage unavailable")
)

// AccountStore reads Payment accounts and their dated balances.
type AccountStore interface {
	ListAccounts(context.Context) ([]domain.Account, error)
	ReadAccountBalance(context.Context, string, time.Time) (domain.AccountBalance, error)
}

// ListAccounts returns every Payment account.
type ListAccounts struct{ accounts AccountStore }

// NewListAccounts wires the account list query.
func NewListAccounts(accounts AccountStore) (*ListAccounts, error) {
	if accounts == nil {
		return nil, errors.New("list accounts: account store is required")
	}
	return &ListAccounts{accounts: accounts}, nil
}

// Execute returns every Payment account without imposing an order.
func (useCase *ListAccounts) Execute(ctx context.Context) ([]domain.Account, error) {
	accounts, err := useCase.accounts.ListAccounts(ctx)
	if err != nil {
		return nil, fmt.Errorf("list payment accounts: %w", err)
	}
	return accounts, nil
}
