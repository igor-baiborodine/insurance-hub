package telemetry

import (
	"context"
	"errors"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

// Instrumentation scopes shared by every service. ServiceScope names the service's own meters
// and tracers, including the pool and dependency observers; RuntimeScope is the value services
// pass as Options.RuntimeScope.
const (
	ServiceScope = "insurance-hub/service"
	RuntimeScope = "insurance-hub/service/runtime"
)

// Dependency call outcomes. Any other value is recorded as unknown.
const (
	OutcomeSuccess          = "success"
	OutcomeInvalidRequest   = "invalid_request"
	OutcomeCancelled        = "cancelled"
	OutcomeDeadlineExceeded = "deadline_exceeded"
	OutcomeError            = "error"
)

const unknownValue = "unknown"

var (
	latencyBuckets = []float64{
		0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10,
	}
	poolWaitBuckets = []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}
)

// LatencyView gives the named duration histogram the shared 5 ms to 10 s buckets used by
// request, dependency, event and handshake durations.
func LatencyView(name string) sdkmetric.View {
	return HistogramView(name, latencyBuckets)
}

// PoolWaitTimeView gives db.client.connection.wait_time its 1 ms to 10 s buckets.
func PoolWaitTimeView() sdkmetric.View {
	return HistogramView("db.client.connection.wait_time", poolWaitBuckets)
}

// ErrorOutcome classifies a finished call from its error without exposing error details.
func ErrorOutcome(err error) string {
	switch {
	case err == nil:
		return OutcomeSuccess
	case errors.Is(err, context.Canceled):
		return OutcomeCancelled
	case errors.Is(err, context.DeadlineExceeded):
		return OutcomeDeadlineExceeded
	default:
		return OutcomeError
	}
}
