package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"

	servicelogger "github.com/igor-baiborodine/insurance-hub/services/policy-service/internal/logger"
)

// outcomeInternalError is the request outcome of every failure the caller did not cause.
const outcomeInternalError = "internal_error"

// RequestObserver records only fixed operations and bounded transport outcomes.
type RequestObserver struct {
	logger   *slog.Logger
	requests metric.Int64Counter
	duration metric.Float64Histogram
}

func NewRequestObserver(
	logger *slog.Logger,
	provider metric.MeterProvider,
) (*RequestObserver, error) {
	if logger == nil || provider == nil {
		return nil, errors.New(
			"create request observer: logger and meter provider are required",
		)
	}
	meter := provider.Meter(kittelemetry.ServiceScope)
	requests, err := meter.Int64Counter(
		"insurance_hub.policy.requests",
		metric.WithUnit("{request}"),
	)
	if err != nil {
		return nil, errors.New("create request counter")
	}
	duration, err := meter.Float64Histogram(
		"insurance_hub.policy.request.duration",
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, errors.New("create request duration")
	}
	return &RequestObserver{logger: logger, requests: requests, duration: duration}, nil
}

type Request struct {
	observer  *RequestObserver
	started   time.Time
	span      trace.Span
	transport string
	operation string
	route     string
}

// StartGRPC begins a gRPC transport observation for one of the service's fixed operations.
func (observer *RequestObserver) StartGRPC(ctx context.Context, operation string) *Request {
	return &Request{
		observer: observer, started: time.Now(), span: trace.SpanFromContext(ctx),
		transport: "grpc", operation: operation,
	}
}

// httpOperations names the operation of each fixed HTTP route.
var httpOperations = map[string]string{
	"POST /offers":                 "create_offer",
	"POST /policies":               "issue_policy",
	"GET /policies/{policyNumber}": "get_policy",
	"POST /policies/terminate":     "terminate_policy",
}

// StartHTTP begins a bounded HTTP transport observation after trace extraction.
func (observer *RequestObserver) StartHTTP(ctx context.Context, route string) *Request {
	operation, known := httpOperations[route]
	if !known {
		operation = "unknown"
	}
	return &Request{
		observer: observer, started: time.Now(), span: trace.SpanFromContext(ctx),
		transport: "http", operation: operation, route: route,
	}
}

// Finish runs at the transport End event, including decoding and response-size failures.
func (request *Request) Finish(ctx context.Context, status string) {
	outcome := outcomeInternalError
	level := slog.LevelError
	switch status {
	case "OK":
		outcome, level = kittelemetry.OutcomeSuccess, slog.LevelInfo
	case "INVALID_ARGUMENT", "RESOURCE_EXHAUSTED", "NOT_FOUND", "ALREADY_EXISTS",
		"PERMISSION_DENIED", "FAILED_PRECONDITION", "ABORTED", "OUT_OF_RANGE",
		"UNIMPLEMENTED", "UNAUTHENTICATED":
		outcome, level = kittelemetry.OutcomeInvalidRequest, slog.LevelInfo
	case "CANCELLED":
		outcome, level = kittelemetry.OutcomeCancelled, slog.LevelWarn
	case "DEADLINE_EXCEEDED":
		outcome, level = kittelemetry.OutcomeDeadlineExceeded, slog.LevelWarn
	case "UNKNOWN", "INTERNAL", "UNAVAILABLE", "DATA_LOSS":
		// Retain the final transport status independently of the bounded outcome.
	default:
		status = "UNKNOWN"
	}
	elapsed := time.Since(request.started)
	attrs := []attribute.KeyValue{
		attribute.String("insurance_hub.policy.operation", request.operation),
		attribute.String("insurance_hub.policy.transport", request.transport),
		attribute.String("insurance_hub.policy.outcome", outcome),
		attribute.String("rpc.response.status_code", status),
	}
	request.span.SetAttributes(attrs...)
	if outcome != kittelemetry.OutcomeSuccess {
		request.span.SetAttributes(attribute.String("error.type", outcome))
		request.span.SetStatus(codes.Error, "")
	}
	request.observer.requests.Add(ctx, 1, metric.WithAttributes(attrs...))
	request.observer.duration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(attrs...))
	servicelogger.LogCompletion(
		ctx,
		request.observer.logger,
		level,
		slog.String(
			"operation",
			request.operation,
		),
		slog.String("transport", request.transport),
		slog.String("outcome", outcome),
		slog.String("rpc_status_code", status),
		slog.Float64("duration_ms", float64(elapsed)/float64(time.Millisecond)),
	)
}

// FinishHTTP records a fixed protocol outcome without attaching request data.
func (request *Request) FinishHTTP(ctx context.Context, status int) {
	outcome, level := outcomeInternalError, slog.LevelError
	switch {
	case status >= 200 && status < 300:
		outcome, level = kittelemetry.OutcomeSuccess, slog.LevelInfo
	case status == 499:
		outcome, level = kittelemetry.OutcomeCancelled, slog.LevelWarn
	case status == 504:
		outcome, level = kittelemetry.OutcomeDeadlineExceeded, slog.LevelWarn
	case status >= 400 && status < 500:
		outcome, level = kittelemetry.OutcomeInvalidRequest, slog.LevelInfo
	}
	elapsed := time.Since(request.started)
	attrs := []attribute.KeyValue{
		attribute.String("insurance_hub.policy.operation", request.operation),
		attribute.String("insurance_hub.policy.transport", request.transport),
		attribute.String("insurance_hub.policy.outcome", outcome),
		attribute.Int("http.response.status_code", status),
	}
	request.span.SetAttributes(attrs...)
	// Only matched spans carry the fixed path template; metrics omit it to stay bounded.
	if _, path, found := strings.Cut(
		request.route,
		" ",
	); found &&
		request.operation != "unknown" {
		request.span.SetAttributes(attribute.String("http.route", path))
	}
	if outcome != kittelemetry.OutcomeSuccess {
		request.span.SetAttributes(attribute.String("error.type", outcome))
		request.span.SetStatus(codes.Error, "")
	}
	request.observer.requests.Add(ctx, 1, metric.WithAttributes(attrs...))
	request.observer.duration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(attrs...))
	servicelogger.LogCompletion(
		ctx,
		request.observer.logger,
		level,
		slog.String(
			"operation",
			request.operation,
		),
		slog.String("transport", request.transport),
		slog.String("route", request.route),
		slog.String("outcome", outcome),
		slog.Int("http_status_code", status),
		slog.Float64("duration_ms", float64(elapsed)/float64(time.Millisecond)),
	)
}
