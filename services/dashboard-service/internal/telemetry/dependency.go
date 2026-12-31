package telemetry

import (
	"log/slog"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
)

const (
	DependencyElasticsearch = "elasticsearch"
	ReadinessGateway        = "gateway"
	ReadinessRegistration   = "registration"
)

// dependencySettings declares Dashboard's bounded dependency, operation and readiness values.
// Each business operation issues exactly one distinct Elasticsearch query, so the operation
// value still names the call.
var dependencySettings = kittelemetry.DependencySettings{
	Prefix: "insurance_hub.dashboard",
	Calls: map[string][]string{
		DependencyElasticsearch: {
			OperationTotalSales,
			OperationAgentSales,
			OperationSalesTrends,
			OperationReplace,
		},
	},
	Readiness: []string{ReadinessGateway, DependencyElasticsearch, ReadinessRegistration},
}

// NewDependencyObserver constructs the Dashboard dependency signal owner. It records each
// Elasticsearch call's outcome and duration without query or policy attributes, and the latest
// readiness result of each required dependency so an operator can tell which boundary withdrew
// readiness.
func NewDependencyObserver(
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	tracerProvider trace.TracerProvider,
) (*kittelemetry.DependencyObserver, error) {
	return kittelemetry.NewDependencyObserver(
		logger, meterProvider, tracerProvider, dependencySettings,
	)
}
