package telemetry

import (
	"log/slog"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
)

const (
	DependencyPostgreSQL    = "postgresql"
	DependencyProduct       = "product"
	DependencyPricing       = "pricing"
	ReadinessGateway        = "gateway"
	ReadinessKafka          = "kafka"
	OperationReadOffer      = "read_offer"
	OperationReadPolicy     = "read_policy"
	OperationCreateOffer    = "create_offer"
	OperationIssuePolicy    = "issue_policy"
	OperationWritePolicy    = "write_policy"
	OperationPublishEvent   = "publish_event"
	OperationGetProduct     = "get_product"
	OperationCalculatePrice = "calculate_price"
)

// dependencySettings declares Policy's bounded dependency, operation and readiness values.
var dependencySettings = kittelemetry.DependencySettings{
	Prefix: "insurance_hub.policy",
	Calls: map[string][]string{
		DependencyPostgreSQL: {
			OperationReadOffer, OperationReadPolicy, OperationCreateOffer,
			OperationIssuePolicy, OperationWritePolicy, OperationPublishEvent,
		},
		DependencyProduct: {OperationGetProduct},
		DependencyPricing: {OperationCalculatePrice},
	},
	Readiness: []string{ReadinessGateway, DependencyPostgreSQL, ReadinessKafka},
}

// NewDependencyObserver constructs the Policy dependency signal owner. It records the latest
// readiness result of each required dependency and the bounded outcome of each PostgreSQL and
// provider call.
func NewDependencyObserver(
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	tracerProvider trace.TracerProvider,
) (*kittelemetry.DependencyObserver, error) {
	return kittelemetry.NewDependencyObserver(
		logger, meterProvider, tracerProvider, dependencySettings,
	)
}
