package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/igor-baiborodine/insurance-hub/services/policy-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/policy-service/internal/postgres"
)

// saturatedPool never hands out a connection: every caller waits until its context ends, as it
// would on a pool whose connections are all in use.
type saturatedPool struct{ stat *pgxpool.Stat }

func (saturatedPool) BeginTx(ctx context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (pool saturatedPool) Stat() *pgxpool.Stat { return pool.stat }

// recordingCalls records each observed operation as "dependency operation outcome".
type recordingCalls struct {
	mu    sync.Mutex
	calls []string
}

func (calls *recordingCalls) Start(
	ctx context.Context,
	dependency string,
	operation string,
) (context.Context, func(context.Context, string)) {
	return ctx, func(_ context.Context, outcome string) {
		calls.mu.Lock()
		defer calls.mu.Unlock()
		calls.calls = append(calls.calls, dependency+" "+operation+" "+outcome)
	}
}

func TestStore_SaturatedPoolTimesOutWithinTheAcquireBound(t *testing.T) {
	// given
	reader := sdkmetric.NewManualReader()
	pool := saturatedPool{stat: unreachablePool(t).Stat()}
	poolObserver, err := postgres.NewPoolObserver(
		pool,
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = poolObserver.Close() })
	calls := &recordingCalls{}
	store, err := postgres.NewStore(pool, postgres.StoreSettings{
		AcquireTimeout: 50 * time.Millisecond, QueryTimeout: time.Second,
		RelayTimeout: 2 * time.Second, Calls: calls, Pool: poolObserver,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	started := time.Now()

	// when
	_, offerErr := store.Offer(ctx, "offer-1")
	_, relayErr := store.PublishNext(ctx, func(context.Context, application.EventIntent) error {
		return nil
	})
	elapsed := time.Since(started)

	// then
	for name, err := range map[string]error{"read": offerErr, "relay": relayErr} {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s error = %v, want the acquisition deadline", name, err)
		}
	}
	if elapsed > time.Second {
		t.Fatalf(
			"saturated pool held the callers for %s, want about two acquire bounds",
			elapsed,
		)
	}
	if fmt.Sprint(calls.calls) != "[postgresql read_offer deadline_exceeded]" {
		t.Errorf("observed calls = %v; an idle relay records none", calls.calls)
	}
	metrics := collect(t, reader)
	if metrics["db.client.connection.timeouts"] != 2 ||
		metrics["db.client.connection.wait_time"] != 2 {
		t.Errorf("pool signals = %v, want two waits and two timeouts", metrics)
	}
	if metrics["db.client.connection.max policy-writer"] != 3 ||
		metrics["db.client.connection.count idle"] != 0 {
		t.Errorf("pool gauges = %v", metrics)
	}
}

func TestStore_CallerCancellationIsNotAnAcquisitionTimeout(t *testing.T) {
	// given
	reader := sdkmetric.NewManualReader()
	pool := saturatedPool{stat: unreachablePool(t).Stat()}
	poolObserver, err := postgres.NewPoolObserver(
		pool,
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = poolObserver.Close() })
	calls := &recordingCalls{}
	store, err := postgres.NewStore(pool, postgres.StoreSettings{
		AcquireTimeout: time.Second,
		QueryTimeout:   time.Second,
		RelayTimeout:   2 * time.Second,
		Calls:          calls,
		Pool:           poolObserver,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	// when
	_, err = store.Policy(ctx, "policy-1")

	// then
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the caller's deadline", err)
	}
	if metrics := collect(t, reader); metrics["db.client.connection.timeouts"] != 0 {
		t.Errorf("caller deadline counted as an acquisition timeout: %v", metrics)
	}
	if fmt.Sprint(calls.calls) != "[postgresql read_policy deadline_exceeded]" {
		t.Errorf("observed calls = %v", calls.calls)
	}
}

func TestNewStore_RequiresPositiveBounds(t *testing.T) {
	pool := saturatedPool{}
	for name, settings := range map[string]postgres.StoreSettings{
		"acquire": {QueryTimeout: time.Second, RelayTimeout: time.Second},
		"query":   {AcquireTimeout: time.Second, RelayTimeout: time.Second},
		"relay":   {AcquireTimeout: time.Second, QueryTimeout: time.Second},
	} {
		if store, err := postgres.NewStore(pool, settings); store != nil || err == nil {
			t.Errorf("without %s bound: (%v, %v)", name, store, err)
		}
	}
}

// collect sums each recorded point by metric name, and by name plus pool or state attribute.
func collect(t *testing.T, reader *sdkmetric.ManualReader) map[string]float64 {
	t.Helper()
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &metrics); err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			switch data := recorded.Data.(type) {
			case metricdata.Sum[int64]:
				for _, point := range data.DataPoints {
					got[recorded.Name] += float64(point.Value)
					keys := []string{}
					for _, attr := range point.Attributes.ToSlice() {
						if attr.Key == "db.client.connection.state" {
							keys = append(keys, attr.Value.AsString())
						} else if attr.Key == "db.client.connection.pool.name" &&
							recorded.Name == "db.client.connection.max" {
							keys = append(keys, attr.Value.AsString())
						}
					}
					sort.Strings(keys)
					for _, key := range keys {
						got[recorded.Name+" "+key] += float64(point.Value)
					}
				}
			case metricdata.Histogram[float64]:
				for _, point := range data.DataPoints {
					got[recorded.Name] += float64(point.Count)
				}
			}
		}
	}
	return got
}
