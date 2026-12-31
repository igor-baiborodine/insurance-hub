package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	kitlogger "github.com/igor-baiborodine/insurance-hub/libs/servicekit/logger"
	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"

	"github.com/igor-baiborodine/insurance-hub/services/product-service/internal/application"
)

const (
	OperationList = "list"
	OperationGet  = "get"
	TransportHTTP = "http"
	TransportGRPC = "grpc"
)

type RequestObserver struct {
	logger   *slog.Logger
	requests metric.Int64Counter
	duration metric.Float64Histogram
}

func NewRequestObserver(
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
) (*RequestObserver, error) {
	if logger == nil || meterProvider == nil {
		return nil, errors.New("create Product request observer: dependencies are required")
	}
	meter := meterProvider.Meter(kittelemetry.ServiceScope)
	requests, err := meter.Int64Counter(
		"insurance_hub.product.requests",
		metric.WithUnit("{request}"),
	)
	if err != nil {
		return nil, errors.New("create Product request counter")
	}
	duration, err := meter.Float64Histogram(
		"insurance_hub.product.request.duration", metric.WithUnit("s"),
	)
	if err != nil {
		return nil, errors.New("create Product request duration")
	}
	return &RequestObserver{logger: logger, requests: requests, duration: duration}, nil
}

type requestKey struct{}

type Request struct {
	observer  *RequestObserver
	operation string
	transport string
	started   time.Time
	outcome   string
	span      trace.Span
}

// StartHTTP observes a selected Product route inside the HTTP server span created by otelhttp.
func (observer *RequestObserver) StartHTTP(
	request *http.Request,
	operation, route string,
) (*http.Request, *Request) {
	span := trace.SpanFromContext(request.Context())
	span.SetAttributes(attribute.String("http.route", route))
	state := &Request{
		observer: observer, operation: operation, transport: TransportHTTP,
		started: time.Now(), span: span,
	}
	return request.WithContext(context.WithValue(request.Context(), requestKey{}, state)), state
}

// StartGRPC uses the server span created by the pinned gRPC stats handler.
func (observer *RequestObserver) StartGRPC(
	ctx context.Context,
	operation string,
) (context.Context, *Request) {
	state := &Request{
		observer: observer, operation: operation, transport: TransportGRPC,
		started: time.Now(), span: trace.SpanFromContext(ctx),
	}
	return context.WithValue(ctx, requestKey{}, state), state
}

func (state *Request) SetError(err error) {
	state.outcome = Classify(err)
}

func MarkError(ctx context.Context, err error) {
	if state, ok := ctx.Value(requestKey{}).(*Request); ok {
		state.SetError(err)
	}
}

func (state *Request) Finish(ctx context.Context, statusKey, statusValue string) {
	outcome := state.outcome
	if outcome == "" {
		outcome = outcomeFromStatus(statusValue)
	}
	metricAttrs := []attribute.KeyValue{
		attribute.String("insurance_hub.product.operation", state.operation),
		attribute.String("insurance_hub.product.transport", state.transport),
		attribute.String("insurance_hub.product.outcome", outcome),
	}
	logAttrs := []any{
		slog.String("operation", state.operation),
		slog.String("transport", state.transport),
		slog.String("outcome", outcome),
		slog.Float64(
			"duration_ms",
			float64(time.Since(state.started))/float64(time.Millisecond),
		),
	}
	if statusValue != "" {
		if statusKey == "http.response.status_code" {
			code, _ := strconv.Atoi(statusValue)
			metricAttrs = append(metricAttrs, attribute.Int(statusKey, code))
			logAttrs = append(logAttrs, slog.Int(logStatusKey(statusKey), code))
		} else {
			metricAttrs = append(metricAttrs, attribute.String(statusKey, statusValue))
			logAttrs = append(
				logAttrs,
				slog.String(logStatusKey(statusKey), statusValue),
			)
		}
	}
	spanAttrs := append([]attribute.KeyValue(nil), metricAttrs...)
	if errorType := ErrorType(outcome); errorType != "" {
		spanAttrs = append(spanAttrs, attribute.String("error.type", errorType))
		logAttrs = append(logAttrs, slog.String("error_type", errorType))
		state.span.SetStatus(codes.Error, "")
	}
	state.span.SetAttributes(spanAttrs...)
	measurementOptions := metric.WithAttributes(metricAttrs...)
	state.observer.requests.Add(ctx, 1, measurementOptions)
	state.observer.duration.Record(ctx, time.Since(state.started).Seconds(), measurementOptions)
	level := slog.LevelError
	switch outcome {
	case kittelemetry.OutcomeSuccess, kittelemetry.OutcomeInvalidRequest:
		level = slog.LevelInfo
	case kittelemetry.OutcomeCancelled, kittelemetry.OutcomeDeadlineExceeded:
		level = slog.LevelWarn
	}
	kitlogger.LogRequired(
		ctx, state.observer.logger, level, "Product request completed", logAttrs...,
	)
}

func logStatusKey(key string) string {
	if key == "http.response.status_code" {
		return "http_status_code"
	}
	return "rpc_status_code"
}

// outcomeInternalError is the request outcome of every failure the caller did not cause.
const outcomeInternalError = "internal_error"

func outcomeFromStatus(status string) string {
	switch status {
	case "200", "OK":
		return kittelemetry.OutcomeSuccess
	case "400", "404", "405", "INVALID_ARGUMENT", "RESOURCE_EXHAUSTED", "NOT_FOUND",
		"ALREADY_EXISTS", "PERMISSION_DENIED", "FAILED_PRECONDITION", "ABORTED",
		"OUT_OF_RANGE", "UNIMPLEMENTED", "UNAUTHENTICATED":
		return kittelemetry.OutcomeInvalidRequest
	case "CANCELLED":
		return kittelemetry.OutcomeCancelled
	case "DEADLINE_EXCEEDED":
		return kittelemetry.OutcomeDeadlineExceeded
	default:
		return outcomeInternalError
	}
}

// Classify maps a request error to the shared request outcomes. A missing product is a caller
// error; storage and decoding failures are internal errors.
func Classify(err error) string {
	switch {
	case err == nil:
		return kittelemetry.OutcomeSuccess
	case errors.Is(err, context.Canceled):
		return kittelemetry.OutcomeCancelled
	case errors.Is(err, context.DeadlineExceeded):
		return kittelemetry.OutcomeDeadlineExceeded
	case errors.Is(err, application.ErrCodeRequired),
		errors.Is(err, application.ErrProductNotFound),
		status.Code(err) == grpccodes.NotFound:
		return kittelemetry.OutcomeInvalidRequest
	default:
		return outcomeInternalError
	}
}

// ErrorType names the failure of every outcome except success.
func ErrorType(outcome string) string {
	if outcome == kittelemetry.OutcomeSuccess {
		return ""
	}
	return outcome
}
