package telemetry

import (
	"bytes"
	"context"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/igor-baiborodine/insurance-hub/libs/servicekit/identity"

	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdkmetricdata "go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/config"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/importer"
)

func TestNew_DisabledProviderAndW3CPropagation(t *testing.T) {
	settings := config.Telemetry{
		Identity:        config.DevelopmentIdentity("payment-service").Identity,
		ExporterTimeout: time.Second,
	}
	provider, err := New(context.Background(), "payment-service", settings)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	_, span := provider.TracerProvider().Tracer("test").Start(context.Background(), "disabled")
	if span.IsRecording() {
		t.Error("disabled provider records spans")
	}
	span.End()
	traceID := trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := trace.SpanID{17, 18, 19, 20, 21, 22, 23, 24}
	ctx := trace.ContextWithSpanContext(
		context.Background(),
		trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
		}),
	)
	carrier := propagation.MapCarrier{}
	provider.GRPCPropagator().Inject(ctx, carrier)
	extracted := trace.SpanContextFromContext(
		provider.GRPCPropagator().Extract(context.Background(), carrier),
	)
	if carrier.Get("traceparent") != "00-"+traceID.String()+"-"+spanID.String()+"-01" ||
		extracted.TraceID() != traceID ||
		!extracted.IsRemote() {
		t.Errorf("gRPC trace context was not preserved: %v", carrier)
	}
}

func TestNew_RejectsScaffoldIdentityAndExporterSettings(t *testing.T) {
	// given
	valid := config.Telemetry{
		Enabled:          true,
		Identity:         enabledIdentity(),
		ExporterTimeout:  time.Second,
		ExporterEndpoint: mustURL("http://127.0.0.1:4317"),
	}
	for _, test := range []struct {
		name          string
		mutate        func(*config.Telemetry)
		serviceName   string
		rejectedValue string
	}{
		{"missing service", func(*config.Telemetry) {}, "", ""},
		{"service mismatch", func(*config.Telemetry) {}, "mismatched-service-marker", "mismatched-service-marker"},
		{"foreign service", func(s *config.Telemetry) {
			s.Identity.ServiceName = "foreign-service-marker"
		}, "foreign-service-marker", "foreign-service-marker"},
		{"missing endpoint", func(s *config.Telemetry) { s.ExporterEndpoint = nil }, "payment-service", ""},
		{"development environment", func(s *config.Telemetry) {
			s.Identity.Environment = "development"
		}, "payment-service", "development"},
		{"development version", func(s *config.Telemetry) {
			s.Identity.ServiceVersion = "development"
		}, "payment-service", "development"},
		{"local instance", func(s *config.Telemetry) {
			s.Identity.ServiceInstance = "local-private-marker"
		}, "payment-service", "local-private-marker"},
		{"wrong namespace", func(s *config.Telemetry) {
			s.Identity.ServiceNamespace = "private-namespace-marker"
		}, "payment-service", "private-namespace-marker"},
		{"wrong implementation", func(s *config.Telemetry) {
			s.Identity.Implementation = "private-implementation-marker"
		}, "payment-service", "private-implementation-marker"},
		{"noncanonical version", func(s *config.Telemetry) {
			s.Identity.ServiceVersion = "sha-private-marker"
		}, "payment-service", "sha-private-marker"},
		{"zero version", func(s *config.Telemetry) {
			s.Identity.ServiceVersion = "git-000000000000"
		}, "payment-service", "git-000000000000"},
		{"invalid instance", func(s *config.Telemetry) {
			s.Identity.ServiceInstance = "private-marker\n"
		}, "payment-service", "private-marker"},
		{"zero exporter timeout", func(s *config.Telemetry) { s.ExporterTimeout = 0 }, "payment-service", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			// given
			settings := valid
			test.mutate(&settings)

			// when
			_, err := New(
				context.Background(),
				test.serviceName,
				settings,
			)

			// then
			if err == nil {
				t.Fatal("invalid settings accepted")
			}
			if test.rejectedValue != "" &&
				strings.Contains(err.Error(), test.rejectedValue) {
				t.Fatalf("configuration value disclosed: %v", err)
			}
		})
	}
}

func enabledIdentity() identity.Identity {
	return identity.Identity{
		ServiceNamespace: "insurance-hub",
		ServiceName:      "payment-service",
		ServiceVersion:   "git-000000000001",
		ServiceInstance:  "test-instance",
		Environment:      "test",
		Implementation:   "go",
	}
}

func testTelemetrySettings(timeout time.Duration) config.Telemetry {
	return config.Telemetry{
		Enabled:          true,
		Identity:         enabledIdentity(),
		ExporterEndpoint: mustURL("http://127.0.0.1:4317"),
		ExporterTimeout:  timeout,
	}
}

func mustURL(value string) *url.URL {
	parsed, err := url.Parse(value)
	if err != nil {
		panic(err)
	}
	return parsed
}

func TestMetricViews_RecordEventAndStatementDurationsInSubsecondBuckets(t *testing.T) {
	// given
	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(reader),
		sdkmetric.WithView(metricViews()...),
	)
	t.Cleanup(func() { _ = meterProvider.Shutdown(context.Background()) })
	tracerProvider := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tracerProvider.Shutdown(context.Background()) })
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	thirtyMilliseconds := func() func() time.Time {
		started := time.Now()
		calls := 0
		return func() time.Time {
			calls++
			if calls == 1 {
				return started
			}
			return started.Add(30 * time.Millisecond)
		}
	}
	events, err := newEventObserver(
		logger,
		meterProvider,
		tracerProvider,
		false,
		thirtyMilliseconds(),
	)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := newStatementObserver(
		logger,
		meterProvider,
		tracerProvider,
		false,
		thirtyMilliseconds(),
	)
	if err != nil {
		t.Fatal(err)
	}

	// when
	ctx, finishEvent := events.Start(t.Context())
	finishEvent(ctx, "processed", nil)
	ctx, finishImport := statements.Start(t.Context())
	finishImport(ctx, importer.OutcomeArchived, nil)

	// then
	var metrics sdkmetricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &metrics); err != nil {
		t.Fatal(err)
	}
	bounds := map[string]float64{}
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			histogram, ok := recorded.Data.(sdkmetricdata.Histogram[float64])
			if !ok {
				continue
			}
			point := histogram.DataPoints[0]
			for i, count := range point.BucketCounts {
				if count > 0 && i < len(point.Bounds) {
					bounds[recorded.Name] = point.Bounds[i]
				}
			}
		}
	}
	for _, name := range []string{
		"insurance_hub.payment.event.duration",
		"insurance_hub.payment.statement.import.duration",
	} {
		if bound, ok := bounds[name]; !ok || bound <= 0 || bound >= 1 {
			t.Errorf(
				"30ms %s bucket bound = %v, want explicit subsecond bound",
				name,
				bound,
			)
		}
	}
}
