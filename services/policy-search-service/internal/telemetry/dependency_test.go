package telemetry

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestDependencyObserver_RecordsBoundedSignalsWithoutQueryOrError(t *testing.T) {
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
	ctx, request := observer.StartElasticsearch(context.Background(), ElasticsearchSearch)
	request.Finish(ctx, errors.New(privateMarker))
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
	for _, expected := range []string{"elasticsearch", "search", "error"} {
		if !strings.Contains(combined, expected) {
			t.Errorf("missing bounded signal %q: %s", expected, combined)
		}
	}
}

func TestDependencyObserver_RecordsDurationInSubsecondBucket(t *testing.T) {
	// given
	reader := sdkmetric.NewManualReader()
	observer, err := NewDependencyObserver(
		slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)),
		sdkmetric.NewMeterProvider(
			sdkmetric.WithReader(reader),
			sdkmetric.WithView(metricViews()...),
		),
		sdktrace.NewTracerProvider(),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, request := observer.StartElasticsearch(context.Background(), ElasticsearchSearch)
	request.started = time.Now().Add(-30 * time.Millisecond)

	// when
	request.Finish(ctx, nil)

	// then
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &metrics); err != nil {
		t.Fatal(err)
	}
	bound := -1.0
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			if recorded.Name != "insurance_hub.policy_search.dependency.duration" {
				continue
			}
			point := recorded.Data.(metricdata.Histogram[float64]).DataPoints[0]
			for i, count := range point.BucketCounts {
				if count > 0 && i < len(point.Bounds) {
					bound = point.Bounds[i]
				}
			}
		}
	}
	if bound <= 0 || bound >= 1 {
		t.Errorf(
			"30ms dependency call bucket bound = %v, want explicit subsecond bound",
			bound,
		)
	}
}

func TestNewDependencyObserver_RequiresDependencies(t *testing.T) {
	if _, err := NewDependencyObserver(
		nil,
		metricnoop.NewMeterProvider(),
		sdktrace.NewTracerProvider(),
	); err == nil {
		t.Fatal("missing logger accepted")
	}
}
