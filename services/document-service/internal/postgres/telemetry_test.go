package postgres

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// saturatedReaderPool never hands out a connection: every caller waits until its context ends,
// as it would on a pool whose connections are all in use.
type saturatedReaderPool struct{}

func (saturatedReaderPool) Acquire(ctx context.Context) (readerConnection, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// saturatedWriterPool never begins a transaction, for the same reason.
type saturatedWriterPool struct{}

func (saturatedWriterPool) Begin(ctx context.Context) (writerTransaction, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestPoolObserver_SaturatedPoolsReportWaitsAndTimeoutsPerPool(t *testing.T) {
	// given a reader and a writer whose pools are saturated
	metrics := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metrics))
	stat := unreachablePool(t)
	readerObserver, err := NewPoolObserver(stat, provider, ReaderPoolName)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readerObserver.Close() })
	writerObserver, err := NewPoolObserver(stat, provider, WriterPoolName)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writerObserver.Close() })
	reader, err := newReader(saturatedReaderPool{}, 30*time.Millisecond, time.Second, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	reader.poolObserver = readerObserver
	writer, err := newWriter(saturatedWriterPool{}, 30*time.Millisecond, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	writer.poolObserver = writerObserver
	started := time.Now()

	// when a lookup, an existence check and a metadata insert each need a connection
	_, findErr := reader.FindByPolicyNumber(t.Context(), "SYN-POLICY")
	_, keyErr := reader.HasObjectKey(t.Context(), "SYN-POLICY", "SYN-KEY")
	insertErr := writer.InsertObjectKey(t.Context(), "SYN-POLICY", "SYN-KEY")
	elapsed := time.Since(started)

	// then each fails at its acquisition bound and is counted under its own pool
	for name, err := range map[string]error{"find": findErr, "key": keyErr, "insert": insertErr} {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s error = %v, want the acquisition deadline", name, err)
		}
	}
	if elapsed > time.Second {
		t.Fatalf("saturated pools held the callers for %s", elapsed)
	}
	got := collectPoolMetrics(t, metrics)
	want := map[string]int64{
		"timeouts document-reader": 2, "timeouts document-writer": 1,
		"waits document-reader": 2, "waits document-writer": 1,
		"max document-reader": 3, "max document-writer": 3,
		"idle document-reader": 0, "used document-reader": 0,
		"idle document-writer": 0, "used document-writer": 0,
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %d, want %d (all: %v)", key, got[key], value, got)
		}
	}
}

func TestPoolObserver_CallerCancellationIsNotAnAcquisitionTimeout(t *testing.T) {
	// given
	metrics := sdkmetric.NewManualReader()
	observer, err := NewPoolObserver(
		unreachablePool(t),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(metrics)),
		ReaderPoolName,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observer.Close() })
	reader, err := newReader(saturatedReaderPool{}, time.Second, time.Second, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	reader.poolObserver = observer
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	// when the caller's own deadline ends the wait
	_, err = reader.FindByPolicyNumber(ctx, "SYN-POLICY")

	// then
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the caller's deadline", err)
	}
	got := collectPoolMetrics(t, metrics)
	if got["timeouts document-reader"] != 0 || got["waits document-reader"] != 1 {
		t.Errorf("pool signals = %v, want one wait and no timeout", got)
	}
}

func TestNewPoolObserver_RejectsMissingDependenciesAndUnknownPools(t *testing.T) {
	// given
	stat := unreachablePool(t)
	provider := metricnoop.NewMeterProvider()

	// when / then
	for name, build := range map[string]func() (*PoolObserver, error){
		"pool":     func() (*PoolObserver, error) { return NewPoolObserver(nil, provider, ReaderPoolName) },
		"meter":    func() (*PoolObserver, error) { return NewPoolObserver(stat, nil, ReaderPoolName) },
		"unknown":  func() (*PoolObserver, error) { return NewPoolObserver(stat, provider, "other") },
		"no label": func() (*PoolObserver, error) { return NewPoolObserver(stat, provider, "") },
	} {
		if observer, err := build(); err == nil || observer != nil {
			t.Errorf("%s: observer = %v, err = %v", name, observer, err)
		}
	}
}

// unreachablePool is a real pool of three connections that never dials, so its Stat reports
// an idle pool.
func unreachablePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	config, err := pgxpool.ParseConfig("postgres://synthetic@" + address + "/document")
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 3
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// collectPoolMetrics returns "<signal> <pool>" keys: timeouts, waits (histogram counts), max,
// and the idle and used connection counts.
func collectPoolMetrics(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var resource metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &resource); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, scope := range resource.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			switch data := recorded.Data.(type) {
			case metricdata.Sum[int64]:
				for _, point := range data.DataPoints {
					pool, _ := point.Attributes.Value(
						"db.client.connection.pool.name",
					)
					key := pool.AsString()
					switch recorded.Name {
					case "db.client.connection.timeouts":
						got["timeouts "+key] += point.Value
					case "db.client.connection.max":
						got["max "+key] = point.Value
					case "db.client.connection.count":
						state, _ := point.Attributes.Value(
							"db.client.connection.state",
						)
						got[state.AsString()+" "+key] = point.Value
					}
				}
			case metricdata.Histogram[float64]:
				for _, point := range data.DataPoints {
					pool, _ := point.Attributes.Value(
						"db.client.connection.pool.name",
					)
					got["waits "+pool.AsString()] += int64(point.Count)
				}
			}
		}
	}
	return got
}
