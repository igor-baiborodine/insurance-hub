package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"

	productv1 "github.com/igor-baiborodine/insurance-hub/services/product-service/gen/product/v1"
	"github.com/igor-baiborodine/insurance-hub/services/product-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/product-service/internal/config"
	"github.com/igor-baiborodine/insurance-hub/services/product-service/internal/domain"
	"github.com/igor-baiborodine/insurance-hub/services/product-service/internal/postgres"
)

func TestRun_TraversesRealGatewayRPCAndReadiness(t *testing.T) {
	settings := loadTestSettings(t)
	deps := productionDependencies()
	metrics := sdkmetric.NewManualReader()
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return meteredTelemetry{
			meters: sdkmetric.NewMeterProvider(sdkmetric.WithReader(metrics)),
		}, nil
	}
	deps.openPool = func(context.Context, config.Database) (*pgxpool.Pool, error) { return nil, nil }
	var databaseDown atomic.Bool
	deps.checkDatabase = func(context.Context, *pgxpool.Pool) error {
		if databaseDown.Load() {
			return errors.New("synthetic database withdrawal")
		}
		return nil
	}
	deps.newPoolObserver = func(*pgxpool.Pool, metric.MeterProvider) (*kittelemetry.PoolObserver, error) {
		return nil, nil
	}
	deps.newReader = func(*pgxpool.Pool, time.Duration, time.Duration, postgres.CallObserver, *kittelemetry.PoolObserver) (application.ProductReader, error) {
		return fakeProductReader{}, nil
	}
	var listenerMu sync.Mutex
	addresses := make([]string, 0, 3)
	deps.listen = func(network, _ string) (net.Listener, error) {
		listener, err := net.Listen(network, "127.0.0.1:0")
		if err == nil {
			listenerMu.Lock()
			addresses = append(addresses, listener.Addr().String())
			listenerMu.Unlock()
		}
		return listener, err
	}

	var logs bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, settings, slog.New(slog.NewJSONHandler(&logs, nil)), deps)
	}()
	grpcAddress, httpAddress, healthAddress := "", "", ""
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("run service: %v", err)
			}
			assertOneStartupRecord(
				t,
				logs.Bytes(),
				grpcAddress,
				httpAddress,
				healthAddress,
			)
		case <-time.After(3 * time.Second):
			t.Error("service did not stop")
		}
	})

	grpcAddress, httpAddress, healthAddress = waitForAddresses(t, &listenerMu, &addresses)
	waitForStatus(t, "http://"+healthAddress+"/readyz", http.StatusOK)
	response, err := http.Get("http://" + httpAddress + "/products/ONLY")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) !=
		`{"code":"ONLY","name":"Only product","maxNumberOfInsured":0}` {
		t.Fatalf("gateway response = (%d, %s)", response.StatusCode, body)
	}
	connection, err := grpc.NewClient(
		grpcAddress,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	rpcResponse, err := productv1.NewProductServiceClient(connection).ListProducts(
		context.Background(), &productv1.ListProductsRequest{},
	)
	if err != nil || len(rpcResponse.GetProducts()) != 1 {
		t.Fatalf("RPC response = (%v, %v)", rpcResponse, err)
	}
	if got := readinessGauges(t, metrics); got != "map[gateway:1 postgresql:1]" {
		t.Errorf("healthy readiness gauges = %s", got)
	}

	// when the database withdraws, readiness fails and names it
	databaseDown.Store(true)
	waitForStatus(t, "http://"+healthAddress+"/readyz", http.StatusServiceUnavailable)

	// then
	if got := readinessGauges(t, metrics); got != "map[gateway:1 postgresql:0]" {
		t.Errorf("withdrawn readiness gauges = %s", got)
	}
}

func readinessGauges(t *testing.T, reader *sdkmetric.ManualReader) string {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatal(err)
	}
	gauges := map[string]int64{}
	for _, scope := range collected.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			if recorded.Name != "insurance_hub.product.dependency.ready" {
				continue
			}
			for _, point := range recorded.Data.(metricdata.Gauge[int64]).DataPoints {
				dependency, _ := point.Attributes.Value(
					"insurance_hub.product.dependency",
				)
				gauges[dependency.AsString()] = point.Value
			}
		}
	}
	return fmt.Sprint(gauges)
}

type meteredTelemetry struct {
	fakeTelemetry
	meters metric.MeterProvider
}

func (provider meteredTelemetry) MeterProvider() metric.MeterProvider { return provider.meters }

