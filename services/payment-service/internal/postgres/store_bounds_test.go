package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/domain"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/postgres"
)

// saturatedPool never hands out a connection: every caller waits until its context ends, as it
// would on a pool whose connections are all in use.
type saturatedPool struct{ stat *pgxpool.Stat }

func (saturatedPool) BeginTx(ctx context.Context, _ pgx.TxOptions) (pgx.Tx, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (pool saturatedPool) Stat() *pgxpool.Stat { return pool.stat }

// stalledPool hands out a transaction whose statements wait until their context ends, as a slow
// query would.
type stalledPool struct{}

func (stalledPool) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return stalledTx{}, nil
}

type stalledTx struct{ pgx.Tx }

func (stalledTx) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	<-ctx.Done()
	return errorRow{err: ctx.Err()}
}

func (stalledTx) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	<-ctx.Done()
	return pgconn.CommandTag{}, ctx.Err()
}

func (stalledTx) Rollback(context.Context) error { return nil }

type errorRow struct{ err error }

func (row errorRow) Scan(...any) error { return row.err }

// failingPool reports a lost database connection on every transaction.
type failingPool struct{}

func (failingPool) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return nil, errors.New("connection reset")
}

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
		Calls: calls, Pool: poolObserver,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	registration := application.AccountRegistration{PolicyNumber: "SYN-POLICY-A"}
	started := time.Now()

	// when the account API and the registration consumer both need a connection
	_, readErr := store.ReadAccountBalance(ctx, "SYN-ACCOUNT-A", time.Now())
	registrationErr := store.StoreRegistration(ctx, registration)
	elapsed := time.Since(started)

	// then
	for name, err := range map[string]error{"read": readErr, "registration": registrationErr} {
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
	want := "[postgresql read_account_balance deadline_exceeded " +
		"postgresql store_registration deadline_exceeded]"
	if fmt.Sprint(calls.calls) != want {
		t.Errorf("observed calls = %v", calls.calls)
	}
	metrics := collect(t, reader)
	if metrics["db.client.connection.timeouts"] != 2 ||
		metrics["db.client.connection.wait_time"] != 2 {
		t.Errorf("pool signals = %v, want two waits and two timeouts", metrics)
	}
	if metrics["db.client.connection.max payment-writer"] != 3 ||
		metrics["db.client.connection.count idle"] != 0 {
		t.Errorf("pool gauges = %v", metrics)
	}
}

func TestStore_SlowStatementTimesOutWithinTheQueryBound(t *testing.T) {
	// given
	calls := &recordingCalls{}
	store, err := postgres.NewStore(stalledPool{}, postgres.StoreSettings{
		AcquireTimeout: time.Second, QueryTimeout: 50 * time.Millisecond, Calls: calls,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	started := time.Now()

	// when the statement importer resumes a source
	_, err = store.ResumeStatement(ctx, domain.StatementSnapshot{SourceName: "synthetic"})
	elapsed := time.Since(started)

	// then
	if !errors.Is(err, context.DeadlineExceeded) || elapsed > time.Second {
		t.Fatalf("ResumeStatement() = %v after %s, want the query deadline", err, elapsed)
	}
	if fmt.Sprint(calls.calls) != "[postgresql resume_statement deadline_exceeded]" {
		t.Errorf("observed calls = %v", calls.calls)
	}
}

func TestStore_StatementPostingBudgetGrowsWithItsCredits(t *testing.T) {
	// given a 20ms query bound, and a 2ms allowance per credit
	store, err := postgres.NewStore(stalledPool{}, postgres.StoreSettings{
		AcquireTimeout: time.Second, QueryTimeout: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	post := func(credits int) (time.Duration, error) {
		statement := domain.BankStatement{
			Snapshot: domain.StatementSnapshot{SourceName: "synthetic"},
			Credits:  make([]domain.StatementCredit, credits),
		}
		started := time.Now()
		_, err := store.StoreStatement(t.Context(), statement, time.Now())
		return time.Since(started), err
	}

	// when the importer posts an empty and a 100-credit statement against a stalled database
	empty, emptyErr := post(0)
	large, largeErr := post(100)

	// then each stops at its own budget: 20ms, and 20ms plus 200ms
	if !errors.Is(emptyErr, context.DeadlineExceeded) || empty > 150*time.Millisecond {
		t.Errorf("empty statement = %v after %s, want the 20ms bound", emptyErr, empty)
	}
	if !errors.Is(largeErr, context.DeadlineExceeded) || large < 200*time.Millisecond ||
		large > time.Second {
		t.Errorf("100-credit statement = %v after %s, want about 220ms", largeErr, large)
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
	store, err := postgres.NewStore(pool, postgres.StoreSettings{
		AcquireTimeout: time.Second, QueryTimeout: time.Second, Pool: poolObserver,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	// when
	_, err = store.ListAccounts(ctx)

	// then
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the caller's deadline", err)
	}
	if metrics := collect(t, reader); metrics["db.client.connection.timeouts"] != 0 {
		t.Errorf("caller deadline counted as an acquisition timeout: %v", metrics)
	}
}

func TestStore_FailingDatabaseRecordsAnErrorOutcome(t *testing.T) {
	// given
	calls := &recordingCalls{}
	store, err := postgres.NewStore(failingPool{}, postgres.StoreSettings{
		AcquireTimeout: time.Second, QueryTimeout: time.Second, Calls: calls,
	})
	if err != nil {
		t.Fatal(err)
	}

	// when
	_, err = store.ListAccounts(t.Context())

	// then
	if err == nil {
		t.Fatal("ListAccounts() succeeded without a database")
	}
	if fmt.Sprint(calls.calls) != "[postgresql list_accounts error]" {
		t.Errorf("observed calls = %v", calls.calls)
	}
}

// unreachablePool is a real pool that never dials, so its Stat reports an idle writer pool.
func unreachablePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	configuration, err := pgxpool.ParseConfig(
		"postgres://go_payment_writer:synthetic@" + address + "/payment?sslmode=disable",
	)
	if err != nil {
		t.Fatal(err)
	}
	configuration.ConnConfig.ConnectTimeout = time.Second
	configuration.MaxConns = 3
	pool, err := pgxpool.NewWithConfig(t.Context(), configuration)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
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
