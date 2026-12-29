// Package domain contains Payment account, bank statement and policy registration values and rules
// independent of storage and transport types.
package domain

import "time"

// Account is the caller-visible identity and timestamp projection of one Payment account.
type Account struct {
	PolicyAccountNumber string
	PolicyNumber        string
	Created             time.Time
	Updated             time.Time
}

// AccountBalance adds the exact balance as of one UTC business date.
type AccountBalance struct {
	Account
	Balance string
}
