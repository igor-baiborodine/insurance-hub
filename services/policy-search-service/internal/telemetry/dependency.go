package telemetry

import (
	"log/slog"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
)

const (
	DependencyElasticsearch = "elasticsearch"
	OperationSearch         = "search"
	OperationReplace        = "replace"
	ReadinessGateway        = "gateway"
	ReadinessRegistration   = "registration"
	ReadinessTermination    = "termination"
)

// dependencySettings declares Policy Search's bounded dependency, operation and readiness values.
var dependencySettings = kittelemetry.DependencySettings{
	Prefix: "insurance_hub.policy_search",
	Calls: map[string][]string{
		DependencyElasticsearch: {OperationSearch, OperationReplace},
	},
	Readiness: []string{
		ReadinessGateway,
		DependencyElasticsearch,
		ReadinessRegistration,
		ReadinessTermination,
	},
}

// NewDependencyObserver constructs the Policy Search dependency signal owner. It records each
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
