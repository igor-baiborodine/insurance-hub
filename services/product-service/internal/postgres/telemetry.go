package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
)

const poolName = "product-reader"

// CallObserver starts one observed PostgreSQL operation; the returned function records its
// outcome.
type CallObserver interface {
	Start(
		ctx context.Context,
		dependency string,
		operation string,
	) (context.Context, func(context.Context, string))
}

// PoolStatter reports the reader pool's connection counts.
type PoolStatter interface {
	Stat() *pgxpool.Stat
}

// NewPoolObserver registers the reader pool's connection gauges, acquisition waits and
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
