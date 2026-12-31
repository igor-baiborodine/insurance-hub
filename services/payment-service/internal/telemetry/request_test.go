package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestNewRequestObserver_RequiresLoggerAndProvider(t *testing.T) {
	// given
	logger := slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
	for name, test := range map[string]struct {
		logger   *slog.Logger
		provider metric.MeterProvider
	}{
		"missing logger":   {provider: metricnoop.NewMeterProvider()},
		"missing provider": {logger: logger},
	} {
		t.Run(name, func(t *testing.T) {
			// when
			observer, err := NewRequestObserver(test.logger, test.provider)

			// then
			if observer != nil || err == nil {
				t.Fatalf(
					"NewRequestObserver() = (%v, %v), want an error",
					observer,
					err,
				)
			}
		})
	}
}

func TestRequestObserver_RecordsBoundedOutcomesWithoutRequestData(t *testing.T) {
	// given
	metricReader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metricReader))
	spanRecorder := tracetest.NewSpanRecorder()
	traceProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spanRecorder))
	t.Cleanup(func() {
		_ = meterProvider.Shutdown(context.Background())
		_ = traceProvider.Shutdown(context.Background())
	})
	var logs bytes.Buffer
	observer, err := NewRequestObserver(
		slog.New(slog.NewJSONHandler(&logs, nil)),
		meterProvider,
	)
	if err != nil {
		t.Fatal(err)
	}
	tracer := traceProvider.Tracer("test")
	type completion struct{ transport, operation, outcome, level string }
	var want []completion
	grpcCases := []struct{ status, outcome, level string }{
		{"OK", "success", "INFO"},
		{"NOT_FOUND", "invalid_request", "INFO"},
		{"CANCELLED", "cancelled", "WARN"},
		{"DEADLINE_EXCEEDED", "deadline_exceeded", "WARN"},
		{"UNAVAILABLE", "internal_error", "ERROR"},
		{"private-status-marker", "internal_error", "ERROR"},
	}
	httpCases := []struct {
		route     string
		status    int
		operation string
		outcome   string
		level     string
	}{
		{"GET /payment/accounts", 200, "list_accounts", "success", "INFO"},
		{
			"GET /payment/accounts/{accountNumber}",
			499,
			"get_account_balance",
			"cancelled",
			"WARN",
		},
		{"GET /payment/accounts", 504, "list_accounts", "deadline_exceeded", "WARN"},
		{
			"GET /payment/accounts/{accountNumber}",
			404,
			"get_account_balance",
			"invalid_request",
			"INFO",
		},
		{"unmatched", 500, "unknown", "internal_error", "ERROR"},
	}

	// when
	for _, test := range grpcCases {
		ctx, span := tracer.Start(context.Background(), "grpc "+test.status)
		observer.StartGRPC(ctx, "list_accounts").Finish(ctx, test.status)
		span.End()
		want = append(want, completion{"grpc", "list_accounts", test.outcome, test.level})
	}
	for _, test := range httpCases {
		ctx, span := tracer.Start(context.Background(), test.route)
		observer.StartHTTP(ctx, test.route).FinishHTTP(ctx, test.status)
		span.End()
		want = append(want, completion{"http", test.operation, test.outcome, test.level})
	}
	var collected metricdata.ResourceMetrics
	collectErr := metricReader.Collect(context.Background(), &collected)

	// then
	if collectErr != nil {
		t.Fatal(collectErr)
	}
	wantKeys := map[string]bool{
		"http.response.status_code|insurance_hub.payment.operation|" +
			"insurance_hub.payment.outcome|insurance_hub.payment.transport": true,
		"insurance_hub.payment.operation|insurance_hub.payment.outcome|" +
			"insurance_hub.payment.transport|rpc.response.status_code": true,
	}
	names := map[string]bool{}
	for _, scope := range collected.ScopeMetrics {
		for _, measurement := range scope.Metrics {
			names[measurement.Name] = true
			var sets []attribute.Set
			switch data := measurement.Data.(type) {
			case metricdata.Sum[int64]:
				for _, point := range data.DataPoints {
					sets = append(sets, point.Attributes)
				}
			case metricdata.Histogram[float64]:
				for _, point := range data.DataPoints {
					sets = append(sets, point.Attributes)
				}
			}
			for _, set := range sets {
				if !wantKeys[requestAttributeKeys(set)] {
					t.Errorf(
						"%s attributes = %v",
						measurement.Name,
						set.ToSlice(),
					)
				}
			}
		}
	}
	if len(names) != 2 || !names["insurance_hub.payment.requests"] ||
		!names["insurance_hub.payment.request.duration"] {
		t.Errorf("request instruments = %v", names)
	}
	routes := map[string]string{}
	for _, span := range spanRecorder.Ended() {
		set := attribute.NewSet(span.Attributes()...)
		route, _ := set.Value("http.route")
		routes[span.Name()] = route.AsString()
		failed := span.Status().Code == codes.Error
		outcome, _ := set.Value("insurance_hub.payment.outcome")
		if healthy := outcome.AsString() == "success"; failed == healthy {
			t.Errorf(
				"span %q with outcome %q has status %v",
				span.Name(),
				outcome.AsString(),
				span.Status().Code,
			)
		}
	}
	if routes["GET /payment/accounts/{accountNumber}"] != "/payment/accounts/{accountNumber}" ||
		routes["unmatched"] != "" ||
		routes["grpc OK"] != "" {
		t.Errorf("span routes = %v", routes)
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != len(want) {
		t.Fatalf("completion logs = %d, want %d:\n%s", len(lines), len(want), logs.String())
	}
	for i, line := range lines {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		got := completion{
			transport: record["transport"].(string),
			operation: record["operation"].(string),
			outcome:   record["outcome"].(string),
			level:     record["level"].(string),
		}
		if got != want[i] {
			t.Errorf("completion %d = %+v, want %+v", i, got, want[i])
		}
		if _, ok := record["route"]; ok {
			t.Errorf("completion %d carries the route: %v", i, record)
		}
	}
	if !strings.Contains(lines[5], `"rpc_status_code":"UNKNOWN"`) {
		t.Errorf("unknown gRPC status is not normalized: %s", lines[5])
	}
}

func requestAttributeKeys(set attribute.Set) string {
	keys := make([]string, 0, set.Len())
	for _, attr := range set.ToSlice() {
		keys = append(keys, string(attr.Key))
	}
	sort.Strings(keys)
	return strings.Join(keys, "|")
}
