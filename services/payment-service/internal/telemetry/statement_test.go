package telemetry

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdkmetricdata "go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/importer"
)

func TestStatementObserver_RecordsOnlyBoundedOutcomes(t *testing.T) {
	// given
	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = meterProvider.Shutdown(context.Background()) })
	spans := tracetest.NewSpanRecorder()
	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() { _ = tracerProvider.Shutdown(context.Background()) })
	var logs bytes.Buffer
	observer, err := NewStatementObserver(
		slog.New(slog.NewTextHandler(&logs, nil)),
		meterProvider,
		tracerProvider,
		true,
	)
	if err != nil {
		t.Fatal(err)
	}

	// when
	ctx, finish := observer.Start(t.Context())
	finish(ctx, importer.Outcome("private-account-marker"), errors.New("private-row-marker"))
	var metrics sdkmetricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &metrics); err != nil {
		t.Fatal(err)
	}

	// then
	output := logs.String()
	if !strings.Contains(output, "outcome=dependency_failure") ||
		strings.Contains(output, "private-account-marker") ||
		strings.Contains(output, "private-row-marker") {
		t.Fatalf("unsafe or unbounded statement diagnostics: %q", output)
	}
	if len(spans.Ended()) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans.Ended()))
	}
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
