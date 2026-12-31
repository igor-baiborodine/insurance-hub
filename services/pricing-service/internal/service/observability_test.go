package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/igor-baiborodine/insurance-hub/services/pricing-service/internal/config"
)

const (
	callerTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	callerSpanID  = "00f067aa0ba902b7"
	privateMarker = "PRIVATE-MARKER-415"
)

type recordingTelemetry struct {
	metricReader  *sdkmetric.ManualReader
	spanRecorder  *tracetest.SpanRecorder
	meterProvider *sdkmetric.MeterProvider
	traceProvider *sdktrace.TracerProvider
}

func newRecordingTelemetry(t *testing.T) *recordingTelemetry {
	t.Helper()
	provider := &recordingTelemetry{
		metricReader: sdkmetric.NewManualReader(),
		spanRecorder: tracetest.NewSpanRecorder(),
	}
	provider.meterProvider = sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(provider.metricReader),
	)
	provider.traceProvider = sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(provider.spanRecorder),
	)
	t.Cleanup(func() {
		_ = provider.meterProvider.Shutdown(context.Background())
		_ = provider.traceProvider.Shutdown(context.Background())
	})
	return provider
}

func (provider *recordingTelemetry) MeterProvider() metric.MeterProvider {
	return provider.meterProvider
}

func (provider *recordingTelemetry) TracerProvider() trace.TracerProvider {
	return provider.traceProvider
}

func (*recordingTelemetry) HTTPPropagator() propagation.TextMapPropagator {
	return propagation.TraceContext{}
}

func (*recordingTelemetry) GRPCPropagator() propagation.TextMapPropagator {
	return propagation.TraceContext{}
}

// Shutdown leaves the recorders readable after the service stops.
func (*recordingTelemetry) Shutdown(context.Context) error { return nil }

func (provider *recordingTelemetry) collect(t *testing.T) map[string][]attribute.Set {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := provider.metricReader.Collect(context.Background(), &collected); err != nil {
		t.Fatal(err)
	}
	points := map[string][]attribute.Set{}
	for _, scope := range collected.ScopeMetrics {
		for _, measurement := range scope.Metrics {
			switch data := measurement.Data.(type) {
			case metricdata.Sum[int64]:
				for _, point := range data.DataPoints {
					points[measurement.Name] = append(
						points[measurement.Name],
						point.Attributes,
					)
				}
			case metricdata.Histogram[float64]:
				for _, point := range data.DataPoints {
					points[measurement.Name] = append(
						points[measurement.Name],
						point.Attributes,
					)
				}
			}
		}
	}
	return points
}

