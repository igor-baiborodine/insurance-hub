package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestNewBankStatement_KeepsSnapshotAndEqualRows(t *testing.T) {
	// given
	snapshot := StatementSnapshot{
		SourceName: "bankStatements_2018_8_2.csv",
		SHA256:     strings.Repeat("a", 64),
		Content:    []byte("accepted bytes"),
	}
	row := StatementRow{
		EffectiveDate: "2018-08-01",
		AccountNumber: "231232132131",
		Amount:        "10.21",
	}

	// when
	statement, err := NewBankStatement(snapshot, []StatementRow{row, row})
	// then
	if err != nil {
		t.Fatal(err)
	}
	if statement.Snapshot.SourceName != snapshot.SourceName ||
		statement.Snapshot.SHA256 != snapshot.SHA256 ||
		string(statement.Snapshot.Content) != "accepted bytes" {
		t.Fatalf("snapshot changed: %+v", statement.Snapshot)
	}
	if len(statement.Credits) != 2 {
		t.Fatalf("credits = %d, want 2", len(statement.Credits))
	}
	wantDate := time.Date(2018, time.August, 1, 0, 0, 0, 0, time.UTC)
	for index, credit := range statement.Credits {
		if !credit.EffectiveDate.Equal(wantDate) ||
			credit.AccountNumber != "231232132131" || credit.Amount != "10.21" {
			t.Errorf("credit %d = %+v", index, credit)
		}
	}
}

func TestNewBankStatement_RejectsWholeInvalidFileWithoutExposingRows(t *testing.T) {
	// given
	valid := StatementRow{
		EffectiveDate: "2018-08-01",
		AccountNumber: "231232132131",
		Amount:        "10.21",
	}
	tests := []struct {
		name string
		row  StatementRow
	}{
		{"invalid date", StatementRow{"2018-08-32", "DATE-MARKER", "10.21"}},
		{"fraction would round", StatementRow{"2018-08-01", "ROUND-MARKER", "10.211"}},
		{
			"integer exceeds numeric precision",
			StatementRow{"2018-08-01", "LARGE-MARKER", "100000000000000000.00"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// when
			statement, err := NewBankStatement(
				StatementSnapshot{Content: []byte("source bytes")},
				[]StatementRow{valid, test.row},
			)

			// then
			if !errors.Is(err, ErrStatementInvalid) {
				t.Fatalf("error = %v, want invalid statement", err)
			}
			if len(statement.Credits) != 0 || len(statement.Snapshot.Content) != 0 {
				t.Fatalf("partial statement returned: %+v", statement)
			}
			if strings.Contains(err.Error(), "MARKER") ||
				strings.Contains(err.Error(), "10.21") {
				t.Fatalf("error exposes statement data: %q", err)
			}
		})
	}
}

func TestNumeric19Scale2_CanonicalizesOnlyExactValues(t *testing.T) {
	// given
	tests := []struct {
		input string
		want  string
		ok    bool
	}{
		{"10.21", "10.21", true},
		{"00010.2", "10.20", true},
		{"+.5", "0.50", true},
		{"-0", "0.00", true},
		{"99999999999999999.99", "99999999999999999.99", true},
		{"10.211", "", false},
		{"100000000000000000.00", "", false},
		{"1e2", "", false},
	}
	for _, test := range tests {
		t.Run(test.input, func(t *testing.T) {
			// when
			got, ok := numeric19Scale2(test.input)

			// then
			if got != test.want || ok != test.ok {
				t.Errorf("numeric19Scale2(%q) = (%q, %t), want (%q, %t)",
					test.input, got, ok, test.want, test.ok)
			}
		})
	}
}
