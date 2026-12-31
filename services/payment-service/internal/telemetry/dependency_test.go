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

	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
)

func TestDependencyObserver_RecordsLatestBoundedReadiness(t *testing.T) {
	// given
	const marker = "private-dependency-marker"
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	observer, err := NewDependencyObserver(
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		provider,
		tracenoop.NewTracerProvider(),
	)
	if err != nil {
		t.Fatal(err)
	}

	// when
	observer.Record(t.Context(), ReadinessGateway, nil)
	observer.Record(t.Context(), DependencyPostgreSQL, nil)
	observer.Record(t.Context(), DependencyObjectStore, nil)
	observer.Record(t.Context(), DependencyPostgreSQL, errors.New(marker))
	observer.Record(t.Context(), "database", nil)
	observer.Record(t.Context(), marker, nil)

	// then
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &metrics); err != nil {
		t.Fatal(err)
	}
	got := dependencyReadiness(metrics)
	want := map[string]int64{"gateway": 1, "object_store": 1, "postgresql": 0, "unknown": 1}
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
	observer, err := NewDependencyObserver(
		slog.New(slog.NewTextHandler(&logs, nil)),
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
		{DependencyPostgreSQL, OperationReadAccountBalance, kittelemetry.OutcomeSuccess},
		{DependencyPostgreSQL, OperationStoreRegistration, kittelemetry.OutcomeDeadlineExceeded},
		{DependencyObjectStore, OperationReadStatement, kittelemetry.OutcomeError},
		{DependencyObjectStore, OperationListStatements, kittelemetry.OutcomeCancelled},
		{DependencyObjectStore, OperationListAccounts, kittelemetry.OutcomeSuccess},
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
			case "insurance_hub.payment.dependencies":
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
			case "insurance_hub.payment.dependency.duration":
				if recorded.Unit != "s" {
					t.Errorf("dependency duration unit = %q", recorded.Unit)
				}
				bounds = recorded.Data.(metricdata.Histogram[float64]).DataPoints[0].Bounds
			}
		}
	}
	sort.Strings(calls)
	want := []string{
		"object_store list_statements cancelled",
		"object_store read_statement error",
		"object_store unknown success",
		"postgresql read_account_balance success",
		"postgresql store_registration deadline_exceeded",
		"unknown unknown unknown",
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("dependency calls =\n%v\nwant\n%v", calls, want)
	}
	if len(bounds) != 14 || bounds[0] != 0.005 || bounds[13] != 10 {
		t.Errorf("dependency duration bounds = %v, want 5 ms to 10 s", bounds)
	}
	ended := spans.Ended()
	if len(ended) != 6 || ended[0].Name() != "postgresql read_account_balance" ||
		ended[0].SpanKind() != trace.SpanKindClient {
		t.Fatalf("spans = %d, first %q", len(ended), ended[0].Name())
	}
	for _, span := range ended {
		failed := span.Status().Code == codes.Error
		if span.Name() == "postgresql read_account_balance" && failed {
			t.Errorf("a successful PostgreSQL call marks its span as failed")
		}
		if span.Name() == "object_store read_statement" && !failed {
			t.Errorf("a failed object-store call leaves its span unmarked")
		}
	}
	if got := strings.Count(logs.String(), `msg="dependency completed"`); got != 6 {
		t.Errorf("completion logs = %d, want 6:\n%s", got, logs.String())
	}
	if strings.Contains(fmt.Sprint(metrics), marker) ||
		strings.Contains(logs.String(), marker) {
		t.Errorf("private marker escaped into signals")
	}
}

func dependencyReadiness(metrics metricdata.ResourceMetrics) map[string]int64 {
	readiness := map[string]int64{}
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			gauge, ok := recorded.Data.(metricdata.Gauge[int64])
			if recorded.Name != "insurance_hub.payment.dependency.ready" || !ok {
				continue
			}
			for _, point := range gauge.DataPoints {
				dependency, _ := point.Attributes.Value(
					"insurance_hub.payment.dependency",
				)
				readiness[dependency.AsString()] = point.Value
			}
		}
	}
	return readiness
}
