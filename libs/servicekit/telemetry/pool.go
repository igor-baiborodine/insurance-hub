package telemetry

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// PoolStats reports a connection pool's counts. *pgxpool.Stat satisfies it.
type PoolStats interface {
	IdleConns() int32
	AcquiredConns() int32
	MaxConns() int32
}

// PoolObserver reports one database pool's connections, acquisition waits and acquisition
// timeouts under the db.client.connection.* names. The caller owns its callback registration
// and closes it with the pool.
type PoolObserver struct {
	attributes   metric.MeasurementOption
	waitTime     metric.Float64Histogram
	timeouts     metric.Int64Counter
	registration metric.Registration
}

// NewPoolObserver registers the connection gauges of the pool named poolName. stats is called
// on each collection, and a nil result skips that collection. A nil *pgxpool.Stat must be
// returned as an untyped nil, because a nil pointer inside the interface is not nil:
//
//	func() telemetry.PoolStats {
//		if stat := pool.Stat(); stat != nil {
//			return stat
//		}
//		return nil
//	}
func NewPoolObserver(
	meterProvider metric.MeterProvider,
	poolName string,
	stats func() PoolStats,
) (*PoolObserver, error) {
	if meterProvider == nil || poolName == "" || stats == nil {
		return nil, errors.New(
			"create pool observer: meter provider, pool name and stats are required",
		)
	}
	meter := meterProvider.Meter(ServiceScope)
	waitTime, err := meter.Float64Histogram(
		"db.client.connection.wait_time",
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, errors.New("create pool wait time histogram")
	}
	timeouts, err := meter.Int64Counter(
		"db.client.connection.timeouts",
		metric.WithUnit("{timeout}"),
	)
	if err != nil {
		return nil, errors.New("create pool timeout counter")
	}
	count, err := meter.Int64ObservableUpDownCounter(
		"db.client.connection.count",
		metric.WithUnit("{connection}"),
	)
	if err != nil {
		return nil, errors.New("create pool connection count")
	}
	maxCount, err := meter.Int64ObservableUpDownCounter(
		"db.client.connection.max",
		metric.WithUnit("{connection}"),
	)
	if err != nil {
		return nil, errors.New("create pool connection maximum")
	}
	pool := attribute.String("db.client.connection.pool.name", poolName)
	attributes := metric.WithAttributes(pool)
	idle := metric.WithAttributes(pool, attribute.String("db.client.connection.state", "idle"))
	used := metric.WithAttributes(pool, attribute.String("db.client.connection.state", "used"))
	registration, err := meter.RegisterCallback(
		func(_ context.Context, observer metric.Observer) error {
			current := stats()
			if current == nil {
				return nil
			}
			observer.ObserveInt64(count, int64(current.IdleConns()), idle)
			observer.ObserveInt64(count, int64(current.AcquiredConns()), used)
			observer.ObserveInt64(maxCount, int64(current.MaxConns()), attributes)
			return nil
		},
		count,
		maxCount,
	)
	if err != nil {
		return nil, errors.New("register pool connection callback")
	}
	return &PoolObserver{
		attributes:   attributes,
		waitTime:     waitTime,
		timeouts:     timeouts,
		registration: registration,
	}, nil
}

// RecordAcquire records the wait for a connection, and a timeout only when the acquisition
// deadline in acquireCtx expired while the caller's ctx was still live.
func (observer *PoolObserver) RecordAcquire(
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

// Close removes the connection gauge callback.
func (observer *PoolObserver) Close() error {
	if observer == nil {
		return nil
	}
	return observer.registration.Unregister()
}
