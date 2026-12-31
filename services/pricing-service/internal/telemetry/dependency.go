package telemetry

import (
	"log/slog"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
)

const (
	DependencyPostgreSQL = "postgresql"
	ReadinessGateway     = "gateway"
	OperationGetTariff   = "get_tariff"
)

// dependencySettings declares Pricing's bounded dependency, operation and readiness values.
var dependencySettings = kittelemetry.DependencySettings{
	Prefix: "insurance_hub.pricing",
	Calls: map[string][]string{
		DependencyPostgreSQL: {OperationGetTariff},
	},
	Readiness: []string{ReadinessGateway, DependencyPostgreSQL},
}

// NewDependencyObserver constructs the Pricing dependency signal owner. It records the latest
// readiness result of each required dependency and the bounded outcome of each PostgreSQL call.
func NewDependencyObserver(
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	tracerProvider trace.TracerProvider,
) (*kittelemetry.DependencyObserver, error) {
	return kittelemetry.NewDependencyObserver(
		logger, meterProvider, tracerProvider, dependencySettings,
	)
}
