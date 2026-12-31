// Package telemetry owns Product request signals and composes shared provider mechanics.
package telemetry

import (
	"context"
	"errors"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"

	"github.com/igor-baiborodine/insurance-hub/services/product-service/internal/config"
)

// Provider retains Product's transport-facing interface while servicekit owns SDK resources.
type Provider struct{ *kittelemetry.Provider }

func New(ctx context.Context, serviceName string, settings config.Telemetry) (*Provider, error) {
	// Disabled callers historically needed no exporter timeout. The startup loader still supplies 2s.
	if !settings.Enabled && settings.ExporterTimeout <= 0 {
		settings.ExporterTimeout = 2 * time.Second
	}
	if settings.Enabled {
		if serviceName == "" {
			return nil, errors.New(
				"initialize telemetry: service name must not be empty",
			)
		}
		if settings.ExporterEndpoint == nil {
			return nil, errors.New(
				"initialize telemetry: exporter endpoint is required",
			)
		}
		if settings.ExporterTimeout <= 0 {
			return nil, errors.New(
				"initialize telemetry: exporter timeout must be positive",
			)
		}
		if settings.Identity.ServiceName != serviceName {
			return nil, errors.New("initialize telemetry: service identity mismatch")
		}
		if err := (config.Identity{Identity: settings.Identity}).Validate(
			true,
		); err != nil {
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

// metricViews gives seconds-scale buckets to Product's duration histograms; the SDK default
// boundaries start at 5 and cannot resolve subsecond requests, dependency calls or pool waits.
func metricViews() []sdkmetric.View {
	return []sdkmetric.View{
		kittelemetry.LatencyView("insurance_hub.product.request.duration"),
		kittelemetry.LatencyView("insurance_hub.product.dependency.duration"),
		kittelemetry.PoolWaitTimeView(),
	}
}
