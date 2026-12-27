package postgres

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/igor-baiborodine/insurance-hub/services/pricing-service/internal/application"
)

const privateMarker = "PRIVATE-MARKER-415"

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

type observedSignals struct {
	metricReader  *sdkmetric.ManualReader
	meterProvider *sdkmetric.MeterProvider
}

func newObservedSignals(t *testing.T) observedSignals {
	t.Helper()
	signals := observedSignals{metricReader: sdkmetric.NewManualReader()}
	signals.meterProvider = sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(signals.metricReader),
	)
	t.Cleanup(func() { _ = signals.meterProvider.Shutdown(context.Background()) })
	return signals
}

func (signals observedSignals) collect(t *testing.T) map[string]metricdata.Metrics {
	t.Helper()
	var collected metricdata.ResourceMetrics
	if err := signals.metricReader.Collect(context.Background(), &collected); err != nil {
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

// lazyPool creates a pool that dials only when a read acquires a connection.
func lazyPool(t *testing.T, address string) *pgxpool.Pool {
	t.Helper()
	configuration, err := pgxpool.ParseConfig(
		"postgres://go_pricing_reader@" + address + "/pricing?sslmode=disable",
	)
	if err != nil {
		t.Fatal(err)
	}
	configuration.MinConns = 0
	configuration.MaxConns = 2
	configuration.ConnConfig.ConnectTimeout = time.Second
	pool, err := pgxpool.NewWithConfig(context.Background(), configuration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// silentListener accepts connections and never answers the PostgreSQL startup message.
func silentListener(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var accepted []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			accepted = append(accepted, connection)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
		mu.Lock()
		defer mu.Unlock()
		for _, connection := range accepted {
			_ = connection.Close()
		}
	})
	return listener.Addr().String()
}

func TestPoolObserver_ReportsPoolStateUntilClosed(t *testing.T) {
	// given
	signals := newObservedSignals(t)
	observer, err := NewPoolObserver(lazyPool(t, silentListener(t)), signals.meterProvider)
	if err != nil {
		t.Fatalf("create pool observer: %v", err)
	}

	// when
	measurements := signals.collect(t)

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
		if !ok || name.AsString() != "pricing-reader" {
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
	for name := range signals.collect(t) {
		if name == "db.client.connection.count" || name == "db.client.connection.max" {
			t.Errorf("pool metric continued after observer closed: %s", name)
		}
	}
}

func TestPoolObserver_CountsOnlyAcquisitionBoundTimeouts(t *testing.T) {
	// given
	signals := newObservedSignals(t)
	observer, err := NewPoolObserver(lazyPool(t, silentListener(t)), signals.meterProvider)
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
	measurements := signals.collect(t)
	timeouts := measurements["db.client.connection.timeouts"].Data.(metricdata.Sum[int64]).DataPoints
	if len(timeouts) != 1 || timeouts[0].Value != 1 {
		t.Errorf("acquisition timeouts = %v, want 1", timeouts)
	}
	waits := measurements["db.client.connection.wait_time"].Data.(metricdata.Histogram[float64]).DataPoints
	if len(waits) != 1 || waits[0].Count != 3 {
		t.Errorf("acquisition waits = %v, want 3", waits)
	}
}

func TestReader_GetTariff_RecordsAcquireTimeoutAsDeadlineExceededCall(t *testing.T) {
	// given
	signals := newObservedSignals(t)
	pool := lazyPool(t, silentListener(t))
	poolObserver, err := NewPoolObserver(pool, signals.meterProvider)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = poolObserver.Close() })
	calls := &recordingCalls{}
	reader, err := NewReader(pool, 50*time.Millisecond, time.Second, calls, poolObserver)
	if err != nil {
		t.Fatal(err)
	}

	// when
	_, found, readErr := reader.GetTariff(context.Background(), "TRI")

	// then
	if found || !errors.Is(readErr, application.ErrReaderUnavailable) {
		t.Fatalf("GetTariff() = (%t, %v)", found, readErr)
	}
	timeouts := signals.collect(t)["db.client.connection.timeouts"].Data.(metricdata.Sum[int64]).DataPoints
	if len(timeouts) != 1 || timeouts[0].Value != 1 {
		t.Errorf("acquire timeouts = %v, want one", timeouts)
	}
	if len(calls.finished) != 1 ||
		calls.finished[0] != "postgresql/get_tariff/deadline_exceeded" {
		t.Errorf("recorded calls = %v", calls.finished)
	}
}

func TestReader_GetTariff_RecordsFailedReadsAsPostgreSQLCalls(t *testing.T) {
	// given
	calls := &recordingCalls{}
	reader, err := NewReader(lazyPool(t, "127.0.0.1:1"), time.Second, time.Second, calls, nil)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	// when
	_, _, refusedErr := reader.GetTariff(context.Background(), "TRI")
	_, _, cancelledErr := reader.GetTariff(cancelled, "TRI")

	// then
	if !errors.Is(refusedErr, application.ErrReaderUnavailable) ||
		!errors.Is(cancelledErr, context.Canceled) {
		t.Fatalf("read errors = %v, %v", refusedErr, cancelledErr)
	}
	want := []string{"postgresql/get_tariff/error", "postgresql/get_tariff/cancelled"}
	if len(calls.finished) != len(want) ||
		calls.finished[0] != want[0] || calls.finished[1] != want[1] {
		t.Errorf("recorded calls = %v, want %v", calls.finished, want)
	}
}

func TestCallOutcome_ClassifiesContextAndErrors(t *testing.T) {
	// given
	acquireDeadline := readerFailure{
		operation: "acquire connection",
		cause:     context.DeadlineExceeded,
	}
	refusedConnection := readerFailure{
		operation: "acquire connection",
		cause:     errors.New(privateMarker),
	}
	for _, test := range []struct {
		name string
		err  error
		want string
	}{
		{"success", nil, "success"},
		{"invalid tariff", application.ErrTariffInvalid, "error"},
		{"ambiguous tariff", application.ErrTariffAmbiguous, "error"},
		{"refused connection", refusedConnection, "error"},
		{"acquire timeout", acquireDeadline, "deadline_exceeded"},
		{"cancelled request", context.Canceled, "cancelled"},
		{"expired request", context.DeadlineExceeded, "deadline_exceeded"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// when
			got := callOutcome(test.err)

			// then
			if got != test.want {
				t.Errorf("callOutcome(%v) = %s, want %s", test.err, got, test.want)
			}
		})
	}
}

