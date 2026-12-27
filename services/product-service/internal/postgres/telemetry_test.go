package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/igor-baiborodine/insurance-hub/services/product-service/internal/application"
)

// recordingCalls keeps each finished call as dependency/operation/outcome.
type recordingCalls struct{ finished []string }

func (calls *recordingCalls) Start(
	ctx context.Context,
	dependency string,
	operation string,
) (context.Context, func(context.Context, string)) {
	return ctx, func(_ context.Context, outcome string) {
		calls.finished = append(calls.finished, dependency+"/"+operation+"/"+outcome)
	}
}

// unreachablePool connects lazily to a closed port, so every acquisition fails.
func unreachablePool(t *testing.T, maxConnections int32) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(
		"postgres://product@127.0.0.1:1/product?connect_timeout=1",
	)
	if err != nil {
		t.Fatal(err)
	}
	config.MinConns = 0
	config.MaxConns = maxConnections
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func collectMetrics(t *testing.T, reader *sdkmetric.ManualReader) map[string]metricdata.Metrics {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	measurements := map[string]metricdata.Metrics{}
	for _, scope := range collected.ScopeMetrics {
		for _, measurement := range scope.Metrics {
			measurements[measurement.Name] = measurement
		}
	}
	return measurements
}

func TestPoolObserver_ReportsPoolStateUntilClosed(t *testing.T) {
	// given
	metricReader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metricReader))
	t.Cleanup(func() { _ = meterProvider.Shutdown(context.Background()) })
	observer, err := NewPoolObserver(unreachablePool(t, 2), meterProvider)
	if err != nil {
		t.Fatalf("create pool observer: %v", err)
	}

	// when
	measurements := collectMetrics(t, metricReader)

	// then
	counts := measurements["db.client.connection.count"].Data.(metricdata.Sum[int64]).DataPoints
	if len(counts) != 2 {
		t.Fatalf("pool state points = %v", counts)
	}
	for _, point := range counts {
		state, ok := point.Attributes.Value(attribute.Key("db.client.connection.state"))
		if !ok || (state.AsString() != "idle" && state.AsString() != "used") ||
			point.Value != 0 {
			t.Errorf("unexpected pool state: %v", point)
		}
		name, ok := point.Attributes.Value(attribute.Key("db.client.connection.pool.name"))
		if !ok || name.AsString() != "product-reader" {
			t.Errorf("unexpected pool name: %v", point)
		}
	}
	maximum := measurements["db.client.connection.max"].Data.(metricdata.Sum[int64]).DataPoints
	if len(maximum) != 1 || maximum[0].Value != 2 {
		t.Errorf("pool maximum = %v, want 2", maximum)
	}

	// when
	if err := observer.Close(); err != nil {
		t.Fatalf("close pool observer: %v", err)
	}

	// then
	for name := range collectMetrics(t, metricReader) {
		if name == "db.client.connection.count" || name == "db.client.connection.max" {
			t.Errorf("pool metric continued after observer closed: %s", name)
		}
	}
}

func TestPoolObserver_CountsOnlyAcquisitionBoundTimeouts(t *testing.T) {
	// given
	metricReader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metricReader))
	t.Cleanup(func() { _ = meterProvider.Shutdown(context.Background()) })
	observer, err := NewPoolObserver(unreachablePool(t, 1), meterProvider)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observer.Close() })
	expired, cancelExpired := context.WithTimeout(context.Background(), 0)
	defer cancelExpired()
	cancelled, cancelParent := context.WithCancel(context.Background())
	cancelParent()
	callerBound, cancelCallerBound := context.WithTimeout(cancelled, time.Second)
	defer cancelCallerBound()

	// when the bound expires, the caller cancels, and an acquisition succeeds
	observer.recordAcquire(
		context.Background(),
		expired,
		time.Millisecond,
		context.DeadlineExceeded,
	)
	observer.recordAcquire(cancelled, callerBound, time.Millisecond, context.Canceled)
	observer.recordAcquire(context.Background(), context.Background(), time.Millisecond, nil)

	// then only the expired bound is an acquisition timeout, and every wait is recorded
	measurements := collectMetrics(t, metricReader)
	timeouts := measurements["db.client.connection.timeouts"].Data.(metricdata.Sum[int64]).DataPoints
	if len(timeouts) != 1 || timeouts[0].Value != 1 {
		t.Errorf("acquisition timeouts = %v, want 1", timeouts)
	}
	waits := measurements["db.client.connection.wait_time"].Data.(metricdata.Histogram[float64]).DataPoints
	if len(waits) != 1 || waits[0].Count != 3 {
		t.Errorf("acquisition waits = %v, want 3", waits)
	}
}

func TestReader_RecordsFailedReadsAsPostgreSQLCalls(t *testing.T) {
	// given
	calls := &recordingCalls{}
	reader, err := NewReader(unreachablePool(t, 1), time.Second, time.Second, calls, nil)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	// when
	_, listErr := reader.ListProducts(context.Background())
	_, _, getErr := reader.GetProduct(cancelled, "CAR")

	// then
	if !errors.Is(listErr, application.ErrUnavailable) || !errors.Is(getErr, context.Canceled) {
		t.Fatalf("read errors = %v, %v", listErr, getErr)
	}
	want := []string{"postgresql/list_products/error", "postgresql/get_product/cancelled"}
	if len(calls.finished) != len(want) ||
		calls.finished[0] != want[0] || calls.finished[1] != want[1] {
		t.Errorf("recorded calls = %v, want %v", calls.finished, want)
	}
}

func TestCallOutcome_ClassifiesContextAndErrors(t *testing.T) {
	for err, want := range map[error]string{
		nil:                              "success",
		context.Canceled:                 "cancelled",
		context.DeadlineExceeded:         "deadline_exceeded",
		application.ErrInvalidDefinition: "error",
		unavailable("read", errors.New("synthetic")): "error",
	} {
		if got := callOutcome(err); got != want {
			t.Errorf("callOutcome(%v) = %q, want %q", err, got, want)
		}
	}
}

func TestNewPoolObserver_RejectsMissingDependencies(t *testing.T) {
	if _, err := NewPoolObserver(nil, metricnoop.NewMeterProvider()); err == nil {
		t.Error("missing pool was accepted")
	}
	if _, err := NewPoolObserver(unreachablePool(t, 1), nil); err == nil {
		t.Error("missing meter provider was accepted")
	}
	var observer *PoolObserver
	if err := observer.Close(); err != nil {
		t.Errorf("nil observer close = %v", err)
	}
}
