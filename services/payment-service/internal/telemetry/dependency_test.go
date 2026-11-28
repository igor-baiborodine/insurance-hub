package telemetry

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestDependencyObserver_RecordsLatestBoundedReadiness(t *testing.T) {
	// given
	const marker = "private-dependency-marker"
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	observer, err := NewDependencyObserver(provider)
	if err != nil {
		t.Fatal(err)
	}

	// when
	observer.Record(t.Context(), "database", nil)
	observer.Record(t.Context(), "object_store", nil)
	observer.Record(t.Context(), "database", errors.New(marker))
	observer.Record(t.Context(), marker, nil)

	// then
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &metrics); err != nil {
		t.Fatal(err)
	}
	got := dependencyReadiness(metrics)
	want := map[string]int64{"database": 0, "object_store": 1, "unknown": 1}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("dependency readiness = %v, want %v", got, want)
	}
	if strings.Contains(fmt.Sprint(metrics), marker) {
		t.Errorf("private marker escaped into metrics: %v", metrics)
	}
}

func TestNewDependencyObserver_RequiresMeterProvider(t *testing.T) {
	if observer, err := NewDependencyObserver(nil); observer != nil || err == nil {
		t.Fatalf("NewDependencyObserver() = (%v, %v)", observer, err)
	}
}

func dependencyReadiness(metrics metricdata.ResourceMetrics) map[string]int64 {
	readiness := map[string]int64{}
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			gauge, ok := recorded.Data.(metricdata.Gauge[int64])
			if recorded.Name != "insurance_hub.payment.dependency.ready" || !ok {
				continue
			}
			for _, point := range gauge.DataPoints {
				dependency, _ := point.Attributes.Value(
					"insurance_hub.payment.dependency",
				)
				readiness[dependency.AsString()] = point.Value
			}
		}
	}
	return readiness
}
