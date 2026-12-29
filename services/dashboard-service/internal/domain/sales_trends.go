package domain

import (
	"errors"
	"strings"
	"time"
)

var ErrInvalidAggregationUnit = errors.New("invalid sales-trend aggregation unit")

// AggregationUnit identifies one Elasticsearch calendar histogram interval.
type AggregationUnit string

const (
	AggregationUnitDay   AggregationUnit = "DAY"
	AggregationUnitWeek  AggregationUnit = "WEEK"
	AggregationUnitMonth AggregationUnit = "MONTH"
	AggregationUnitYear  AggregationUnit = "YEAR"
)

func ParseAggregationUnit(value string) (AggregationUnit, error) {
	unit := AggregationUnit(value)
	switch unit {
	case AggregationUnitDay, AggregationUnitWeek, AggregationUnitMonth, AggregationUnitYear:
		return unit, nil
	default:
		return "", ErrInvalidAggregationUnit
	}
}

func (unit AggregationUnit) CalendarInterval() string {
	return strings.ToLower(string(unit))
}

// DateFromEpochMillis converts a histogram key to its calendar date in the configured zone.
func DateFromEpochMillis(epochMillis int64, location *time.Location) (Date, error) {
	if location == nil {
		return Date{}, ErrInvalidDate
	}
	return ParseDate(time.UnixMilli(epochMillis).In(location).Format(time.DateOnly))
}

// TrendSalesValue contains one bucket's exact count and rounded premium amount.
type TrendSalesValue struct {
	policiesCount int64
	premiumAmount RoundedPremiumAmount
}

func NewTrendSalesValue(
	policiesCount int64,
	premiumAmount RoundedPremiumAmount,
) (TrendSalesValue, error) {
	if policiesCount < 0 {
		return TrendSalesValue{}, ErrNegativePolicyCount
	}
	return TrendSalesValue{policiesCount: policiesCount, premiumAmount: premiumAmount}, nil
}

func (value TrendSalesValue) PoliciesCount() int64 { return value.policiesCount }

func (value TrendSalesValue) PremiumAmount() RoundedPremiumAmount { return value.premiumAmount }

// PeriodSales preserves the backend label independently from the zone-derived calendar date.
type PeriodSales struct {
	PeriodDate Date
	Period     string
	Value      TrendSalesValue
}