func TestRun_RejectsInvalidProcessDependencies(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := Run(context.Background(), config.Config{}, nil); err == nil {
		t.Error("Run accepted a nil logger")
	}
	if err := Run(context.Background(), config.Config{}, logger); err == nil {
		t.Error("Run accepted missing startup and shutdown budgets")
	}
}

func TestRun_ForcesStalledRPCWithinShutdownBudget(t *testing.T) {
	// given
	settings := loadTestSettings(t)
	settings.RequestTimeout = 50 * time.Millisecond
	settings.ShutdownTimeout = 600 * time.Millisecond
	settings.ExporterTimeout = 300 * time.Millisecond
	deps := productionDependencies()
	provider := &recordingTelemetry{}
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return provider, nil
	}
	deps.openPool = func(context.Context, config.Database) (*pgxpool.Pool, error) { return nil, nil }
	deps.checkDatabase = func(context.Context, *pgxpool.Pool) error { return nil }
	deps.newPoolObserver = func(*pgxpool.Pool, metric.MeterProvider) (*kittelemetry.PoolObserver, error) {
		return nil, nil
	}
	reader := &stallingProductReader{started: make(chan struct{}), release: make(chan struct{})}
	deps.newReader = func(*pgxpool.Pool, time.Duration, time.Duration, postgres.CallObserver, *kittelemetry.PoolObserver) (application.ProductReader, error) {
		return reader, nil
	}
	var listenerMu sync.Mutex
	addresses := make([]string, 0, 3)
	deps.listen = func(network, _ string) (net.Listener, error) {
		listener, err := net.Listen(network, "127.0.0.1:0")
		if err == nil {
			listenerMu.Lock()
			addresses = append(addresses, listener.Addr().String())
			listenerMu.Unlock()
		}
		return listener, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runResult := make(chan error, 1)
	go func() {
		runResult <- run(ctx, settings, slog.New(slog.NewTextHandler(io.Discard, nil)), deps)
	}()
	grpcAddress, _, healthAddress := waitForAddresses(t, &listenerMu, &addresses)
	waitForStatus(t, "http://"+healthAddress+"/readyz", http.StatusOK)

	connection, err := grpc.NewClient(
		grpcAddress,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()

	// when
	requestDone := make(chan time.Time, 1)
	go func() {
		defer func() { requestDone <- time.Now() }()
		callCtx, cancelCall := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelCall()
		_, _ = productv1.NewProductServiceClient(connection).ListProducts(
			callCtx, &productv1.ListProductsRequest{},
		)
	}()
	select {
	case <-reader.started:
	case <-time.After(time.Second):
		t.Fatal("stalled read did not start")
	}
	shutdownStarted := time.Now()
	cancel()
	select {
	case err = <-runResult:
	case <-time.After(2 * time.Second):
		t.Fatal("forced shutdown did not complete")
	}
	elapsed := time.Since(shutdownStarted)
	close(reader.release)

	// then
	if elapsed > settings.ShutdownTimeout+150*time.Millisecond {
		t.Errorf("shutdown took %v, budget %v", elapsed, settings.ShutdownTimeout)
	}
	// A forced gRPC stop that finishes within the overall budget is not a shutdown error.
	if err != nil && !strings.Contains(err.Error(), "deadline exceeded") {
		t.Errorf("forced shutdown error = %v", err)
	}
	if provider.shutdowns != 1 {
		t.Errorf("telemetry shutdowns = %d, want 1", provider.shutdowns)
	}
	select {
	case finished := <-requestDone:
		// The graceful deadline (shutdown minus exporter) forces gRPC to stop before the overall one.
		forceClose := settings.ShutdownTimeout - settings.ExporterTimeout/2
		if released := finished.Sub(shutdownStarted); released > forceClose {
			t.Errorf(
				"stalled RPC released after %v, want before %v",
				released,
				forceClose,
			)
		}
	case <-time.After(time.Second):
		t.Error("stalled RPC remained blocked after forced shutdown")
	}
}

func TestRun_DatabaseOpenFailureShutsTelemetryDown(t *testing.T) {
	// given
	settings := loadTestSettings(t)
	deps := productionDependencies()
	provider := &recordingTelemetry{}
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return provider, nil
	}
	cause := errors.New("database unavailable")
	deps.openPool = func(context.Context, config.Database) (*pgxpool.Pool, error) {
		return nil, cause
	}
	listened := false
	deps.listen = func(string, string) (net.Listener, error) {
		listened = true
		return nil, errors.New("unexpected listener")
	}

	// when
	err := run(
		context.Background(),
		settings,
		slog.New(slog.NewTextHandler(io.Discard, nil)),
		deps,
	)

	// then
	if !errors.Is(err, cause) {
		t.Fatalf("run error = %v, want database open failure", err)
	}
	if provider.shutdowns != 1 {
		t.Errorf("telemetry shutdowns = %d, want 1", provider.shutdowns)
	}
	if listened {
		t.Error("listeners were acquired after the database open failure")
	}
}

