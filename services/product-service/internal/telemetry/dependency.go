package telemetry

import (
	"log/slog"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
)

const (
	DependencyPostgreSQL  = "postgresql"
	ReadinessGateway      = "gateway"
	OperationListProducts = "list_products"
	OperationGetProduct   = "get_product"
)

// dependencySettings declares Product's bounded dependency, operation and readiness values.
var dependencySettings = kittelemetry.DependencySettings{
	Prefix: "insurance_hub.product",
	Calls: map[string][]string{
		DependencyPostgreSQL: {OperationListProducts, OperationGetProduct},
	},
	Readiness: []string{ReadinessGateway, DependencyPostgreSQL},
}

// NewDependencyObserver constructs the Product dependency signal owner. It records the latest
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
