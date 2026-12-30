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

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

func testDependencySettings() DependencySettings {
	return DependencySettings{
		Prefix: "insurance_hub.test",
		Calls: map[string][]string{
			"postgresql":   {"list_items", "get_item"},
			"object_store": {"read_document"},
		},
		Readiness: []string{"gateway", "postgresql"},
	}
}

func TestDependencyObserver_Record_RecordsLatestBoundedReadiness(t *testing.T) {
	// given
	const marker = "private-dependency-marker"
	reader := sdkmetric.NewManualReader()
	observer, err := NewDependencyObserver(
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		tracenoop.NewTracerProvider(),
		testDependencySettings(),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// when
	observer.Record(ctx, "gateway", nil)
	observer.Record(ctx, "postgresql", nil)
	observer.Record(ctx, "postgresql", errors.New(marker))
	observer.Record(ctx, "object_store", nil)
	observer.Record(ctx, marker, nil)

	// then
	ready := collectMetric(t, reader, "insurance_hub.test.dependency.ready")
	got := map[string]int64{}
	for _, point := range ready.Data.(metricdata.Gauge[int64]).DataPoints {
		dependency, _ := point.Attributes.Value("insurance_hub.test.dependency")
		got[dependency.AsString()] = point.Value
	}
	want := map[string]int64{"gateway": 1, "postgresql": 0, "unknown": 1}
	if ready.Unit != "{dependency}" || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("readiness unit %q values %v, want {dependency} %v", ready.Unit, got, want)
	}
	if strings.Contains(fmt.Sprint(ready), marker) {
		t.Errorf("private marker escaped into metrics: %v", ready)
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
		slog.New(slog.NewJSONHandler(&logs, nil)),
		sdkmetric.NewMeterProvider(
			sdkmetric.WithReader(reader),
			sdkmetric.WithView(LatencyView("insurance_hub.test.dependency.duration")),
		),
		sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)),
		testDependencySettings(),
		func() time.Time {
			clock = clock.Add(20 * time.Millisecond)
			return clock
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	calls := []struct{ dependency, operation, outcome string }{
		{"postgresql", "list_items", "success"},
		{"postgresql", "get_item", "invalid_request"},
		{"postgresql", "get_item", "cancelled"},
		{"object_store", "read_document", "deadline_exceeded"},
		{"object_store", "read_document", "error"},
		{"object_store", "get_item", "success"},
		{marker, marker, marker},
	}

	// when
	for _, call := range calls {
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
	counter := collectMetric(t, reader, "insurance_hub.test.dependencies")
	var got []string
	for _, point := range counter.Data.(metricdata.Sum[int64]).DataPoints {
		got = append(got, strings.Join([]string{
			attributeValue(point.Attributes, "insurance_hub.test.dependency"),
			attributeValue(point.Attributes, "insurance_hub.test.operation"),
			attributeValue(point.Attributes, "insurance_hub.test.outcome"),
		}, " "))
	}
	sort.Strings(got)
	want := []string{
		"object_store read_document deadline_exceeded",
		"object_store read_document error",
		"object_store unknown success",
		"postgresql get_item cancelled",
		"postgresql get_item invalid_request",
		"postgresql list_items success",
		"unknown unknown unknown",
	}
	if counter.Unit != "{request}" || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("calls unit %q =\n%v\nwant {request}\n%v", counter.Unit, got, want)
	}
	duration := collectMetric(t, reader, "insurance_hub.test.dependency.duration")
	for _, point := range duration.Data.(metricdata.Histogram[float64]).DataPoints {
		// Each call takes 20 ms, which falls in the bucket bounded by 25 ms.
		if duration.Unit != "s" || point.BucketCounts[2] != point.Count {
			t.Errorf("duration unit %q buckets %v, want s and the 25 ms bucket",
				duration.Unit, point.BucketCounts)
		}
	}

	wantSpans := []struct {
		name       string
		attributes string
		errorType  string
	}{
		{"postgresql list_items", "postgresql list_items success", ""},
		{"postgresql get_item", "postgresql get_item invalid_request", ""},
		{"postgresql get_item", "postgresql get_item cancelled", "cancelled"},
		{
			"object_store read_document",
			"object_store read_document deadline_exceeded",
			"deadline_exceeded",
		},
		{"object_store read_document", "object_store read_document error", "error"},
		{"object_store unknown", "object_store unknown success", ""},
		{"unknown unknown", "unknown unknown unknown", "unknown"},
	}
	ended := spans.Ended()
	if len(ended) != len(wantSpans) {
		t.Fatalf("ended spans = %d, want %d", len(ended), len(wantSpans))
	}
	for i, span := range ended {
		spanAttributes := attribute.NewSet(span.Attributes()...)
		errorType := attributeValue(spanAttributes, "error.type")
		attributes := strings.Join([]string{
			attributeValue(spanAttributes, "insurance_hub.test.dependency"),
			attributeValue(spanAttributes, "insurance_hub.test.operation"),
			attributeValue(spanAttributes, "insurance_hub.test.outcome"),
		}, " ")
		wantStatus := codes.Unset
		if wantSpans[i].errorType != "" {
			wantStatus = codes.Error
		}
		if span.Name() != wantSpans[i].name || span.SpanKind() != trace.SpanKindClient ||
			attributes != wantSpans[i].attributes || errorType != wantSpans[i].errorType ||
			span.Status().Code != wantStatus {
			t.Errorf(
				"span %d = %q kind %v attributes %q error.type %q status %v, "+
					"want %q client %q %q %v",
				i,
				span.Name(),
				span.SpanKind(),
				attributes,
				errorType,
				span.Status().Code,
				wantSpans[i].name,
				wantSpans[i].attributes,
				wantSpans[i].errorType,
				wantStatus,
			)
		}
		if span.InstrumentationScope().Name != "insurance-hub/service" {
			t.Errorf("span %d scope = %q", i, span.InstrumentationScope().Name)
		}
	}

	wantLevels := []string{"INFO", "INFO", "WARN", "WARN", "ERROR", "INFO", "ERROR"}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != len(wantLevels) {
		t.Fatalf(
			"completion logs = %d, want %d:\n%s",
			len(lines),
			len(wantLevels),
			logs.String(),
		)
	}
	for i, line := range lines {
		for _, fragment := range []string{
			`"level":"` + wantLevels[i] + `"`,
			`"msg":"dependency completed"`,
			`"dependency":`, `"operation":`, `"outcome":`, `"duration_ms":20`,
		} {
			if !strings.Contains(line, fragment) {
				t.Errorf("log %d lacks %s: %s", i, fragment, line)
			}
		}
	}
	if strings.Contains(fmt.Sprint(counter, duration), marker) ||
		strings.Contains(logs.String(), marker) {
		t.Errorf("private marker escaped into signals")
	}
}

