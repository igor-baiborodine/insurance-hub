package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/quick"
	"time"

	"go.opentelemetry.io/otel/attribute"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/application"
)

func TestDependencyObserver_RecordsOnlyBoundedOutcomes(t *testing.T) {
	// given
	tests := []struct {
		name       string
		operation  string
		dependency string
		result     string
		err        error
		want       string
	}{
		{
			"postgres success",
			OperationFindDocuments,
			DependencyPostgreSQL,
			DependencyResultSuccess,
			nil,
			"success",
		},
		{
			"object fetch failed",
			OperationFindDocuments,
			DependencyObjectStore,
			DependencyResultFetchFailed,
			nil,
			"fetch_failed",
		},
		{
			"cancelled",
			OperationGenerateDocument,
			DependencyPostgreSQL,
			DependencyResultSuccess,
			context.Canceled,
			"cancelled",
		},
		{
			"deadline",
			OperationGenerateDocument,
			DependencyObjectStore,
			DependencyResultSuccess,
			context.DeadlineExceeded,
			"deadline_exceeded",
		},
		{
			"safe error",
			"private-operation",
			"private-dependency",
			DependencyResultSuccess,
			errors.New("private-error"),
			"error",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// given
			var output bytes.Buffer
			recorder := tracetest.NewSpanRecorder()
			tracerProvider := sdktrace.NewTracerProvider(
				sdktrace.WithSpanProcessor(recorder),
			)
			t.Cleanup(func() { _ = tracerProvider.Shutdown(context.Background()) })
			observer, err := NewDependencyObserver(
				slog.New(slog.NewJSONHandler(&output, nil)),
				metricnoop.NewMeterProvider(),
				tracerProvider,
			)
			if err != nil {
				t.Fatal(err)
			}
			ctx, request := observer.Start(
				context.Background(),
				test.operation,
				test.dependency,
			)

			// when
			request.Finish(ctx, test.result, test.err)

			// then
			if !bytes.Contains(output.Bytes(), []byte(`"outcome":"`+test.want+`"`)) {
				t.Fatalf("log = %s", output.Bytes())
			}
			combined := output.String()
			for _, span := range recorder.Ended() {
				combined += span.Name()
				for _, item := range span.Attributes() {
					combined += string(item.Key) + item.Value.AsString()
				}
			}
			if strings.Contains(combined, "private-dependency") ||
				strings.Contains(combined, "private-operation") ||
				strings.Contains(combined, "private-error") {
				t.Fatalf("unbounded value emitted: %s", combined)
			}
		})
	}
}

func TestDependencyObserver_RecordsGenerationStageOnMetricsAndClientSpan(t *testing.T) {
	// given
	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	recorder := tracetest.NewSpanRecorder()
	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() {
		_ = tracerProvider.Shutdown(context.Background())
		_ = meterProvider.Shutdown(context.Background())
	})
	observer, err := NewDependencyObserver(
		slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		meterProvider,
		tracerProvider,
	)
	if err != nil {
		t.Fatal(err)
	}

	// when
	ctx, request := observer.Start(
		context.Background(),
		OperationGenerateDocument,
		DependencyJSReport,
	)
	request.Finish(ctx, DependencyResultSuccess, nil)

	// then
	wantAttributes := attribute.NewSet(
		attribute.String("insurance_hub.document.dependency", DependencyJSReport),
		attribute.String("insurance_hub.document.operation", OperationGenerateDocument),
		attribute.String("insurance_hub.document.stage", "render"),
		attribute.String("insurance_hub.document.outcome", DependencyResultSuccess),
	)
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &metrics); err != nil {
		t.Fatal(err)
	}
	measurementCount := 0
	for _, scope := range metrics.ScopeMetrics {
		for _, measurement := range scope.Metrics {
			switch data := measurement.Data.(type) {
			case metricdata.Sum[int64]:
				if measurement.Name == "insurance_hub.document.dependencies" {
					measurementCount++
					assertDependencyAttributes(
						t,
						data.DataPoints[0].Attributes,
						wantAttributes,
					)
				}
			case metricdata.Histogram[float64]:
				if measurement.Name == "insurance_hub.document.dependency.duration" {
					measurementCount++
					assertDependencyAttributes(
						t,
						data.DataPoints[0].Attributes,
						wantAttributes,
					)
				}
			}
		}
	}
	spans := recorder.Ended()
	if measurementCount != 2 || len(spans) != 1 ||
		spans[0].Name() != "jsreport generate_document" ||
		spans[0].SpanKind().String() != "client" {
		t.Fatalf("measurements = %d, spans = %+v", measurementCount, spans)
	}
	gotSpanAttributes := attribute.NewSet(spans[0].Attributes()...)
	assertDependencyAttributes(t, gotSpanAttributes, wantAttributes)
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
	ctx, request := observer.Start(
		context.Background(),
		OperationGenerateDocument,
		DependencyJSReport,
	)
	request.started = time.Now().Add(-30 * time.Millisecond)

	// when
	request.Finish(ctx, DependencyResultSuccess, nil)

	// then
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &metrics); err != nil {
		t.Fatal(err)
	}
	bound := -1.0
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			if recorded.Name != "insurance_hub.document.dependency.duration" {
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

func TestBoundedDependencyStage_RejectsUnexpectedCombinations(t *testing.T) {
	// given
	tests := []struct {
		operation  string
		dependency string
		want       string
	}{
		{OperationFindDocuments, DependencyPostgreSQL, "lookup"},
		{OperationFindDocuments, DependencyObjectStore, "lookup"},
		{OperationGenerateDocument, DependencyJSReport, "render"},
		{OperationGenerateDocument, DependencyObjectStore, "upload"},
		{OperationGenerateDocument, DependencyPostgreSQL, "metadata"},
		{OperationFindDocuments, DependencyJSReport, "unknown"},
		{"private-operation", DependencyPostgreSQL, "unknown"},
		{OperationGenerateDocument, "private-dependency", "unknown"},
	}

	for _, test := range tests {
		// when
		got := boundedDependencyStage(
			boundedDependencyOperation(test.operation),
			boundedDependency(test.dependency),
		)

		// then
		if got != test.want || strings.Contains(got, "private") {
			t.Errorf(
				"stage(%q, %q) = %q, want %q",
				test.operation,
				test.dependency,
				got,
				test.want,
			)
		}
	}
}

func TestDependencyBounds_KeepArbitraryInputsKnownOrUnknown(t *testing.T) {
	// given
	knownOperation := map[string]bool{
		OperationFindDocuments: true, OperationGenerateDocument: true, "unknown": true,
	}
	knownDependency := map[string]bool{
		DependencyPostgreSQL: true, DependencyObjectStore: true, DependencyJSReport: true,
		"unknown": true,
	}
	knownStage := map[string]bool{
		"lookup": true, "render": true, "upload": true, "metadata": true, "unknown": true,
	}

	// when / then
	err := quick.Check(func(operation, dependency string) bool {
		gotOperation := boundedDependencyOperation(operation)
		gotDependency := boundedDependency(dependency)
		stage := boundedDependencyStage(gotOperation, gotDependency)
		return knownOperation[gotOperation] && knownDependency[gotDependency] &&
			knownStage[stage]
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
}

func assertDependencyAttributes(t *testing.T, got, want attribute.Set) {
	t.Helper()
	if !got.Equals(&want) {
		t.Fatalf("attributes = %v, want %v", got.ToSlice(), want.ToSlice())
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
