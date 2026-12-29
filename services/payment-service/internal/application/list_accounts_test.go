package application

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/domain"
)

func TestNewListAccounts_RequiresDependencies(t *testing.T) {
	// when
	listAccounts, err := NewListAccounts(nil)

	// then
	if listAccounts != nil || err == nil {
		t.Fatalf("NewListAccounts() = (%v, %v)", listAccounts, err)
	}
}

func TestListAccounts_ReturnsAccounts(t *testing.T) {
	// given
	want := []domain.Account{{PolicyAccountNumber: "SYN-ACCOUNT-A"}}
	listAccounts, err := NewListAccounts(&fakeAccountStore{accounts: want})
	if err != nil {
		t.Fatal(err)
	}

	// when
	got, err := listAccounts.Execute(t.Context())

	// then
	if err != nil || len(got) != 1 || got[0] != want[0] {
		t.Fatalf("Execute() = (%+v, %v), want %+v", got, err, want)
	}
}

func TestListAccounts_PreservesFailure(t *testing.T) {
	// given
	storeErr := errors.New("storage marker")
	listAccounts, err := NewListAccounts(&fakeAccountStore{err: storeErr})
	if err != nil {
		t.Fatal(err)
	}

	// when
	_, err = listAccounts.Execute(t.Context())

	// then
	if !errors.Is(err, storeErr) {
		t.Fatalf("error = %v, want storage marker", err)
	}
}

type fakeAccountStore struct {
	accounts      []domain.Account
	balance       domain.AccountBalance
	err           error
	accountNumber string
	businessDate  time.Time
}

func (store *fakeAccountStore) ListAccounts(context.Context) ([]domain.Account, error) {
	return store.accounts, store.err
}

func (store *fakeAccountStore) ReadAccountBalance(
	_ context.Context,
	accountNumber string,
	businessDate time.Time,
) (domain.AccountBalance, error) {
	store.accountNumber = accountNumber
	store.businessDate = businessDate
	return store.balance, store.err
}
