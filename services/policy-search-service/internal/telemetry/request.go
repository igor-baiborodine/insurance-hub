package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"

	servicelogger "github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/logger"
)

const policiesRouteTemplate = "/policies"

// RequestObserver records only the fixed policy-search operation and bounded outcomes.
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
		"insurance_hub.policy_search.requests",
		metric.WithUnit("{request}"),
	)
	if err != nil {
		return nil, errors.New("create request counter")
	}
	duration, err := meter.Float64Histogram(
		"insurance_hub.policy_search.request.duration",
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
}

func (observer *RequestObserver) StartGRPC(ctx context.Context) *Request {
	return &Request{
		observer: observer, started: time.Now(), span: trace.SpanFromContext(ctx),
		transport: "grpc", operation: OperationSearch,
	}
}

// StartHTTP begins a bounded HTTP transport observation inside the HTTP server span created by
// otelhttp. Only the selected Policy Search route names its path template as http.route.
func (observer *RequestObserver) StartHTTP(ctx context.Context, route string) *Request {
	span := trace.SpanFromContext(ctx)
	operation := "unknown"
	if route == "GET "+policiesRouteTemplate {
		operation = OperationSearch
		span.SetAttributes(attribute.String("http.route", policiesRouteTemplate))
	}
	return &Request{
		observer: observer, started: time.Now(), span: span,
		transport: "http", operation: operation,
	}
}

// Finish runs at the transport End event, including decoding and response-size failures.
func (request *Request) Finish(ctx context.Context, status string) {
	outcome := "internal_error"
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
		attribute.String("insurance_hub.policy_search.operation", request.operation),
		attribute.String("insurance_hub.policy_search.transport", request.transport),
		attribute.String("insurance_hub.policy_search.outcome", outcome),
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
	outcome, level := "internal_error", slog.LevelError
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
		attribute.String("insurance_hub.policy_search.operation", request.operation),
		attribute.String("insurance_hub.policy_search.transport", request.transport),
		attribute.String("insurance_hub.policy_search.outcome", outcome),
		attribute.Int("http.response.status_code", status),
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
		slog.Int("http_status_code", status),
		slog.Float64("duration_ms", float64(elapsed)/float64(time.Millisecond)),
	)
}
