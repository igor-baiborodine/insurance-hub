package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

func TestDependencyObserver_RecordsLatestBoundedReadiness(t *testing.T) {
	// given
	const marker = "private-dependency-marker"
	reader := sdkmetric.NewManualReader()
	observer, err := NewDependencyObserver(
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		tracenoop.NewTracerProvider(),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// when
	observer.Record(ctx, "postgresql", nil)
	observer.Record(ctx, "kafka", nil)
	observer.Record(ctx, "postgresql", errors.New(marker))
	observer.Record(ctx, "database", nil)
	observer.Record(ctx, marker, nil)

	// then
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &metrics); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			if recorded.Name != "insurance_hub.policy.dependency.ready" {
				continue
			}
			for _, point := range recorded.Data.(metricdata.Gauge[int64]).DataPoints {
				dependency, _ := point.Attributes.Value(
					"insurance_hub.policy.dependency",
				)
				got[dependency.AsString()] = point.Value
			}
		}
	}
	want := map[string]int64{"kafka": 1, "postgresql": 0, "unknown": 1}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("dependency readiness = %v, want %v", got, want)
	}
	if strings.Contains(fmt.Sprint(metrics), marker) {
		t.Errorf("private marker escaped into metrics: %v", metrics)
	}
}

func TestDependencyObserver_Start_RecordsBoundedCallSignals(t *testing.T) {
	// given
	const marker = "private-call-marker"
	reader := sdkmetric.NewManualReader()
	spans := tracetest.NewSpanRecorder()
	var logs bytes.Buffer
	clock := time.Unix(0, 0)
	observer, err := newDependencyObserver(
		slog.New(slog.NewTextHandler(&logs, nil)),
		sdkmetric.NewMeterProvider(
			sdkmetric.WithReader(reader),
			sdkmetric.WithView(metricViews()...),
		),
		sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)),
		func() time.Time {
			clock = clock.Add(20 * time.Millisecond)
			return clock
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// when
	for _, call := range []struct{ dependency, operation, outcome string }{
		{DependencyPostgreSQL, "read_offer", DependencyOutcome(nil)},
		{DependencyPostgreSQL, "publish_event", DependencyOutcome(context.DeadlineExceeded)},
		{DependencyPostgreSQL, "issue_policy", DependencyOutcome(errors.New(marker))},
		{DependencyProduct, "get_product", "invalid_request"},
		{DependencyPricing, "calculate_price", DependencyOutcome(context.Canceled)},
		{marker, marker, marker},
	} {
		callCtx, finish := observer.Start(ctx, call.dependency, call.operation)
		if !trace.SpanContextFromContext(callCtx).IsValid() {
			t.Fatalf(
				"%s %s: call context carries no span",
				call.dependency,
				call.operation,
			)
		}
		finish(callCtx, call.outcome)
	}

	// then
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &metrics); err != nil {
		t.Fatal(err)
	}
	var calls []string
	var bound float64
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			switch recorded.Name {
			case "insurance_hub.policy.dependencies":
				for _, point := range recorded.Data.(metricdata.Sum[int64]).DataPoints {
					var labels []string
					for _, attr := range point.Attributes.ToSlice() {
						labels = append(labels, attr.Value.AsString())
					}
					calls = append(calls, strings.Join(labels, " "))
				}
			case "insurance_hub.policy.dependency.duration":
				point := recorded.Data.(metricdata.Histogram[float64]).DataPoints[0]
				for i, count := range point.BucketCounts {
					if count > 0 && i < len(point.Bounds) {
						bound = point.Bounds[i]
					}
				}
			}
		}
	}
	sort.Strings(calls)
	want := []string{
		"postgresql issue_policy error",
		"postgresql publish_event deadline_exceeded",
		"postgresql read_offer success",
		"pricing calculate_price cancelled",
		"product get_product invalid_request",
		"unknown unknown unknown",
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("dependency calls =\n%v\nwant\n%v", calls, want)
	}
	if bound != 0.025 {
		t.Errorf("20ms dependency bucket upper bound = %v, want 0.025", bound)
	}
	ended := spans.Ended()
	if len(ended) != 6 || ended[0].Name() != "postgresql read_offer" ||
		ended[0].SpanKind() != trace.SpanKindClient {
		t.Fatalf("spans = %d, first %q", len(ended), ended[0].Name())
	}
	if got := strings.Count(logs.String(), `msg="dependency completed"`); got != 6 {
		t.Errorf("completion logs = %d, want 6:\n%s", got, logs.String())
	}
	if strings.Contains(fmt.Sprint(metrics), marker) ||
		strings.Contains(logs.String(), marker) {
		t.Errorf("private marker escaped into signals")
	}
}

func TestNewDependencyObserver_RequiresProviders(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	meters := sdkmetric.NewMeterProvider()
	for name, build := range map[string]func() (*DependencyObserver, error){
		"logger": func() (*DependencyObserver, error) {
			return NewDependencyObserver(nil, meters, tracenoop.NewTracerProvider())
		},
		"meter provider": func() (*DependencyObserver, error) {
			return NewDependencyObserver(logger, nil, tracenoop.NewTracerProvider())
		},
		"tracer provider": func() (*DependencyObserver, error) {
			return NewDependencyObserver(logger, meters, nil)
		},
	} {
		if observer, err := build(); observer != nil || err == nil {
			t.Errorf("without %s: (%v, %v)", name, observer, err)
		}
	}
}
