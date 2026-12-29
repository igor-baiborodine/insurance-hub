package domain

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestAggregationUnit_AcceptsOnlyExactCalendarUnits(t *testing.T) {
	// given
	accepted := []string{"DAY", "WEEK", "MONTH", "YEAR"}
	rejected := []string{"", "day", "WEEKS", " MONTH"}

	for _, value := range accepted {
		// when
		unit, err := ParseAggregationUnit(value)

		// then
		if err != nil || unit.CalendarInterval() != strings.ToLower(value) {
			t.Fatalf("ParseAggregationUnit(%q) = (%q, %v)", value, unit, err)
		}
	}
	for _, value := range rejected {
		// when
		_, err := ParseAggregationUnit(value)

		// then
		if !errors.Is(
			err,
			ErrInvalidAggregationUnit,
		) {
			t.Fatalf("ParseAggregationUnit(%q) = %v", value, err)
		}
	}
}

func TestDateFromEpochMillis_UsesConfiguredZoneIndependentlyFromLabel(t *testing.T) {
	// given
	toronto, err := time.LoadLocation("America/Toronto")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		epoch int64
		want  string
	}{
		{1710028800000, "2024-03-09"},
		{1730592000000, "2024-11-02"},
	} {
		// when
		date, err := DateFromEpochMillis(test.epoch, toronto)

		// then
		if err != nil || date.String() != test.want {
			t.Fatalf(
				"DateFromEpochMillis(%d) = (%q, %v)",
				test.epoch,
				date.String(),
				err,
			)
		}
	}

	// when
	_, err = DateFromEpochMillis(0, nil)

	// then
	if !errors.Is(err, ErrInvalidDate) {
		t.Fatalf("nil location = %v", err)
	}
}

func TestTrendSalesValue_RejectsNegativeCounts(t *testing.T) {
	// given
	amount, err := RoundPremiumAmount(0)
	if err != nil {
		t.Fatal(err)
	}

	// when
	_, err = NewTrendSalesValue(-1, amount)

	// then
	if !errors.Is(err, ErrNegativePolicyCount) {
		t.Fatalf("negative count = %v", err)
	}

	// when
	value, err := NewTrendSalesValue(math.MaxInt64, amount)

	// then
	if err != nil || value.PoliciesCount() != math.MaxInt64 {
		t.Fatalf("maximum count = (%d, %v)", value.PoliciesCount(), err)
	}
}
