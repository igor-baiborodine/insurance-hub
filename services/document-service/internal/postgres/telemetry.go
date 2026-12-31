package postgres

import (
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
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

// NewPoolObserver registers the named pool's connection gauges, acquisition waits and
// acquisition timeouts. The owner of the pool closes it.
func NewPoolObserver(
	pool PoolStatter,
	meterProvider metric.MeterProvider,
	name string,
) (*kittelemetry.PoolObserver, error) {
	if pool == nil || (name != ReaderPoolName && name != WriterPoolName) {
		return nil, errors.New(
			"create PostgreSQL pool observer: pool and known name are required",
		)
	}
	return kittelemetry.NewPoolObserver(meterProvider, name, func() kittelemetry.PoolStats {
		if stat := pool.Stat(); stat != nil {
			return stat
		}
		return nil
	})
}
