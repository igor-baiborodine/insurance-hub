package application

import (
	"errors"
	"testing"
	"time"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/domain"
)

func TestNewGetAccountBalance_RequiresDependencies(t *testing.T) {
	// given
	store := &fakeAccountStore{}
	for _, test := range []struct {
		name  string
		store AccountStore
		now   func() time.Time
	}{
		{"missing store", nil, time.Now},
		{"missing clock", store, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			// when
			getAccountBalance, err := NewGetAccountBalance(test.store, test.now)

			// then
			if getAccountBalance != nil || err == nil {
				t.Fatalf(
					"NewGetAccountBalance() = (%v, %v)",
					getAccountBalance,
					err,
				)
			}
		})
	}
}

func TestGetAccountBalance_UsesOneUTCBusinessDate(t *testing.T) {
	// given
	store := &fakeAccountStore{balance: domain.AccountBalance{Balance: "-10.00"}}
	clockCalls := 0
	getAccountBalance, err := NewGetAccountBalance(store, func() time.Time {
		clockCalls++
		return time.Date(
			2026,
			time.January,
			8,
			1,
			30,
			0,
			0,
			time.FixedZone("west", -5*60*60),
		)
	})
	if err != nil {
		t.Fatal(err)
	}

	// when
	got, err := getAccountBalance.Execute(t.Context(), "SYN-ACCOUNT-A")

	// then
	if err != nil || got.Balance != "-10.00" {
		t.Fatalf("Execute() = (%+v, %v)", got, err)
	}
	wantDate := time.Date(2026, time.January, 8, 0, 0, 0, 0, time.UTC)
	if store.accountNumber != "SYN-ACCOUNT-A" || !store.businessDate.Equal(wantDate) {
		t.Errorf(
			"store input = (%q, %v), want account and %v",
			store.accountNumber,
			store.businessDate,
			wantDate,
		)
	}
	if clockCalls != 1 {
		t.Errorf("clock calls = %d, want 1", clockCalls)
	}
}

func TestGetAccountBalance_PreservesFailure(t *testing.T) {
	// given
	storeErr := errors.New("storage marker")
	getAccountBalance, err := NewGetAccountBalance(&fakeAccountStore{err: storeErr}, time.Now)
	if err != nil {
		t.Fatal(err)
	}

	// when
	_, err = getAccountBalance.Execute(t.Context(), "missing")

	// then
	if !errors.Is(err, storeErr) {
		t.Fatalf("error = %v, want storage marker", err)
	}
}
