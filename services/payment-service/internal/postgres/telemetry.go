package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/application"
)

const poolName = "payment-writer"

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

// NewPoolObserver registers the writer pool's connection gauges, acquisition waits and
// acquisition timeouts.
func NewPoolObserver(
	pool PoolStatter,
	meterProvider metric.MeterProvider,
) (*kittelemetry.PoolObserver, error) {
	if pool == nil {
		return nil, errors.New("create PostgreSQL pool observer: pool is required")
	}
	return kittelemetry.NewPoolObserver(meterProvider, poolName, func() kittelemetry.PoolStats {
		if stat := pool.Stat(); stat != nil {
			return stat
		}
		return nil
	})
}

// callOutcome reports the database outcome of one operation. A result decided from the stored
// rows, such as a missing account or a conflicting replay, is a successful database operation.
func callOutcome(err error) string {
	switch {
	case errors.Is(err, application.ErrAccountNotFound),
		errors.Is(err, application.ErrRegistrationConflict),
		errors.Is(err, application.ErrStatementConflict):
		return kittelemetry.OutcomeSuccess
	default:
		return kittelemetry.ErrorOutcome(err)
	}
}