func TestSelectTariff_PreservesInvalidBeforeAmbiguousPrecedence(t *testing.T) {
	// given
	base := []byte(`[{"position":1,"coverCode":"C1","condition":null,"formula":"10"}]`)
	markup := []byte(`[{"position":1,"kind":"perc_markup","condition":null,"factor":"1.00"}]`)
	valid := storedTariff{code: "TRI", rawBase: base, rawMarkup: markup}
	invalid := storedTariff{code: "TRI", rawBase: []byte(`[]`), rawMarkup: markup}
	for _, test := range []struct {
		name   string
		stored []storedTariff
		want   error
	}{
		{"single tariff", []storedTariff{valid}, nil},
		{"duplicate tariffs", []storedTariff{valid, valid}, application.ErrTariffAmbiguous},
		{"invalid duplicate", []storedTariff{valid, invalid}, application.ErrTariffInvalid},
		{
			"mismatched code",
			[]storedTariff{{code: "OTHER", rawBase: base, rawMarkup: markup}},
			application.ErrTariffInvalid,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			// when
			tariff, err := selectTariff("TRI", test.stored)

			// then
			if !errors.Is(err, test.want) ||
				(test.want == nil) != (tariff.Code == "TRI") {
				t.Errorf(
					"selectTariff() = (%+v, %v), want error %v",
					tariff,
					err,
					test.want,
				)
			}
		})
	}
}

func TestNewPoolObserver_RejectsMissingDependencies(t *testing.T) {
	if _, err := NewPoolObserver(nil, metricnoop.NewMeterProvider()); err == nil {
		t.Error("missing pool was accepted")
	}
	if _, err := NewPoolObserver(lazyPool(t, "127.0.0.1:1"), nil); err == nil {
		t.Error("missing meter provider was accepted")
	}
	var observer *PoolObserver
	if err := observer.Close(); err != nil {
		t.Errorf("nil observer close = %v", err)
	}
}
