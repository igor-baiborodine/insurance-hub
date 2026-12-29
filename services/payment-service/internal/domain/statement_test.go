package domain

import (
	"slices"
	"testing"
	"time"
)

func TestStatementSourceName_RoundTripsValidUTCDate(t *testing.T) {
	// given
	businessDate := time.Date(
		2018,
		time.August,
		2,
		23,
		30,
		0,
		0,
		time.FixedZone("west", -4*60*60),
	)

	// when
	name := StatementSourceName(businessDate)
	parsed, valid := StatementSourceDate(name)

	// then
	if name != "bankStatements_2018_8_3.csv" || !valid ||
		!parsed.Equal(time.Date(2018, time.August, 3, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("statement source = (%q, %v, %t)", name, parsed, valid)
	}
}

func TestStatementSourceDate_RejectsInvalidCalendarDate(t *testing.T) {
	if _, valid := StatementSourceDate("bankStatements_2026_2_29.csv"); valid {
		t.Fatal("invalid calendar date accepted")
	}
}

func TestEligibleStatementSources(t *testing.T) {
	// given
	businessDate := time.Date(
		2018,
		time.August,
		3,
		23,
		59,
		0,
		0,
		time.FixedZone("west", -4*60*60),
	)
	tests := []struct {
		name        string
		sourceNames []string
		want        []string
	}{
		{
			name: "dated through the UTC business day, oldest first",
			sourceNames: []string{
				"bankStatements_2018_8_4.csv",
				"bankStatements_2018_8_2.csv",
				"bankStatements_2018_8_3.csv",
			},
			want: []string{
				"bankStatements_2018_8_2.csv",
				"bankStatements_2018_8_3.csv",
				"bankStatements_2018_8_4.csv",
			},
		},
		{
			name: "later statement waits",
			sourceNames: []string{
				"bankStatements_2018_8_5.csv",
				"bankStatements_2018_8_4.csv",
			},
			want: []string{"bankStatements_2018_8_4.csv"},
		},
		{
			name: "invalid names skipped",
			sourceNames: []string{
				"unrelated.csv",
				"bankStatements_2018_08_02.csv",
				"bankStatements_2018_2_30.csv",
				"bankStatements_2018_8_2.csv",
			},
			want: []string{"bankStatements_2018_8_2.csv"},
		},
		{
			name: "duplicate name once",
			sourceNames: []string{
				"bankStatements_2018_8_2.csv",
				"bankStatements_2018_8_2.csv",
			},
			want: []string{"bankStatements_2018_8_2.csv"},
		},
		{
			name: "no listed statement",
			want: []string{},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// when
			got := EligibleStatementSources(test.sourceNames, businessDate)

			// then
			if !slices.Equal(got, test.want) {
				t.Fatalf(
					"EligibleStatementSources(%v) = %v, want %v",
					test.sourceNames,
					got,
					test.want,
				)
			}
		})
	}
}
