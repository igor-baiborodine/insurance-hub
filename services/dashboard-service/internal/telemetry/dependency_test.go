package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

func TestDependencyObserver_RecordsBoundedSignalsWithoutQueryOrError(t *testing.T) {
	// given
	const privateMarker = "private-query-credential"
	var logs bytes.Buffer
	recorder := tracetest.NewSpanRecorder()
	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tracerProvider.Shutdown(context.Background()) })
	observer, err := NewDependencyObserver(
		slog.New(slog.NewJSONHandler(&logs, nil)),
		metricnoop.NewMeterProvider(),
		tracerProvider,
	)
	if err != nil {
		t.Fatal(err)
	}

	// when
	ctx, request := observer.StartElasticsearch(context.Background(), OperationAgentSales)
	request.Finish(ctx, errors.New(privateMarker))

	// then
	combined := logs.String()
	for _, span := range recorder.Ended() {
		combined += span.Name()
		for _, attribute := range span.Attributes() {
			combined += string(attribute.Key) + attribute.Value.AsString()
		}
	}
	if strings.Contains(combined, privateMarker) {
		t.Fatalf("private marker escaped: %s", combined)
	}
	for _, expected := range []string{"elasticsearch", "agent_sales", "error"} {
		if !strings.Contains(combined, expected) {
			t.Errorf("missing bounded signal %q: %s", expected, combined)
		}
	}
}

func TestNewDependencyObserver_RequiresDependencies(t *testing.T) {
	// when
	_, err := NewDependencyObserver(
		nil,
		metricnoop.NewMeterProvider(),
		sdktrace.NewTracerProvider(),
	)

	// then
	if err == nil {
		t.Fatal("missing logger accepted")
	}
}

func TestDependencyObserver_BoundsUnknownOperation(t *testing.T) {
	// given
	const privateMarker = "private-product-code"
	var logs bytes.Buffer
	recorder := tracetest.NewSpanRecorder()
	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { _ = tracerProvider.Shutdown(context.Background()) })
	observer, err := NewDependencyObserver(
		slog.New(slog.NewJSONHandler(&logs, nil)),
		metricnoop.NewMeterProvider(),
		tracerProvider,
	)
	if err != nil {
		t.Fatal(err)
	}

	// when
	ctx, request := observer.StartElasticsearch(context.Background(), privateMarker)
	request.Finish(ctx, nil)

	// then
	combined := logs.String()
	for _, span := range recorder.Ended() {
		combined += span.Name()
	}
	if strings.Contains(combined, privateMarker) || !strings.Contains(combined, "unknown") {
		t.Fatalf("unbounded dependency operation escaped: %s", combined)
	}
}

func TestDependencyObserver_RecordsLatestBoundedReadiness(t *testing.T) {
	// given
	const marker = "private-dependency-marker"
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	observer, err := NewDependencyObserver(
		slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		provider,
		tracenoop.NewTracerProvider(),
	)
	if err != nil {
		t.Fatal(err)
	}

	// when
	observer.Record(t.Context(), ReadinessGateway, nil)
	observer.Record(t.Context(), DependencyElasticsearch, nil)
	observer.Record(t.Context(), ReadinessRegistration, errors.New(marker))
	observer.Record(t.Context(), DependencyElasticsearch, errors.New(marker))
	observer.Record(t.Context(), marker, nil)

	// then the latest result per bounded name is kept, without error details
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &metrics); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			gauge, ok := recorded.Data.(metricdata.Gauge[int64])
			if recorded.Name != "insurance_hub.dashboard.dependency.ready" || !ok {
				continue
			}
			for _, point := range gauge.DataPoints {
				name, _ := point.Attributes.Value(
					"insurance_hub.dashboard.dependency",
				)
				got[name.AsString()] = point.Value
			}
		}
	}
	want := map[string]int64{"gateway": 1, "elasticsearch": 0, "registration": 0, "unknown": 1}
	if len(got) != len(want) {
		t.Fatalf("dependency readiness = %v, want %v", got, want)
	}
	for name, value := range want {
		if got[name] != value {
			t.Errorf("dependency readiness = %v, want %v", got, want)
		}
	}
	if strings.Contains(fmt.Sprint(metrics), marker) {
		t.Errorf("private marker escaped into metrics: %v", metrics)
	}
}