func TestRun_UnavailableTariffReadKeepsCallerTraceAndBoundedSignals(t *testing.T) {
	// given
	t.Setenv("PRICING_DATABASE_URL", "postgresql://go_pricing_reader:synthetic@127.0.0.1:1/"+
		"pricing?sslmode=verify-full&sslrootcert=%2Fnonexistent%2Fca.pem")
	loaded, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	settings := testConfig(t)
	settings.Database = loaded.Database
	poolConfig, err := pgxpool.ParseConfig(
		"postgres://go_pricing_reader@127.0.0.1:1/pricing?sslmode=disable",
	)
	if err != nil {
		t.Fatal(err)
	}
	poolConfig.MinConns = 0
	provider := newRecordingTelemetry(t)
	deps := productionDependencies()
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return provider, nil
	}
	deps.openPool = func(ctx context.Context, _ config.Database) (*pgxpool.Pool, error) {
		return pgxpool.NewWithConfig(ctx, poolConfig)
	}
	deps.checkDatabase = func(context.Context, *pgxpool.Pool, time.Duration, time.Duration) error {
		return nil
	}
	addresses := make(chan string, 3)
	deps.listen = recordingListen(addresses)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runResult := make(chan error, 1)
	go func() { runResult <- run(ctx, settings, discardLogger(), deps) }()
	_ = receiveString(t, addresses)
	httpAddress := receiveString(t, addresses)
	healthAddress := receiveString(t, addresses)
	client := &http.Client{Timeout: 2 * time.Second}
	waitForHTTPStatus(t, client, "http://"+healthAddress+"/readyz", http.StatusOK)
	body := strings.Replace(triHTTPBody, `"EUR"`, `"`+privateMarker+`"`, 1)
	request, err := http.NewRequest(
		http.MethodPost,
		"http://"+httpAddress+"/pricing/calculate",
		strings.NewReader(body),
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("traceparent", "00-"+callerTraceID+"-"+callerSpanID+"-01")

	// when
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	assertResponse(
		t,
		response,
		http.StatusServiceUnavailable,
		errorBody(14, "service unavailable"),
	)
	cancel()
	runErr := receiveError(t, runResult, "service did not stop")

	// then
	if runErr != nil {
		t.Fatalf("run returned %v", runErr)
	}
	spans := provider.spanRecorder.Ended()
	var httpServer, rpcClient, rpcServer, databaseCall sdktrace.ReadOnlySpan
	for _, span := range spans {
		if span.SpanContext().TraceID().String() != callerTraceID {
			t.Errorf("span %s left the caller trace", span.Name())
		}
		for _, attr := range span.Attributes() {
			if strings.Contains(attr.Value.String(), privateMarker) {
				t.Errorf("unsafe attribute on %s: %v", span.Name(), attr)
			}
		}
		switch {
		case span.Name() == "postgresql get_tariff":
			databaseCall = span
		case span.SpanKind() == trace.SpanKindClient:
			rpcClient = span
		case span.SpanKind() == trace.SpanKindServer &&
			span.Parent().SpanID().String() == callerSpanID:
			httpServer = span
		case span.SpanKind() == trace.SpanKindServer:
			rpcServer = span
		}
	}
	if len(spans) != 4 || httpServer == nil || rpcClient == nil || rpcServer == nil ||
		databaseCall == nil {
		t.Fatalf("request spans = %v", spans)
	}
	if rpcClient.Parent().SpanID() != httpServer.SpanContext().SpanID() ||
		rpcServer.Parent().SpanID() != rpcClient.SpanContext().SpanID() ||
		databaseCall.Parent().SpanID() != rpcServer.SpanContext().SpanID() {
		t.Fatal(
			"broken span chain: caller -> HTTP -> RPC client -> RPC server -> PostgreSQL",
		)
	}
	callAttrs := attribute.NewSet(databaseCall.Attributes()...)
	callOutcome, _ := callAttrs.Value("insurance_hub.pricing.outcome")
	if databaseCall.Status().Code != codes.Error || callOutcome.AsString() != "error" ||
		databaseCall.SpanKind() != trace.SpanKindClient {
		t.Errorf(
			"PostgreSQL span = %v %v",
			databaseCall.Status(),
			databaseCall.Attributes(),
		)
	}
	points := provider.collect(t)
	outcomes := map[string]bool{}
	for _, set := range points["insurance_hub.pricing.requests"] {
		transport, _ := set.Value("insurance_hub.pricing.transport")
		outcome, _ := set.Value("insurance_hub.pricing.outcome")
		outcomes[transport.AsString()+"/"+outcome.AsString()] = true
	}
	if len(outcomes) != 2 || !outcomes["http/internal_error"] ||
		!outcomes["grpc/internal_error"] {
		t.Errorf("request outcomes = %v", outcomes)
	}
	calls := points["insurance_hub.pricing.dependencies"]
	if len(calls) != 1 {
		t.Fatalf("dependency calls = %v", calls)
	}
	outcome, _ := calls[0].Value("insurance_hub.pricing.outcome")
	operation, _ := calls[0].Value("insurance_hub.pricing.operation")
	if outcome.AsString() != "error" || operation.AsString() != "get_tariff" {
		t.Errorf("dependency call = %v", calls[0].ToSlice())
	}
	for _, name := range []string{
		"insurance_hub.pricing.database.operations", "db.client.operation.duration",
	} {
		if _, ok := points[name]; ok {
			t.Errorf("retired metric %q is still recorded", name)
		}
	}
	if _, ok := points["db.client.connection.count"]; ok {
		t.Error("pool metrics continued after shutdown")
	}
	// The service's own request metrics are the serving contract; the HTTP and gRPC
	// instrumentation libraries record none.
	for name := range points {
		if strings.HasPrefix(name, "http.") || strings.HasPrefix(name, "rpc.") {
			t.Errorf("library metric %q is recorded", name)
		}
	}
	for name, sets := range points {
		for _, set := range sets {
			for _, attr := range set.ToSlice() {
				if strings.Contains(attr.Value.String(), privateMarker) {
					t.Errorf("unsafe %s label: %v", name, attr)
				}
			}
		}
	}
}

