package domain

import (
	"errors"
	"testing"
	"time"
)

func TestParsePremium_KeepsWholeCentText(t *testing.T) {
	for _, text := range []string{"120.00", "1250.50", "0", "99999999999999999.99"} {
		t.Run(text, func(t *testing.T) {
			// when
			premium, err := ParsePremium(text)

			// then
			if err != nil || premium != text {
				t.Fatalf(
					"ParsePremium(%q) = (%q, %v), want the same text",
					text,
					premium,
					err,
				)
			}
		})
	}
}

func TestParsePremium_RejectsFractionalCentsAndOverflow(t *testing.T) {
	for _, text := range []string{"120.001", "100000000000000000.00", "abc"} {
		t.Run(text, func(t *testing.T) {
			// when
			_, err := ParsePremium(text)

			// then
			if !errors.Is(err, ErrInvalidPremium) {
				t.Fatalf(
					"ParsePremium(%q) error = %v, want invalid premium",
					text,
					err,
				)
			}
		})
	}
}

func TestParseCoverageStart_ReturnsUTCDate(t *testing.T) {
	// when
	date, err := ParseCoverageStart([]int{2026, 1, 1})

	// then
	if err != nil || !date.Equal(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("ParseCoverageStart() = (%v, %v)", date, err)
	}
}

func TestParseCoverageStart_RejectsInvalidCalendarDate(t *testing.T) {
	tests := []struct {
		name  string
		parts []int
	}{
		{"impossible day", []int{2024, 2, 30}},
		{"year zero", []int{0, 1, 1}},
		{"missing day", []int{2026, 1}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// when
			_, err := ParseCoverageStart(test.parts)

			// then
			if !errors.Is(err, ErrInvalidCoverageStart) {
				t.Fatalf("ParseCoverageStart(%v) error = %v", test.parts, err)
			}
		})
	}
}
