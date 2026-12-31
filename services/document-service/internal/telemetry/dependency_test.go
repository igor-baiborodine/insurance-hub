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

	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/application"
)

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
		{DependencyPostgreSQL, OperationFindDocuments, "success"},
		{DependencyPostgreSQL, OperationFindObjectKey, "success"},
		{DependencyPostgreSQL, OperationInsertDocument, "error"},
		{DependencyObjectStore, OperationReadDocument, "deadline_exceeded"},
		{DependencyObjectStore, OperationUploadDocument, "cancelled"},
		{DependencyJSReport, OperationRenderPolicy, "success"},
		{DependencyJSReport, OperationUploadDocument, "success"},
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
			case "insurance_hub.document.dependencies":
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
			case "insurance_hub.document.dependency.duration":
				if recorded.Unit != "s" {
					t.Errorf("dependency duration unit = %q", recorded.Unit)
				}
				bounds = recorded.Data.(metricdata.Histogram[float64]).DataPoints[0].Bounds
			}
		}
	}
	sort.Strings(calls)
	want := []string{
		"jsreport render_policy success",
		"jsreport unknown success",
		"object_store read_document deadline_exceeded",
		"object_store upload_document cancelled",
		"postgresql find_documents success",
		"postgresql find_object_key success",
		"postgresql insert_document error",
		"unknown unknown unknown",
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Errorf("dependency calls =\n%v\nwant\n%v", calls, want)
	}
	if len(bounds) != 14 || bounds[0] != 0.005 || bounds[13] != 10 {
		t.Errorf("dependency duration bounds = %v, want 5 ms to 10 s", bounds)
	}
	if got := len(spans.Ended()); got != 8 {
		t.Fatalf("spans = %d, want 8", got)
	}
	if got := strings.Count(logs.String(), `msg="dependency completed"`); got != 8 {
		t.Errorf("completion logs = %d, want 8:\n%s", got, logs.String())
	}
	if strings.Contains(fmt.Sprint(metrics), marker) ||
		strings.Contains(logs.String(), marker) {
		t.Errorf("private marker escaped into signals")
	}
}

// E03: a JSReport render during generation is the client span "jsreport render_policy"; its
// metrics and span name the call by dependency and operation and carry no generation stage.
func TestDependencyObserver_RecordsRenderAsJSReportCallWithoutStage(t *testing.T) {
	// given
	reader := sdkmetric.NewManualReader()
	spans := tracetest.NewSpanRecorder()
	observer, err := NewDependencyObserver(
		slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)),
	)
	if err != nil {
		t.Fatal(err)
	}

	// when
	ctx, finish := observer.Start(t.Context(), DependencyJSReport, OperationRenderPolicy)
	finish(ctx, "error")

	// then
	ended := spans.Ended()
	if len(ended) != 1 || ended[0].Name() != "jsreport render_policy" ||
		ended[0].SpanKind() != trace.SpanKindClient {
		t.Fatalf("spans = %v, want one client span jsreport render_policy", ended)
	}
	spanAttributes := map[string]string{}
	for _, attr := range ended[0].Attributes() {
		spanAttributes[string(attr.Key)] = attr.Value.String()
	}
	if spanAttributes["insurance_hub.document.operation"] != OperationRenderPolicy ||
		spanAttributes["error.type"] != "error" {
		t.Errorf("span attributes = %v", spanAttributes)
	}
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &metrics); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			if recorded.Name != "insurance_hub.document.dependencies" {
				continue
			}
			for _, point := range recorded.Data.(metricdata.Sum[int64]).DataPoints {
				operation, _ := point.Attributes.Value(
					"insurance_hub.document.operation",
				)
				if operation.AsString() != OperationRenderPolicy {
					t.Errorf(
						"operation = %q, want %q",
						operation.AsString(),
						OperationRenderPolicy,
					)
				}
				for _, attr := range point.Attributes.ToSlice() {
					keys = append(keys, string(attr.Key))
				}
			}
		}
	}
	sort.Strings(keys)
	want := []string{
		"insurance_hub.document.dependency",
		"insurance_hub.document.operation",
		"insurance_hub.document.outcome",
	}
	if fmt.Sprint(keys) != fmt.Sprint(want) {
		t.Errorf("dependency metric keys = %v, want %v", keys, want)
	}
	for key := range spanAttributes {
		if strings.HasSuffix(key, ".stage") {
			t.Errorf("span carries a generation stage: %s", key)
		}
	}
}

func TestObservers_RequireDependenciesAndRecordLookupOutcomes(t *testing.T) {
	// given
	logger := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	meter := metricnoop.NewMeterProvider()
	tracer := tracenoop.NewTracerProvider()

	// when / then
	if _, err := NewDependencyObserver(nil, meter, tracer); err == nil {
		t.Fatal("missing dependency observer logger accepted")
	}
	if _, err := NewDependencyObserver(logger, nil, tracer); err == nil {
		t.Fatal("missing dependency meter accepted")
	}
	if _, err := NewDependencyObserver(logger, meter, nil); err == nil {
		t.Fatal("missing dependency tracer accepted")
	}
	if _, err := NewLookupObserver(nil, meter); err == nil {
		t.Fatal("missing lookup logger accepted")
	}
	if _, err := NewLookupObserver(logger, nil); err == nil {
		t.Fatal("missing lookup meter accepted")
	}

	// given
	observer, err := NewLookupObserver(logger, meter)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		omitted int
		err     error
	}{
		{0, nil},
		{1, nil},
		{0, context.Canceled},
		{0, context.DeadlineExceeded},
		{0, application.ErrResponseLimit},
		{0, application.ErrUnavailable},
		{0, errors.New("unexpected")},
	}
	for _, test := range tests {
		// when / then
		observer.Record(context.Background(), 1, test.omitted, test.err)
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
	observer.Record(t.Context(), DependencyPostgreSQL, nil)
	observer.Record(t.Context(), DependencyObjectStore, nil)
	observer.Record(t.Context(), ReadinessRegistration, errors.New(marker))
	observer.Record(t.Context(), DependencyPostgreSQL, errors.New(marker))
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
			if recorded.Name != "insurance_hub.document.dependency.ready" || !ok {
				continue
			}
			for _, point := range gauge.DataPoints {
				name, _ := point.Attributes.Value(
					"insurance_hub.document.dependency",
				)
				got[name.AsString()] = point.Value
			}
		}
	}
	want := map[string]int64{
		"gateway": 1, "object_store": 1, "postgresql": 0, "registration": 0, "unknown": 1,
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
