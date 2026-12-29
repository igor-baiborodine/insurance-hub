package domain

import (
	"errors"
	"math/big"
	"time"
)

var (
	// ErrInvalidPremium reports a registration premium that is not whole cents below 10^19 cents.
	ErrInvalidPremium = errors.New("invalid policy registration premium")
	// ErrInvalidCoverageStart reports a registration coverage start that is not a calendar date.
	ErrInvalidCoverageStart = errors.New("invalid policy registration coverage start")
)

var premiumCentsLimit = new(big.Int).Exp(big.NewInt(10), big.NewInt(19), nil)

// ParsePremium accepts a decimal premium in whole cents below 10^19 cents and keeps its text.
func ParsePremium(text string) (string, error) {
	value, ok := new(big.Rat).SetString(text)
	if !ok {
		return "", ErrInvalidPremium
	}
	cents := new(big.Rat).Mul(value, big.NewRat(100, 1))
	if cents.Denom().Cmp(big.NewInt(1)) != 0 {
		return "", ErrInvalidPremium
	}
	if new(big.Int).Abs(cents.Num()).Cmp(premiumCentsLimit) >= 0 {
		return "", ErrInvalidPremium
	}
	return text, nil
}

// ParseCoverageStart accepts a [year, month, day] calendar date and returns it as UTC midnight.
func ParseCoverageStart(parts []int) (time.Time, error) {
	if len(parts) != 3 || parts[0] < 1 {
		return time.Time{}, ErrInvalidCoverageStart
	}
	year, month, day := parts[0], time.Month(parts[1]), parts[2]
	date := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	if date.Year() != year || date.Month() != month || date.Day() != day {
		return time.Time{}, ErrInvalidCoverageStart
	}
	return date, nil
}
