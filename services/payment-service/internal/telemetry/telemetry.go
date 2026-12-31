// Package telemetry owns Payment request signals and composes shared provider mechanics.
package telemetry

import (
	"context"
	"errors"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/config"
)

// Provider exposes Payment's gRPC-facing interface while the library owns SDK resources.
type Provider struct{ *kittelemetry.Provider }

func New(ctx context.Context, serviceName string, settings config.Telemetry) (*Provider, error) {
	if settings.Enabled {
		if serviceName == "" {
			return nil, errors.New(
				"initialize telemetry: service name must not be empty",
			)
		}
		if settings.Identity.ServiceName != serviceName {
			return nil, errors.New("initialize telemetry: service identity mismatch")
		}
		serviceIdentity := config.Identity{Identity: settings.Identity}
		if err := serviceIdentity.Validate(true); err != nil {
			return nil, errors.New("initialize telemetry: invalid resource identity")
		}
	}
	provider, err := kittelemetry.New(ctx, settings, kittelemetry.Options{
		RuntimeScope: kittelemetry.RuntimeScope,
		MetricViews:  metricViews(),
	})
	if err != nil {
		return nil, err
	}
	return &Provider{Provider: provider}, nil
}

// metricViews gives seconds-scale buckets to Payment's duration histograms; the SDK default
// boundaries start at 5 and cannot resolve subsecond requests, dependency calls, event handling,
// statement imports or pool waits.
func metricViews() []sdkmetric.View {
	return []sdkmetric.View{
		kittelemetry.LatencyView("insurance_hub.payment.request.duration"),
		kittelemetry.LatencyView("insurance_hub.payment.dependency.duration"),
		kittelemetry.LatencyView("insurance_hub.payment.event.duration"),
		kittelemetry.LatencyView("insurance_hub.payment.statement.import.duration"),
		kittelemetry.PoolWaitTimeView(),
	}
}
