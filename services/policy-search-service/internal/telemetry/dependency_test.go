package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"testing"

	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

func TestDependencyObserver_Start_RecordsBoundedCallSignals(t *testing.T) {
	// given
	const marker = "private-query-credential"
	reader := sdkmetric.NewManualReader()
	spans := tracetest.NewSpanRecorder()
	var logs bytes.Buffer
	observer, err := NewDependencyObserver(
		slog.New(slog.NewJSONHandler(&logs, nil)),
		sdkmetric.NewMeterProvider(
			sdkmetric.WithReader(reader),
			sdkmetric.WithView(metricViews()...),
		),
		sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// when
	for _, call := range []struct{ dependency, operation, outcome string }{
		{DependencyElasticsearch, OperationSearch, "success"},
		{DependencyElasticsearch, OperationSearch, "deadline_exceeded"},
		{DependencyElasticsearch, OperationReplace, "error"},
		{DependencyElasticsearch, OperationReplace, "cancelled"},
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
	var bounds []float64
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			switch recorded.Name {
			case "insurance_hub.policy_search.dependencies":
				if recorded.Unit != "{request}" {
					t.Errorf("dependency counter unit = %q", recorded.Unit)
				}
				for _, point := range recorded.Data.(metricdata.Sum[int64]).DataPoints {
					var labels []string
					for _, attr := range point.Attributes.ToSlice() {
						labels = append(labels, attr.Value.AsString())
					}
					calls = append(calls, strings.Join(labels, " "))
				}
			case "insurance_hub.policy_search.dependency.duration":
				if recorded.Unit != "s" {
					t.Errorf("dependency duration unit = %q", recorded.Unit)
				}
				bounds = recorded.Data.(metricdata.Histogram[float64]).DataPoints[0].Bounds
			}
		}
	}
	sort.Strings(calls)
	want := []string{
		"elasticsearch replace cancelled",
		"elasticsearch replace error",
		"elasticsearch search deadline_exceeded",
		"elasticsearch search success",
		"unknown unknown unknown",
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("dependency calls =\n%v\nwant\n%v", calls, want)
	}
	if len(bounds) != 14 || bounds[0] != 0.005 || bounds[13] != 10 {
		t.Errorf("dependency duration bounds = %v, want 5 ms to 10 s", bounds)
	}
	var names []string
	for _, span := range spans.Ended() {
		if span.SpanKind() != trace.SpanKindClient {
			t.Errorf("span %q kind = %v, want client", span.Name(), span.SpanKind())
		}
		names = append(names, span.Name())
	}
	sort.Strings(names)
	wantNames := []string{
		"elasticsearch replace", "elasticsearch replace", "elasticsearch search",
		"elasticsearch search", "unknown unknown",
	}
	if fmt.Sprint(names) != fmt.Sprint(wantNames) {
		t.Errorf("span names = %v, want %v", names, wantNames)
	}
	if strings.Contains(fmt.Sprint(metrics), marker) ||
		strings.Contains(logs.String(), marker) {
		t.Errorf("private marker escaped into signals")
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
	observer.Record(t.Context(), ReadinessRegistration, nil)
	observer.Record(t.Context(), ReadinessTermination, errors.New(marker))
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
			if recorded.Name != "insurance_hub.policy_search.dependency.ready" || !ok {
				continue
			}
			for _, point := range gauge.DataPoints {
				name, _ := point.Attributes.Value(
					"insurance_hub.policy_search.dependency",
				)
				got[name.AsString()] = point.Value
			}
		}
	}
	want := map[string]int64{
		"gateway": 1, "elasticsearch": 0, "registration": 1, "termination": 0, "unknown": 1,
	}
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

func TestNewDependencyObserver_RequiresDependencies(t *testing.T) {
	if _, err := NewDependencyObserver(
		nil,
		metricnoop.NewMeterProvider(),
		sdktrace.NewTracerProvider(),
	); err == nil {
		t.Fatal("missing logger accepted")
	}
}
