package telemetry

import (
	"context"
	"errors"
	"fmt"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestHistogramViews_SharedBoundaries(t *testing.T) {
	cases := []struct {
		name   string
		view   sdkmetric.View
		metric string
		want   []float64
	}{
		{
			name:   "latency view",
			view:   LatencyView("test.request.duration"),
			metric: "test.request.duration",
			want: []float64{
				0.005,
				0.01,
				0.025,
				0.05,
				0.075,
				0.1,
				0.25,
				0.5,
				0.75,
				1,
				2.5,
				5,
				7.5,
				10,
			},
		},
		{
			name:   "pool wait time view",
			view:   PoolWaitTimeView(),
			metric: "db.client.connection.wait_time",
			want:   []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// given
			reader := sdkmetric.NewManualReader()
			provider := sdkmetric.NewMeterProvider(
				sdkmetric.WithReader(reader),
				sdkmetric.WithView(tc.view),
			)
			histogram, err := provider.Meter("test").Float64Histogram(tc.metric)
			if err != nil {
				t.Fatal(err)
			}

			// when
			histogram.Record(context.Background(), 0.02)

			// then
			recorded := collectMetric(t, reader, tc.metric)
			points := recorded.Data.(metricdata.Histogram[float64]).DataPoints
			if len(points) != 1 || fmt.Sprint(points[0].Bounds) != fmt.Sprint(tc.want) {
				t.Errorf("%s bounds = %v, want %v", tc.metric, points, tc.want)
			}
		})
	}
}

func TestErrorOutcome(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{name: "no error", want: "success"},
		{
			name: "wrapped cancellation",
			err:  fmt.Errorf("read: %w", context.Canceled),
			want: "cancelled",
		},
		{
			name: "wrapped deadline",
			err:  fmt.Errorf("read: %w", context.DeadlineExceeded),
			want: "deadline_exceeded",
		},
		{name: "other failure", err: errors.New("private failure detail"), want: "error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// when
			got := ErrorOutcome(tc.err)

			// then
			if got != tc.want {
				t.Errorf("ErrorOutcome(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

// collectMetric returns the named metric from one collection and fails when it is absent.
func collectMetric(
	t *testing.T,
	reader *sdkmetric.ManualReader,
	name string,
) metricdata.Metrics {
	t.Helper()
	for _, recorded := range collectMetrics(t, reader) {
		if recorded.Name == name {
			return recorded.Metrics
		}
	}
	t.Fatalf("metric %s was not collected", name)
	return metricdata.Metrics{}
}

// collectMetrics returns every metric of one collection with its scope name.
func collectMetrics(t *testing.T, reader *sdkmetric.ManualReader) []scopedMetric {
	t.Helper()
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &metrics); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	var collected []scopedMetric
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			collected = append(
				collected,
				scopedMetric{Metrics: recorded, scope: scope.Scope.Name},
			)
		}
	}
	return collected
}

type scopedMetric struct {
	metricdata.Metrics
	scope string
}