type fakeTelemetry struct{}

func (fakeTelemetry) MeterProvider() metric.MeterProvider  { return metricnoop.NewMeterProvider() }
func (fakeTelemetry) TracerProvider() trace.TracerProvider { return noop.NewTracerProvider() }
func (fakeTelemetry) HTTPPropagator() propagation.TextMapPropagator {
	return propagation.TraceContext{}
}

func (fakeTelemetry) GRPCPropagator() propagation.TextMapPropagator {
	return propagation.TraceContext{}
}
func (fakeTelemetry) Shutdown(context.Context) error { return nil }

type fakeProductReader struct{}

func (fakeProductReader) ListProducts(context.Context) ([]domain.Product, error) {
	return []domain.Product{{Code: "ONLY", Name: "Only product"}}, nil
}

func (fakeProductReader) GetProduct(_ context.Context, code string) (domain.Product, bool, error) {
	if code != "ONLY" {
		return domain.Product{}, false, nil
	}
	return domain.Product{Code: "ONLY", Name: "Only product"}, true, nil
}

// stallingProductReader ignores cancellation so shutdown must force the transports closed.
type stallingProductReader struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (reader *stallingProductReader) ListProducts(context.Context) ([]domain.Product, error) {
	reader.once.Do(func() { close(reader.started) })
	<-reader.release
	return nil, nil
}

func (reader *stallingProductReader) GetProduct(
	context.Context,
	string,
) (domain.Product, bool, error) {
	reader.once.Do(func() { close(reader.started) })
	<-reader.release
	return domain.Product{}, false, nil
}

type recordingTelemetry struct {
	fakeTelemetry
	shutdowns int
}

func (provider *recordingTelemetry) Shutdown(context.Context) error {
	provider.shutdowns++
	return nil
}

func waitForAddresses(t *testing.T, mu *sync.Mutex, addresses *[]string) (string, string, string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		if len(*addresses) == 3 {
			values := append([]string(nil), (*addresses)...)
			mu.Unlock()
			return values[0], values[1], values[2]
		}
		mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	t.Fatal("service listeners were not created")
	return "", "", ""
}

func waitForStatus(t *testing.T, endpoint string, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		response, err := http.Get(endpoint)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == want {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s did not return %d", endpoint, want)
}

func loadTestSettings(t *testing.T) config.Config {
	t.Helper()
	t.Setenv("SERVICE_NAME", "product-service")
	t.Setenv(
		"PRODUCT_DATABASE_URL",
		"postgresql://unused:unused@127.0.0.1:1/product?sslmode=disable",
	)
	t.Setenv("DB_MAX_CONNS", "1")
	t.Setenv("DB_CONNECT_TIMEOUT", "500ms")
	t.Setenv("DB_ACQUIRE_TIMEOUT", "500ms")
	t.Setenv("DB_QUERY_TIMEOUT", "500ms")
	t.Setenv("HTTP_ADDR", "127.0.0.1:18081")
	t.Setenv("GRPC_ADDR", "127.0.0.1:19090")
	t.Setenv("HEALTH_ADDR", "127.0.0.1:18080")
	t.Setenv("STARTUP_TIMEOUT", "2s")
	t.Setenv("PROBE_TIMEOUT", "500ms")
	t.Setenv("REQUEST_TIMEOUT", "1s")
	t.Setenv("SHUTDOWN_TIMEOUT", "2s")
	t.Setenv("OTEL_ENABLED", "false")
	t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "500ms")
	settings, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return settings
}

func assertOneStartupRecord(
	t *testing.T,
	logs []byte,
	grpcAddress, httpAddress, healthAddress string,
) {
	t.Helper()
	var startups []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(logs), []byte("\n")) {
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatalf("decode log %q: %v", line, err)
		}
		if entry["msg"] == "service started" {
			startups = append(startups, entry)
		}
	}
	if len(startups) != 1 || startups[0]["grpc_address"] != grpcAddress ||
		startups[0]["http_address"] != httpAddress ||
		startups[0]["health_address"] != healthAddress {
		t.Errorf("startup records = %v", startups)
	}
}