func TestRun_RecordsDependencyReadiness(t *testing.T) {
	// given
	t.Setenv("PRICING_DATABASE_URL", "postgresql://go_pricing_reader:synthetic@127.0.0.1:1/"+
		"pricing?sslmode=verify-full&sslrootcert=%2Fnonexistent%2Fca.pem")
	loaded, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	settings := testConfig(t)
	settings.Database = loaded.Database
	poolConfig, err := pgxpool.ParseConfig(
		"postgres://go_pricing_reader@127.0.0.1:1/pricing?sslmode=disable",
	)
	if err != nil {
		t.Fatal(err)
	}
	poolConfig.MinConns = 0
	provider := newRecordingTelemetry(t)
	deps := productionDependencies()
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return provider, nil
	}
	deps.openPool = func(ctx context.Context, _ config.Database) (*pgxpool.Pool, error) {
		return pgxpool.NewWithConfig(ctx, poolConfig)
	}
	var databaseDown atomic.Bool
	deps.checkDatabase = func(context.Context, *pgxpool.Pool, time.Duration, time.Duration) error {
		if databaseDown.Load() {
			return errors.New("synthetic database withdrawal")
		}
		return nil
	}
	addresses := make(chan string, 3)
	deps.listen = recordingListen(addresses)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runResult := make(chan error, 1)
	go func() { runResult <- run(ctx, settings, discardLogger(), deps) }()
	_ = receiveString(t, addresses)
	_ = receiveString(t, addresses)
	healthAddress := receiveString(t, addresses)
	client := &http.Client{Timeout: 2 * time.Second}

	// when the dependencies are healthy
	waitForHTTPStatus(t, client, "http://"+healthAddress+"/readyz", http.StatusOK)

	// then
	if got := readinessGauges(t, provider); got != "map[gateway:1 postgresql:1]" {
		t.Errorf("healthy readiness gauges = %s", got)
	}

	// when the database withdraws, readiness fails and names it
	databaseDown.Store(true)
	waitForHTTPStatus(
		t,
		client,
		"http://"+healthAddress+"/readyz",
		http.StatusServiceUnavailable,
	)

	// then
	if got := readinessGauges(t, provider); got != "map[gateway:1 postgresql:0]" {
		t.Errorf("withdrawn readiness gauges = %s", got)
	}
	cancel()
	if runErr := receiveError(t, runResult, "service did not stop"); runErr != nil {
		t.Fatalf("run returned %v", runErr)
	}
}

func readinessGauges(t *testing.T, provider *recordingTelemetry) string {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := provider.metricReader.Collect(context.Background(), &collected); err != nil {
		t.Fatal(err)
	}
	gauges := map[string]int64{}
	for _, scope := range collected.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			if recorded.Name != "insurance_hub.pricing.dependency.ready" {
				continue
			}
			for _, point := range recorded.Data.(metricdata.Gauge[int64]).DataPoints {
				dependency, _ := point.Attributes.Value(
					"insurance_hub.pricing.dependency",
				)
				gauges[dependency.AsString()] = point.Value
			}
		}
	}
	return fmt.Sprint(gauges)
}
