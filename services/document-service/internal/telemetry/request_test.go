package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"testing"

	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestNewRequestObserver_RequiresLoggerAndProvider(t *testing.T) {
	// given
	provider := metricnoop.NewMeterProvider()
	logger := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	for _, test := range []struct {
		name     string
		logger   *slog.Logger
		provider metric.MeterProvider
	}{
		{name: "missing logger", provider: provider},
		{name: "missing provider", logger: logger},
	} {
		t.Run(test.name, func(t *testing.T) {
			// when / then
			if _, err := NewRequestObserver(test.logger, test.provider); err == nil {
				t.Fatal("missing observer dependency accepted")
			}
		})
	}
}

func TestRequestObserver_RecordsBoundedTransportOutcomes(t *testing.T) {
	// given
	var output bytes.Buffer
	observer, err := NewRequestObserver(
		slog.New(slog.NewJSONHandler(&output, nil)),
		metricnoop.NewMeterProvider(),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	type expectedRecord struct {
		transport string
		operation string
		outcome   string
		status    any
		level     string
	}
	expected := make([]expectedRecord, 0, 12)
	for _, test := range []struct {
		status     string
		normalized string
		outcome    string
		level      string
	}{
		{status: "OK", normalized: "OK", outcome: "success", level: "INFO"},
		{status: "INVALID_ARGUMENT", normalized: "INVALID_ARGUMENT", outcome: "invalid_request", level: "INFO"},
		{status: "CANCELLED", normalized: "CANCELLED", outcome: "cancelled", level: "WARN"},
		{status: "DEADLINE_EXCEEDED", normalized: "DEADLINE_EXCEEDED", outcome: "deadline_exceeded", level: "WARN"},
		{status: "INTERNAL", normalized: "INTERNAL", outcome: "internal_error", level: "ERROR"},
		{status: "private-status-marker", normalized: "UNKNOWN", outcome: "internal_error", level: "ERROR"},
	} {
		// when
		observer.StartGRPC(ctx, OperationFindDocuments).Finish(ctx, test.status)
		expected = append(expected, expectedRecord{
			transport: "grpc", operation: "find_documents", outcome: test.outcome,
			status: test.normalized, level: test.level,
		})
	}
	for _, test := range []struct {
		status  int
		outcome string
		level   string
	}{
		{status: 200, outcome: "success", level: "INFO"},
		{status: 400, outcome: "invalid_request", level: "INFO"},
		{status: 499, outcome: "cancelled", level: "WARN"},
		{status: 504, outcome: "deadline_exceeded", level: "WARN"},
		{status: 500, outcome: "internal_error", level: "ERROR"},
	} {
		// when
		observer.StartHTTP(ctx, "GET /documents/{policyNumber}").
			FinishHTTP(ctx, test.status)
		expected = append(expected, expectedRecord{
			transport: "http", operation: "find_documents", outcome: test.outcome,
			status: float64(test.status), level: test.level,
		})
	}

	// when
	observer.StartHTTP(ctx, "private-route-marker").FinishHTTP(ctx, 404)
	expected = append(expected, expectedRecord{
		transport: "http", operation: "unknown", outcome: "invalid_request",
		status: float64(404), level: "INFO",
	})

	// then
	decoder := json.NewDecoder(&output)
	for index, want := range expected {
		var record map[string]any
		if err := decoder.Decode(&record); err != nil {
			t.Fatalf("decode record %d: %v", index, err)
		}
		if record["msg"] != "request completed" ||
			record["transport"] != want.transport ||
			record["operation"] != want.operation ||
			record["outcome"] != want.outcome ||
			record["level"] != want.level {
			t.Errorf("record %d = %v", index, record)
		}
		if _, found := record["route"]; found {
			t.Errorf("record %d carries the route: %v", index, record)
		}
		status := record["rpc_status_code"]
		if want.transport == "http" {
			status = record["http_status_code"]
		}
		if status != want.status {
			t.Errorf("record %d status = %v, want %v", index, status, want.status)
		}
	}
	var extra map[string]any
	if err := decoder.Decode(&extra); err == nil {
		t.Fatalf("unexpected extra record: %v", extra)
	}
}

func TestRequestObserver_NamesHTTPRouteOnlyOnTheServerSpan(t *testing.T) {
	// given
	reader := sdkmetric.NewManualReader()
	spans := tracetest.NewSpanRecorder()
	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	observer, err := NewRequestObserver(
		slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, span := tracerProvider.Tracer("test").
		Start(t.Context(), "GET /documents/{policyNumber}")

	// when
	observer.StartHTTP(ctx, "GET /documents/{policyNumber}").FinishHTTP(ctx, 200)
	span.End()

	// then the span carries the path template as http.route, and no service route attribute
	attributes := map[string]string{}
	for _, attr := range spans.Ended()[0].Attributes() {
		attributes[string(attr.Key)] = attr.Value.String()
	}
	if attributes["http.route"] != "/documents/{policyNumber}" {
		t.Errorf("http.route = %q", attributes["http.route"])
	}
	if _, found := attributes["insurance_hub.document.route"]; found {
		t.Errorf("span carries the service route attribute: %v", attributes)
	}
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &metrics); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			if recorded.Name != "insurance_hub.document.requests" {
				continue
			}
			for _, attr := range recorded.Data.(metricdata.Sum[int64]).DataPoints[0].Attributes.ToSlice() {
				keys = append(keys, string(attr.Key))
			}
		}
	}
	sort.Strings(keys)
	want := []string{
		"http.response.status_code",
		"insurance_hub.document.operation",
		"insurance_hub.document.outcome",
		"insurance_hub.document.transport",
	}
	if len(keys) != len(want) {
		t.Fatalf("request metric keys = %v, want %v", keys, want)
	}
	for index := range want {
		if keys[index] != want[index] {
			t.Errorf("request metric keys = %v, want %v", keys, want)
		}
	}
}
