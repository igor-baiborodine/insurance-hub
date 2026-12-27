package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/application"
)

const poolName = "payment-writer"

var poolAttributes = metric.WithAttributes(
	attribute.String("db.client.connection.pool.name", poolName),
)

// CallObserver starts one observed PostgreSQL operation; the returned function records its
// outcome.
type CallObserver interface {
	Start(
		ctx context.Context,
		dependency string,
		operation string,
	) (context.Context, func(context.Context, string))
}

// PoolStatter reports the writer pool's connection counts.
type PoolStatter interface {
	Stat() *pgxpool.Stat
}

// PoolObserver reports the writer pool's connections, acquisition waits and acquisition
// timeouts. The service owns its callback registration.
type PoolObserver struct {
	waitTime     metric.Float64Histogram
	timeouts     metric.Int64Counter
	registration metric.Registration
}

// NewPoolObserver registers the writer pool's connection gauges.
func NewPoolObserver(pool PoolStatter, meterProvider metric.MeterProvider) (*PoolObserver, error) {
	if pool == nil || meterProvider == nil {
		return nil, errors.New("create PostgreSQL pool observer: dependencies are required")
	}
	meter := meterProvider.Meter("insurance-hub/payment/postgres")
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
							poolName,
						),
						attribute.String(
							"db.client.connection.state",
							state,
						),
					),
				)
			}
			observer.ObserveInt64(maxCount, int64(stats.MaxConns()), poolAttributes)
			return nil
		},
		count,
		maxCount,
	)
	if err != nil {
		return nil, err
	}
	return &PoolObserver{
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

// recordAcquire records the wait for a transaction connection, and a timeout only when the
// acquisition bound expired while the caller still waited.
func (observer *PoolObserver) recordAcquire(
	ctx context.Context,
	acquireCtx context.Context,
	elapsed time.Duration,
	err error,
) {
	if observer == nil {
		return
	}
	observer.waitTime.Record(ctx, elapsed.Seconds(), poolAttributes)
	if err != nil && errors.Is(acquireCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		observer.timeouts.Add(ctx, 1, poolAttributes)
	}
}

// callOutcome reports the database outcome of one operation. A result decided from the stored
// rows, such as a missing account or a conflicting replay, is a successful database operation.
func callOutcome(err error) string {
	switch {
	case err == nil, errors.Is(err, application.ErrAccountNotFound),
		errors.Is(err, application.ErrRegistrationConflict),
		errors.Is(err, application.ErrStatementConflict):
		return "success"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	default:
		return "error"
	}
}
