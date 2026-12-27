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
)

const (
	DependencyPostgreSQL  = "postgresql"
	DependencyObjectStore = "object_store"
)

// DependencyObserver records the latest readiness result of each required dependency so an
// operator can tell which boundary withdrew readiness, and the bounded outcome of each
// PostgreSQL and MinIO call, without account, statement or error details.
type DependencyObserver struct {
	logger   *slog.Logger
	tracer   trace.Tracer
	ready    metric.Int64Gauge
	calls    metric.Int64Counter
	duration metric.Float64Histogram
	now      func() time.Time
}

// NewDependencyObserver constructs the Payment dependency signal owner.
func NewDependencyObserver(
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	tracerProvider trace.TracerProvider,
) (*DependencyObserver, error) {
	return newDependencyObserver(logger, meterProvider, tracerProvider, time.Now)
}

func newDependencyObserver(
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	tracerProvider trace.TracerProvider,
	now func() time.Time,
) (*DependencyObserver, error) {
	if logger == nil || meterProvider == nil || tracerProvider == nil || now == nil {
		return nil, errors.New(
			"create Payment dependency observer: logger, meter provider and tracer provider " +
				"are required",
		)
	}
	meter := meterProvider.Meter("insurance-hub/service")
	ready, err := meter.Int64Gauge(
		"insurance_hub.payment.dependency.ready",
		metric.WithUnit("{dependency}"),
	)
	if err != nil {
		return nil, errors.New("create Payment dependency readiness gauge")
	}
	calls, err := meter.Int64Counter(
		"insurance_hub.payment.dependencies",
		metric.WithUnit("{request}"),
	)
	if err != nil {
		return nil, errors.New("create Payment dependency counter")
	}
	duration, err := meter.Float64Histogram(
		"insurance_hub.payment.dependency.duration",
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, errors.New("create Payment dependency duration")
	}
	return &DependencyObserver{
		logger: logger, tracer: tracerProvider.Tracer("insurance-hub/service"),
		ready: ready, calls: calls, duration: duration, now: now,
	}, nil
}

// Record stores 1 when the dependency check passed and 0 otherwise, without error details.
func (observer *DependencyObserver) Record(
	ctx context.Context,
	dependency string,
	err error,
) {
	value := int64(1)
	if err != nil {
		value = 0
	}
	observer.ready.Record(ctx, value, metric.WithAttributes(
		attribute.String(
			"insurance_hub.payment.dependency",
			boundedReadinessDependency(dependency),
		),
	))
}

// Start opens a client span for one dependency call. The returned function records the
// outcome the caller classified, once, when the call has finished.
func (observer *DependencyObserver) Start(
	ctx context.Context,
	dependency string,
	operation string,
) (context.Context, func(context.Context, string)) {
	dependency = boundedCallDependency(dependency)
	operation = boundedCallOperation(dependency, operation)
	ctx, span := observer.tracer.Start(
		ctx,
		dependency+" "+operation,
		trace.WithSpanKind(trace.SpanKindClient),
	)
	started := observer.now()
	return ctx, func(ctx context.Context, outcome string) {
		outcome = boundedCallOutcome(outcome)
		elapsed := observer.now().Sub(started)
		attrs := []attribute.KeyValue{
			attribute.String("insurance_hub.payment.dependency", dependency),
			attribute.String("insurance_hub.payment.operation", operation),
			attribute.String("insurance_hub.payment.outcome", outcome),
		}
		level := slog.LevelInfo
		switch outcome {
		case "cancelled", "deadline_exceeded":
			level = slog.LevelWarn
		case "error", "unknown":
			level = slog.LevelError
		}
		span.SetAttributes(attrs...)
		if level != slog.LevelInfo {
			span.SetAttributes(attribute.String("error.type", outcome))
			span.SetStatus(codes.Error, "")
		}
		span.End()
		options := metric.WithAttributes(attrs...)
		observer.calls.Add(ctx, 1, options)
		observer.duration.Record(ctx, elapsed.Seconds(), options)
		observer.logger.LogAttrs(
			ctx, level, "dependency completed",
			slog.String("dependency", dependency),
			slog.String("operation", operation),
			slog.String("outcome", outcome),
			slog.Float64("duration_ms", float64(elapsed)/float64(time.Millisecond)),
		)
	}
}

func boundedCallOutcome(outcome string) string {
	switch outcome {
	case "success", "cancelled", "deadline_exceeded", "error":
		return outcome
	default:
		return "unknown"
	}
}

func boundedReadinessDependency(dependency string) string {
	switch dependency {
	case "gateway", DependencyPostgreSQL, DependencyObjectStore, "registration", "statement":
		return dependency
	default:
		return "unknown"
	}
}

func boundedCallDependency(dependency string) string {
	switch dependency {
	case DependencyPostgreSQL, DependencyObjectStore:
		return dependency
	default:
		return "unknown"
	}
}

// boundedCallOperation accepts only the operations the named dependency performs.
func boundedCallOperation(dependency, operation string) string {
	switch dependency {
	case DependencyPostgreSQL:
		switch operation {
		case "list_accounts",
			"read_account_balance",
			"store_registration",
			"store_statement",
			"resume_statement",
			"list_posted_statements",
			"archive_statement":
			return operation
		}
	case DependencyObjectStore:
		switch operation {
		case "list_statements", "read_statement", "read_processed_statement",
			"archive_statement":
			return operation
		}
	}
	return "unknown"
}
