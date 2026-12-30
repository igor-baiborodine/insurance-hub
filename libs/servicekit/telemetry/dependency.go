package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

var (
	prefixPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)
	valuePattern  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// DependencySettings declares a service's dependency signal names and bounded values. Prefix,
// for example insurance_hub.product, names the metrics and attribute keys. Calls maps each
// dependency to its operations, and Readiness lists the dependencies whose readiness is
// recorded. Values outside these sets are recorded as unknown.
type DependencySettings struct {
	Prefix    string
	Calls     map[string][]string
	Readiness []string
}

// DependencyObserver records each dependency call as a client span, a counter, a duration and
// a completion log line, and the latest readiness result of each dependency, with bounded
// values only and no request data or error details.
type DependencyObserver struct {
	logger        *slog.Logger
	tracer        trace.Tracer
	ready         metric.Int64Gauge
	calls         metric.Int64Counter
	duration      metric.Float64Histogram
	dependencyKey string
	operationKey  string
	outcomeKey    string
	operations    map[string]map[string]bool
	readiness     map[string]bool
	now           func() time.Time
}

// NewDependencyObserver constructs the dependency signal owner from validated settings.
func NewDependencyObserver(
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	tracerProvider trace.TracerProvider,
	settings DependencySettings,
) (*DependencyObserver, error) {
	return newDependencyObserver(logger, meterProvider, tracerProvider, settings, time.Now)
}

func newDependencyObserver(
	logger *slog.Logger,
	meterProvider metric.MeterProvider,
	tracerProvider trace.TracerProvider,
	settings DependencySettings,
	now func() time.Time,
) (*DependencyObserver, error) {
	if logger == nil || meterProvider == nil || tracerProvider == nil || now == nil {
		return nil, errors.New(
			"create dependency observer: logger, meter provider and tracer provider are required",
		)
	}
	operations, readiness, err := boundedSets(settings)
	if err != nil {
		return nil, err
	}
	prefix := settings.Prefix
	meter := meterProvider.Meter(ServiceScope)
	ready, err := meter.Int64Gauge(prefix+".dependency.ready", metric.WithUnit("{dependency}"))
	if err != nil {
		return nil, errors.New("create dependency readiness gauge")
	}
	calls, err := meter.Int64Counter(prefix+".dependencies", metric.WithUnit("{request}"))
	if err != nil {
		return nil, errors.New("create dependency counter")
	}
	duration, err := meter.Float64Histogram(
		prefix+".dependency.duration",
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, errors.New("create dependency duration")
	}
	return &DependencyObserver{
		logger:        logger,
		tracer:        tracerProvider.Tracer(ServiceScope),
		ready:         ready,
		calls:         calls,
		duration:      duration,
		dependencyKey: prefix + ".dependency",
		operationKey:  prefix + ".operation",
		outcomeKey:    prefix + ".outcome",
		operations:    operations,
		readiness:     readiness,
		now:           now,
	}, nil
}

// Record stores 1 when the dependency check passed and 0 otherwise, without error details.
func (observer *DependencyObserver) Record(ctx context.Context, dependency string, err error) {
	if !observer.readiness[dependency] {
		dependency = unknownValue
	}
	value := int64(1)
	if err != nil {
		value = 0
	}
	observer.ready.Record(ctx, value, metric.WithAttributes(
		attribute.String(observer.dependencyKey, dependency),
	))
}

// Start opens the client span "<dependency> <operation>" for one call. The returned function
// records the outcome the caller classified, once, when the call has finished.
func (observer *DependencyObserver) Start(
	ctx context.Context,
	dependency string,
	operation string,
) (context.Context, func(context.Context, string)) {
	operations, ok := observer.operations[dependency]
	if !ok {
		dependency = unknownValue
	}
	if !operations[operation] {
		operation = unknownValue
	}
	ctx, span := observer.tracer.Start(
		ctx,
		dependency+" "+operation,
		trace.WithSpanKind(trace.SpanKindClient),
	)
	started := observer.now()
	return ctx, func(ctx context.Context, outcome string) {
		outcome = boundedOutcome(outcome)
		elapsed := observer.now().Sub(started)
		attrs := []attribute.KeyValue{
			attribute.String(observer.dependencyKey, dependency),
			attribute.String(observer.operationKey, operation),
			attribute.String(observer.outcomeKey, outcome),
		}
		level := outcomeLevel(outcome)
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

func boundedSets(
	settings DependencySettings,
) (map[string]map[string]bool, map[string]bool, error) {
	if !prefixPattern.MatchString(settings.Prefix) {
		return nil, nil, errors.New("create dependency observer: invalid prefix")
	}
	if len(settings.Calls) == 0 || len(settings.Readiness) == 0 {
		return nil, nil, errors.New(
			"create dependency observer: calls and readiness are required",
		)
	}
	operations := make(map[string]map[string]bool, len(settings.Calls))
	for dependency, names := range settings.Calls {
		if !valuePattern.MatchString(dependency) || len(names) == 0 {
			return nil, nil, errors.New(
				"create dependency observer: invalid call dependency",
			)
		}
		operations[dependency] = make(map[string]bool, len(names))
		for _, name := range names {
			if !valuePattern.MatchString(name) {
				return nil, nil, errors.New(
					"create dependency observer: invalid operation",
				)
			}
			operations[dependency][name] = true
		}
	}
	readiness := make(map[string]bool, len(settings.Readiness))
	for _, dependency := range settings.Readiness {
		if !valuePattern.MatchString(dependency) {
			return nil, nil, errors.New(
				"create dependency observer: invalid readiness dependency",
			)
		}
		readiness[dependency] = true
	}
	return operations, readiness, nil
}

func boundedOutcome(outcome string) string {
	switch outcome {
	case OutcomeSuccess, OutcomeInvalidRequest, OutcomeCancelled, OutcomeDeadlineExceeded,
		OutcomeError:
		return outcome
	default:
		return unknownValue
	}
}

func outcomeLevel(outcome string) slog.Level {
	switch outcome {
	case OutcomeSuccess, OutcomeInvalidRequest:
		return slog.LevelInfo
	case OutcomeCancelled, OutcomeDeadlineExceeded:
		return slog.LevelWarn
	default:
		return slog.LevelError
	}
}
