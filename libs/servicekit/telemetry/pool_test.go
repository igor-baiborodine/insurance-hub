package telemetry

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

type fixedPoolStats struct{ idle, acquired, maximum int32 }

func (stats fixedPoolStats) IdleConns() int32     { return stats.idle }
func (stats fixedPoolStats) AcquiredConns() int32 { return stats.acquired }
func (stats fixedPoolStats) MaxConns() int32      { return stats.maximum }

func TestPoolObserver_ReportsPoolStateUntilClosed(t *testing.T) {
	// given
	reader := sdkmetric.NewManualReader()
	observer, err := NewPoolObserver(
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		"test-reader",
		func() PoolStats { return fixedPoolStats{idle: 2, acquired: 3, maximum: 10} },
	)
	if err != nil {
		t.Fatal(err)
	}

	// when
	collected := collectMetrics(t, reader)

	// then
	got := map[string]string{}
	for _, recorded := range collected {
		if recorded.scope != "insurance-hub/service" {
			t.Errorf(
				"%s scope = %q, want insurance-hub/service",
				recorded.Name,
				recorded.scope,
			)
		}
		sum, ok := recorded.Data.(metricdata.Sum[int64])
		if !ok {
			continue
		}
		for _, point := range sum.DataPoints {
			pool, _ := point.Attributes.Value("db.client.connection.pool.name")
			state, _ := point.Attributes.Value("db.client.connection.state")
			key := recorded.Name + " " + recorded.Unit + " " + pool.AsString() + " " +
				state.AsString()
			got[key] = fmt.Sprint(point.Value)
		}
	}
	want := map[string]string{
		"db.client.connection.count {connection} test-reader idle": "2",
		"db.client.connection.count {connection} test-reader used": "3",
		"db.client.connection.max {connection} test-reader ":       "10",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("pool gauges =\n%v\nwant\n%v", got, want)
	}
	if err := observer.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	for _, recorded := range collectMetrics(t, reader) {
		if sum, ok := recorded.Data.(metricdata.Sum[int64]); ok && len(sum.DataPoints) > 0 {
			t.Errorf("%s still observed after close: %v", recorded.Name, sum.DataPoints)
		}
	}
}

func TestPoolObserver_NilStatsSkipsCollection(t *testing.T) {
	// given
	reader := sdkmetric.NewManualReader()
	observer, err := NewPoolObserver(
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		"test-reader",
		func() PoolStats { return nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observer.Close() })

	// when
	collected := collectMetrics(t, reader)

	// then
	for _, recorded := range collected {
		if sum, ok := recorded.Data.(metricdata.Sum[int64]); ok && len(sum.DataPoints) > 0 {
			t.Errorf(
				"%s observed without pool stats: %v",
				recorded.Name,
				sum.DataPoints,
			)
		}
	}
}

func TestPoolObserver_RecordAcquire_CountsOnlyAcquisitionBoundTimeouts(t *testing.T) {
	// given
	reader := sdkmetric.NewManualReader()
	observer, err := NewPoolObserver(
		sdkmetric.NewMeterProvider(
			sdkmetric.WithReader(reader),
			sdkmetric.WithView(PoolWaitTimeView()),
		),
		"test-writer",
		func() PoolStats { return fixedPoolStats{} },
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observer.Close() })
	live := context.Background()
	expired, cancelExpired := context.WithDeadline(live, time.Unix(0, 0))
	t.Cleanup(cancelExpired)
	cancelled, cancel := context.WithCancel(live)
	cancel()
	callerExpired, cancelCaller := context.WithDeadline(live, time.Unix(0, 0))
	t.Cleanup(cancelCaller)
	failure := errors.New("acquire failed")

	// when
	observer.RecordAcquire(live, live, 2*time.Millisecond, nil)
	observer.RecordAcquire(live, expired, 2*time.Millisecond, failure)
	observer.RecordAcquire(cancelled, cancelled, 2*time.Millisecond, failure)
	observer.RecordAcquire(callerExpired, callerExpired, 2*time.Millisecond, failure)
	observer.RecordAcquire(live, live, 2*time.Millisecond, failure)

	// then
	timeouts := collectMetric(t, reader, "db.client.connection.timeouts")
	points := timeouts.Data.(metricdata.Sum[int64]).DataPoints
	if timeouts.Unit != "{timeout}" || len(points) != 1 || points[0].Value != 1 {
		t.Errorf(
			"timeouts unit %q points %v, want {timeout} and one timeout",
			timeouts.Unit,
			points,
		)
	}
	wait := collectMetric(t, reader, "db.client.connection.wait_time")
	histogram := wait.Data.(metricdata.Histogram[float64]).DataPoints
	if wait.Unit != "s" || len(histogram) != 1 || histogram[0].Count != 5 {
		t.Fatalf("wait time unit %q points %v, want s and five waits", wait.Unit, histogram)
	}
	pool, _ := histogram[0].Attributes.Value("db.client.connection.pool.name")
	if pool.AsString() != "test-writer" {
		t.Errorf("wait time pool = %q, want test-writer", pool.AsString())
	}
}

func TestPoolObserver_NilObserverIsSafe(t *testing.T) {
	// given
	var observer *PoolObserver

	// when
	observer.RecordAcquire(context.Background(), context.Background(), time.Millisecond, nil)
	err := observer.Close()
	// then
	if err != nil {
		t.Errorf("close nil observer: %v", err)
	}
}

func TestNewPoolObserver_RejectsMissingArguments(t *testing.T) {
	stats := func() PoolStats { return fixedPoolStats{} }
	provider := metricnoop.NewMeterProvider()
	cases := []struct {
		name     string
		provider metric.MeterProvider
		pool     string
		stats    func() PoolStats
	}{
		{name: "missing meter provider", pool: "test-reader", stats: stats},
		{name: "missing pool name", provider: provider, stats: stats},
		{name: "missing stats", provider: provider, pool: "test-reader"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// when
			observer, err := NewPoolObserver(tc.provider, tc.pool, tc.stats)

			// then
			if err == nil || observer != nil {
				t.Errorf(
					"observer = %v, err = %v, want a constructor error",
					observer,
					err,
				)
			}
		})
	}
}
