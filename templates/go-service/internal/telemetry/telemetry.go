// Package telemetry owns scaffold request signals and composes shared provider mechanics.
package telemetry

import (
	"context"
	"errors"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/igor-baiborodine/insurance-hub/templates/go-service/internal/config"
)

// Provider retains the scaffold's gRPC-facing interface while the library owns SDK resources.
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

// metricViews gives seconds-scale buckets to the scaffold's request histogram; the SDK default
// boundaries start at 5 and cannot resolve subsecond requests.
func metricViews() []sdkmetric.View {
	return []sdkmetric.View{
		kittelemetry.LatencyView("insurance_hub.scaffold.request.duration"),
	}
}