func TestNewDependencyObserver_RejectsInvalidSettings(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	meters := sdkmetric.NewMeterProvider()
	tracers := tracenoop.NewTracerProvider()
	cases := []struct {
		name   string
		logger *slog.Logger
		modify func(*DependencySettings)
	}{
		{name: "missing logger", modify: func(*DependencySettings) {}},
		{
			name:   "prefix without namespace",
			logger: logger,
			modify: func(settings *DependencySettings) { settings.Prefix = "insurance_hub" },
		},
		{
			name:   "upper-case prefix",
			logger: logger,
			modify: func(settings *DependencySettings) { settings.Prefix = "Insurance_hub.test" },
		},
		{
			name:   "no calls",
			logger: logger,
			modify: func(settings *DependencySettings) { settings.Calls = nil },
		},
		{
			name:   "no readiness",
			logger: logger,
			modify: func(settings *DependencySettings) { settings.Readiness = nil },
		},
		{
			name:   "dependency without operations",
			logger: logger,
			modify: func(settings *DependencySettings) { settings.Calls["jsreport"] = nil },
		},
		{
			name:   "operation outside snake case",
			logger: logger,
			modify: func(settings *DependencySettings) {
				settings.Calls["postgresql"] = []string{"get-item"}
			},
		},
		{
			name:   "readiness outside snake case",
			logger: logger,
			modify: func(settings *DependencySettings) { settings.Readiness = []string{"Gateway"} },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// given
			settings := testDependencySettings()
			tc.modify(&settings)

			// when
			observer, err := NewDependencyObserver(tc.logger, meters, tracers, settings)

			// then
			if err == nil || observer != nil {
				t.Errorf(
					"observer = %v, err = %v, want a constructor error",
					observer,
					err,
				)
			}
		})
	}
}

func attributeValue(set attribute.Set, key attribute.Key) string {
	value, _ := set.Value(key)
	return value.AsString()
}
