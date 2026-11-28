package telemetry

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// DependencyObserver records the latest bounded readiness result for each required dependency.
type DependencyObserver struct {
	ready metric.Int64Gauge
}

// NewDependencyObserver constructs the Payment dependency readiness signal owner.
func NewDependencyObserver(provider metric.MeterProvider) (*DependencyObserver, error) {
	if provider == nil {
		return nil, errors.New(
			"create Payment dependency observer: meter provider is required",
		)
	}
	meter := provider.Meter("insurance-hub/service")
	ready, err := meter.Int64Gauge(
		"insurance_hub.payment.dependency.ready",
		metric.WithUnit("{dependency}"),
	)
	if err != nil {
		return nil, errors.New("create Payment dependency readiness gauge")
	}
	return &DependencyObserver{ready: ready}, nil
}

// Record stores 1 when the dependency check passed and 0 otherwise, without error details.
func (observer *DependencyObserver) Record(
	ctx context.Context,
	dependency string,
	err error,
) {
	value := int64(1)
	if err != nil {
		value = 0
	}
	observer.ready.Record(ctx, value, metric.WithAttributes(
		attribute.String(
			"insurance_hub.payment.dependency",
			boundedPaymentDependency(dependency),
		),
	))
}

func boundedPaymentDependency(dependency string) string {
	switch dependency {
	case "gateway", "database", "object_store", "registration", "statement":
		return dependency
	default:
		return "unknown"
	}
}
