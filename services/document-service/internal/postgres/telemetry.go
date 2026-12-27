package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Pool names label the pool metrics of Document's two PostgreSQL pools.
const (
	ReaderPoolName = "document-reader"
	WriterPoolName = "document-writer"
)

// PoolStatter reports a pool's connection counts.
type PoolStatter interface {
	Stat() *pgxpool.Stat
}

// PoolObserver reports one pool's connections, acquisition waits and acquisition timeouts. The
// owner of the pool closes it.
type PoolObserver struct {
	attributes   metric.MeasurementOption
	waitTime     metric.Float64Histogram
	timeouts     metric.Int64Counter
	registration metric.Registration
}

// NewPoolObserver registers the named pool's connection gauges.
func NewPoolObserver(
	pool PoolStatter,
	meterProvider metric.MeterProvider,
	name string,
) (*PoolObserver, error) {
	if pool == nil || meterProvider == nil ||
		(name != ReaderPoolName && name != WriterPoolName) {
		return nil, errors.New("create PostgreSQL pool observer: dependencies are required")
	}
	meter := meterProvider.Meter("insurance-hub/document/postgres")
	waitTime, err := meter.Float64Histogram(
		"db.client.connection.wait_time",
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, err
	}
	timeouts, err := meter.Int64Counter(
		"db.client.connection.timeouts",
		metric.WithUnit("{timeout}"),
	)
	if err != nil {
		return nil, err
	}
	count, err := meter.Int64ObservableUpDownCounter(
		"db.client.connection.count",
		metric.WithUnit("{connection}"),
	)
	if err != nil {
		return nil, err
	}
	maxCount, err := meter.Int64ObservableUpDownCounter(
		"db.client.connection.max",
		metric.WithUnit("{connection}"),
	)
	if err != nil {
		return nil, err
	}
	attributes := metric.WithAttributes(
		attribute.String("db.client.connection.pool.name", name),
	)
	registration, err := meter.RegisterCallback(
		func(_ context.Context, observer metric.Observer) error {
			stats := pool.Stat()
			if stats == nil {
				return nil
			}
			for state, connections := range map[string]int32{
				"idle": stats.IdleConns(),
				"used": stats.AcquiredConns(),
			} {
				observer.ObserveInt64(
					count,
					int64(connections),
					metric.WithAttributes(
						attribute.String(
							"db.client.connection.pool.name",
							name,
						),
						attribute.String(
							"db.client.connection.state",
							state,
						),
					),
				)
			}
			observer.ObserveInt64(maxCount, int64(stats.MaxConns()), attributes)
			return nil
		},
		count,
		maxCount,
	)
	if err != nil {
		return nil, err
	}
	return &PoolObserver{
		attributes:   attributes,
		waitTime:     waitTime,
		timeouts:     timeouts,
		registration: registration,
	}, nil
}

// Close removes the connection gauge callback.
func (observer *PoolObserver) Close() error {
	if observer == nil {
		return nil
	}
	return observer.registration.Unregister()
}

// recordAcquire records the wait for a connection, and a timeout only when the acquisition bound
// expired while the caller still waited.
func (observer *PoolObserver) recordAcquire(
	ctx context.Context,
	acquireCtx context.Context,
	elapsed time.Duration,
	err error,
) {
	if observer == nil {
		return
	}
	observer.waitTime.Record(ctx, elapsed.Seconds(), observer.attributes)
	if err != nil && errors.Is(acquireCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		observer.timeouts.Add(ctx, 1, observer.attributes)
	}
}
