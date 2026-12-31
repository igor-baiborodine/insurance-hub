package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestRequestObserver_UsesScaffoldSignalsAndBoundedAttributes(t *testing.T) {
	// given
	metricReader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(metricReader),
		sdkmetric.WithView(metricViews()...),
	)
	spanRecorder := tracetest.NewSpanRecorder()
	traceProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spanRecorder))
	t.Cleanup(func() {
		_ = meterProvider.Shutdown(context.Background())
		_ = traceProvider.Shutdown(context.Background())
	})
	var logs bytes.Buffer
	observer, err := NewRequestObserver(
		slog.New(slog.NewJSONHandler(&logs, nil)),
		meterProvider,
	)
	if err != nil {
		t.Fatal(err)
	}
	tracer := traceProvider.Tracer("test")
	httpCtx, httpSpan := tracer.Start(context.Background(), "POST /v1/example/echo")
	unmatchedCtx, unmatchedSpan := tracer.Start(context.Background(), "unmatched")
	rpcCtx, rpcSpan := tracer.Start(context.Background(), "Echo")

	// when
	observer.StartHTTP(httpCtx, "POST /v1/example/echo").FinishHTTP(httpCtx, 503)
	observer.StartHTTP(unmatchedCtx, "unmatched").FinishHTTP(unmatchedCtx, 404)
	observer.StartGRPC(rpcCtx).Finish(rpcCtx, "UNAVAILABLE")
	httpSpan.End()
	unmatchedSpan.End()
	rpcSpan.End()
	var collected metricdata.ResourceMetrics
	collectErr := metricReader.Collect(context.Background(), &collected)

	// then
	if collectErr != nil {
		t.Fatal(collectErr)
	}
	wantKeys := map[string]bool{
		"http.response.status_code|insurance_hub.scaffold.operation|" +
			"insurance_hub.scaffold.outcome|insurance_hub.scaffold.transport": true,
		"insurance_hub.scaffold.operation|insurance_hub.scaffold.outcome|" +
			"insurance_hub.scaffold.transport|rpc.response.status_code": true,
	}
	wantBounds := []float64{
		0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10,
	}
	units := map[string]string{}
	for _, scope := range collected.ScopeMetrics {
		if scope.Scope.Name != "insurance-hub/service" {
			t.Errorf(
				"request metric scope = %q, want insurance-hub/service",
				scope.Scope.Name,
			)
		}
		for _, measurement := range scope.Metrics {
			units[measurement.Name] = measurement.Unit
			var sets []attribute.Set
			switch data := measurement.Data.(type) {
			case metricdata.Sum[int64]:
				for _, point := range data.DataPoints {
					sets = append(sets, point.Attributes)
				}
			case metricdata.Histogram[float64]:
				for _, point := range data.DataPoints {
					sets = append(sets, point.Attributes)
					if !slices.Equal(point.Bounds, wantBounds) {
						t.Errorf(
							"%s bounds = %v",
							measurement.Name,
							point.Bounds,
						)
					}
				}
			}
			if len(sets) != 3 {
				t.Errorf("%s points = %d, want 3", measurement.Name, len(sets))
			}
			for _, set := range sets {
				if !wantKeys[attributeKeys(set)] {
					t.Errorf(
						"%s attributes = %v",
						measurement.Name,
						set.ToSlice(),
					)
				}
			}
		}
	}
	if len(units) != 2 || units["insurance_hub.scaffold.requests"] != "{request}" ||
		units["insurance_hub.scaffold.request.duration"] != "s" {
		t.Errorf("request instruments and units = %v", units)
	}
	routes := map[string]string{}
	for _, span := range spanRecorder.Ended() {
		set := attribute.NewSet(span.Attributes()...)
		route, _ := set.Value("http.route")
		operation, _ := set.Value("insurance_hub.scaffold.operation")
		routes[span.Name()] = route.AsString() + "|" + operation.AsString()
		if _, ok := set.Value("insurance_hub.scaffold.route"); ok {
			t.Errorf("%s carries the service route attribute", span.Name())
		}
	}
	if routes["POST /v1/example/echo"] != "/v1/example/echo|echo" ||
		routes["unmatched"] != "|unknown" || routes["Echo"] != "|echo" {
		t.Errorf("span route and operation = %v", routes)
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("completion logs = %q", logs.String())
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if first["operation"] != "echo" || first["transport"] != "http" ||
		first["outcome"] != "internal_error" || first["http_status_code"] != float64(503) {
		t.Errorf("HTTP completion = %v", first)
	}
	if _, ok := first["route"]; ok {
		t.Errorf("HTTP completion carries the route: %v", first)
	}
}

func attributeKeys(set attribute.Set) string {
	keys := make([]string, 0, set.Len())
	for _, attr := range set.ToSlice() {
		keys = append(keys, string(attr.Key))
	}
	sort.Strings(keys)
	return strings.Join(keys, "|")
}
