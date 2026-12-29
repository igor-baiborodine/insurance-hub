package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var statementSourceName = regexp.MustCompile(
	`\AbankStatements_[1-9][0-9]{3}_(?:[1-9]|1[0-2])_(?:[1-9]|[12][0-9]|3[01])\.csv\z`,
)

// ErrStatementInvalid reports a statement that cannot be accepted as a complete file.
var ErrStatementInvalid = errors.New("bank statement is invalid")

// StatementSnapshot contains the exact source bytes and their digest from one bounded read.
type StatementSnapshot struct {
	SourceName string
	SHA256     string
	Content    []byte
}

// StatementCredit is one validated incoming payment from a statement row.
type StatementCredit struct {
	EffectiveDate time.Time
	AccountNumber string
	Amount        string
}

// BankStatement retains the accepted source snapshot and every validated credit in file order.
type BankStatement struct {
	Snapshot StatementSnapshot
	Credits  []StatementCredit
}

// StatementRow is one statement line's effective date, account number and amount as written.
type StatementRow struct {
	EffectiveDate string
	AccountNumber string
	Amount        string
}

// NewBankStatement accepts every row in file order or rejects the whole statement. A row needs an
// ISO effective date and an amount that fits numeric(19,2) without rounding.
func NewBankStatement(snapshot StatementSnapshot, rows []StatementRow) (BankStatement, error) {
	credits := make([]StatementCredit, 0, len(rows))
	for _, row := range rows {
		effectiveDate, err := time.Parse(time.DateOnly, row.EffectiveDate)
		if err != nil {
			return BankStatement{}, ErrStatementInvalid
		}
		amount, ok := numeric19Scale2(row.Amount)
		if !ok {
			return BankStatement{}, ErrStatementInvalid
		}
		credits = append(credits, StatementCredit{
			EffectiveDate: effectiveDate,
			AccountNumber: row.AccountNumber,
			Amount:        amount,
		})
	}
	return BankStatement{Snapshot: snapshot, Credits: credits}, nil
}

// ValidStatementSourceName reports the accepted unpadded UTC daily object-key shape.
func ValidStatementSourceName(sourceName string) bool {
	_, valid := StatementSourceDate(sourceName)
	return valid
}

// StatementSourceName returns the unpadded UTC daily key for a business date.
func StatementSourceName(businessDate time.Time) string {
	date := businessDate.UTC()
	return fmt.Sprintf(
		"bankStatements_%d_%d_%d.csv",
		date.Year(),
		date.Month(),
		date.Day(),
	)
}

// StatementSourceDate parses and validates an unpadded daily statement key.
func StatementSourceDate(sourceName string) (time.Time, bool) {
	if len(sourceName) > 255 || !statementSourceName.MatchString(sourceName) {
		return time.Time{}, false
	}
	parts := strings.Split(strings.TrimSuffix(
		strings.TrimPrefix(sourceName, "bankStatements_"),
		".csv",
	), "_")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	year, yearErr := strconv.Atoi(parts[0])
	month, monthErr := strconv.Atoi(parts[1])
	day, dayErr := strconv.Atoi(parts[2])
	if yearErr != nil || monthErr != nil || dayErr != nil {
		return time.Time{}, false
	}
	date := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if date.Year() != year || date.Month() != time.Month(month) || date.Day() != day {
		return time.Time{}, false
	}
	return date, true
}

func numeric19Scale2(value string) (string, bool) {
	if value == "" {
		return "", false
	}
	negative := false
	switch value[0] {
	case '-':
		negative = true
		value = value[1:]
	case '+':
		value = value[1:]
	}
	if value == "" || strings.Count(value, ".") > 1 {
		return "", false
	}
	integer, fraction, hasPoint := strings.Cut(value, ".")
	if !hasPoint {
		fraction = ""
	}
	if integer == "" && fraction == "" {
		return "", false
	}
	if integer == "" {
		integer = "0"
	}
	if len(fraction) > 2 || !decimalDigits(integer) || !decimalDigitsOrEmpty(fraction) {
		return "", false
	}
	integer = strings.TrimLeft(integer, "0")
	if integer == "" {
		integer = "0"
	}
	if len(integer) > 17 {
		return "", false
	}
	fraction += strings.Repeat("0", 2-len(fraction))
	if negative && (integer != "0" || fraction != "00") {
		integer = "-" + integer
	}
	return integer + "." + fraction, true
}

func decimalDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

func decimalDigitsOrEmpty(value string) bool {
	return value == "" || decimalDigits(value)
}
