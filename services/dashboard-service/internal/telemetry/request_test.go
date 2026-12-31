package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"testing"

	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestNewRequestObserver_RequiresDependencies(t *testing.T) {
	provider := noop.NewMeterProvider()
	logger := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	if _, err := NewRequestObserver(nil, provider); err == nil {
		t.Fatal("missing logger accepted")
	}
	if _, err := NewRequestObserver(logger, nil); err == nil {
		t.Fatal("missing meter provider accepted")
	}
}

func TestRequestObserver_RecordsBoundedGRPCOutcomes(t *testing.T) {
	for _, test := range []struct {
		status  string
		outcome string
		level   string
		logged  string
	}{
		{status: "OK", outcome: "success", level: "INFO", logged: "OK"},
		{status: "INVALID_ARGUMENT", outcome: "invalid_request", level: "INFO", logged: "INVALID_ARGUMENT"},
		{status: "CANCELLED", outcome: "cancelled", level: "WARN", logged: "CANCELLED"},
		{status: "DEADLINE_EXCEEDED", outcome: "deadline_exceeded", level: "WARN", logged: "DEADLINE_EXCEEDED"},
		{status: "INTERNAL", outcome: "internal_error", level: "ERROR", logged: "INTERNAL"},
		{status: "private-status", outcome: "internal_error", level: "ERROR", logged: "UNKNOWN"},
	} {
		t.Run(test.status, func(t *testing.T) {
			observer, output := requestObserver(t)

			observer.StartGRPC(context.Background(), OperationAgentSales).
				Finish(context.Background(), test.status)

			record := decodeCompletion(t, output)
			assertLogValue(t, record, "operation", OperationAgentSales)
			assertLogValue(t, record, "transport", "grpc")
			assertLogValue(t, record, "outcome", test.outcome)
			assertLogValue(t, record, "rpc_status_code", test.logged)
			assertLogValue(t, record, "level", test.level)
			if bytes.Contains(output.Bytes(), []byte("private-status")) {
				t.Fatal("unbounded transport status was logged")
			}
		})
	}
}

func TestRequestObserver_RecordsBoundedHTTPOutcomes(t *testing.T) {
	for _, test := range []struct {
		name      string
		route     string
		status    int
		operation string
		outcome   string
		level     string
	}{
		{name: "success", route: "POST /dashboard/totalsales", status: 200, operation: "total_sales", outcome: "success", level: "INFO"},
		{name: "agent success", route: "POST /dashboard/agentssales", status: 200, operation: "agent_sales", outcome: "success", level: "INFO"},
		{name: "invalid request", route: "POST /unknown", status: 400, operation: "unknown", outcome: "invalid_request", level: "INFO"},
		{name: "cancelled", route: "POST /dashboard/totalsales", status: 499, operation: "total_sales", outcome: "cancelled", level: "WARN"},
		{name: "deadline", route: "POST /dashboard/totalsales", status: 504, operation: "total_sales", outcome: "deadline_exceeded", level: "WARN"},
		{name: "internal", route: "POST /dashboard/totalsales", status: 500, operation: "total_sales", outcome: "internal_error", level: "ERROR"},
	} {
		t.Run(test.name, func(t *testing.T) {
			observer, output := requestObserver(t)

			observer.StartHTTP(context.Background(), test.route).FinishHTTP(
				context.Background(), test.status,
			)

			record := decodeCompletion(t, output)
			assertLogValue(t, record, "operation", test.operation)
			assertLogValue(t, record, "transport", "http")
			if _, found := record["route"]; found {
				t.Errorf("completion log carries the route: %v", record)
			}
			assertLogValue(t, record, "outcome", test.outcome)
			assertLogValue(t, record, "level", test.level)
			if record["http_status_code"] != float64(test.status) {
				t.Errorf(
					"http_status_code = %v, want %d",
					record["http_status_code"],
					test.status,
				)
			}
		})
	}
}

func TestRequestObserver_BoundsUnknownOperationWithoutSensitiveValues(t *testing.T) {
	// given
	const privateMarker = "private-agent-login"
	observer, output := requestObserver(t)

	// when
	observer.StartGRPC(context.Background(), privateMarker).
		Finish(context.Background(), "OK")

	// then
	record := decodeCompletion(t, output)
	assertLogValue(t, record, "operation", "unknown")
	if bytes.Contains(output.Bytes(), []byte(privateMarker)) {
		t.Fatal("unbounded operation was logged")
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
	ctx, span := tracerProvider.Tracer("test").Start(t.Context(), "POST /dashboard/trends")

	// when
	observer.StartHTTP(ctx, "POST /dashboard/trends").FinishHTTP(ctx, 200)
	span.End()

	// then the span carries the path template as http.route, and no service route attribute
	attributes := map[string]string{}
	for _, attr := range spans.Ended()[0].Attributes() {
		attributes[string(attr.Key)] = attr.Value.String()
	}
	if attributes["http.route"] != "/dashboard/trends" {
		t.Errorf("http.route = %q", attributes["http.route"])
	}
	if _, found := attributes["insurance_hub.dashboard.route"]; found {
		t.Errorf("span carries the service route attribute: %v", attributes)
	}
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &metrics); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			if recorded.Name != "insurance_hub.dashboard.requests" {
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
		"insurance_hub.dashboard.operation",
		"insurance_hub.dashboard.outcome",
		"insurance_hub.dashboard.transport",
	}
	if fmt.Sprint(keys) != fmt.Sprint(want) {
		t.Errorf("request metric keys = %v, want %v", keys, want)
	}
}

func requestObserver(t *testing.T) (*RequestObserver, *bytes.Buffer) {
	t.Helper()
	output := &bytes.Buffer{}
	observer, err := NewRequestObserver(
		slog.New(slog.NewJSONHandler(output, nil)),
		noop.NewMeterProvider(),
	)
	if err != nil {
		t.Fatal(err)
	}
	return observer, output
}

func decodeCompletion(t *testing.T, output *bytes.Buffer) map[string]any {
	t.Helper()
	record := map[string]any{}
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatalf("decode completion log: %v", err)
	}
	return record
}

func assertLogValue(t *testing.T, record map[string]any, key string, want string) {
	t.Helper()
	if record[key] != want {
		t.Errorf("%s = %v, want %s", key, record[key], want)
	}
}
