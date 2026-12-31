// Command observabilityprobe emits Payment-owned signals into a caller-owned collector.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/igor-baiborodine/insurance-hub/libs/servicekit/logger"
	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/config"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/importer"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/telemetry"
)

func main() {
	traceIDValue := flag.String("trace-id", "", "32-character lowercase trace ID")
	flag.Parse()
	if err := run(*traceIDValue); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(traceIDValue string) error {
	traceID, err := trace.TraceIDFromHex(traceIDValue)
	if err != nil {
		return errors.New("parse probe trace ID")
	}
	settings, err := config.Load()
	if err != nil {
		return fmt.Errorf("load probe configuration: %w", err)
	}
	log := logger.NewIdentity(os.Stdout, settings.Identity, slog.LevelInfo)
	provider, err := telemetry.New(
		context.Background(),
		settings.ServiceName,
		settings.Telemetry,
	)
	if err != nil {
		return fmt.Errorf("initialize probe telemetry: %w", err)
	}
	shutdown := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), settings.ExporterTimeout)
		defer cancel()
		return provider.Shutdown(ctx)
	}

	requestObserver, err := telemetry.NewRequestObserver(log, provider.MeterProvider())
	if err != nil {
		return errors.Join(err, shutdown())
	}
	dependencyObserver, err := telemetry.NewDependencyObserver(
		log, provider.MeterProvider(), provider.TracerProvider(),
	)
	if err != nil {
		return errors.Join(err, shutdown())
	}
	eventObserver, err := telemetry.NewEventObserver(
		log, provider.MeterProvider(), provider.TracerProvider(), true,
	)
	if err != nil {
		return errors.Join(err, shutdown())
	}
	statementObserver, err := telemetry.NewStatementObserver(
		log, provider.MeterProvider(), provider.TracerProvider(), true,
	)
	if err != nil {
		return errors.Join(err, shutdown())
	}

	spanContext := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     trace.SpanID{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef},
		TraceFlags: trace.FlagsSampled,
		Remote:     true,
	})
	ctx := trace.ContextWithRemoteSpanContext(context.Background(), spanContext)
	tracer := provider.TracerProvider().Tracer("insurance-hub/observabilityprobe")

	httpContext, httpSpan := tracer.Start(
		ctx,
		"GET /payment/accounts",
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(
			attribute.String("http.request.method", "GET"),
			attribute.String("http.route", "/payment/accounts"),
		),
	)
	httpRequest := requestObserver.StartHTTP(httpContext, "GET /payment/accounts")
	clientContext, clientSpan := tracer.Start(
		httpContext,
		"payment.v1.PaymentService/ListAccounts",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("rpc.system.name", "grpc"),
			attribute.String("rpc.method", "ListAccounts"),
		),
	)
	serverContext, serverSpan := tracer.Start(
		clientContext,
		"payment.v1.PaymentService/ListAccounts",
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(
			attribute.String("rpc.system.name", "grpc"),
			attribute.String("rpc.method", "ListAccounts"),
		),
	)
	grpcRequest := requestObserver.StartGRPC(serverContext, "list_accounts")
	databaseContext, finishDatabase := dependencyObserver.Start(
		serverContext, telemetry.DependencyPostgreSQL, telemetry.OperationListAccounts,
	)
	finishDatabase(databaseContext, kittelemetry.OutcomeSuccess)
	grpcRequest.Finish(serverContext, "OK")
	serverSpan.End()
	clientSpan.End()
	httpRequest.FinishHTTP(httpContext, 200)
	httpSpan.End()

	for _, dependency := range []string{
		telemetry.ReadinessGateway, telemetry.DependencyPostgreSQL, telemetry.DependencyObjectStore,
		telemetry.ReadinessRegistration, telemetry.ReadinessStatement,
	} {
		dependencyObserver.Record(ctx, dependency, nil)
	}
	eventContext, finishEvent := eventObserver.Start(ctx)
	finishEvent(eventContext, "success", nil)
	for _, outcome := range []importer.Outcome{
		importer.OutcomeReview,
		importer.OutcomePostedAwaitingArchive,
	} {
		statementContext, finishStatement := statementObserver.Start(ctx)
		finishStatement(statementContext, outcome, nil)
	}
	objectContext, finishObject := dependencyObserver.Start(
		ctx, telemetry.DependencyObjectStore, telemetry.OperationReadStatement,
	)
	finishObject(objectContext, kittelemetry.OutcomeSuccess)

	flushContext, cancel := context.WithTimeout(context.Background(), settings.ExporterTimeout)
	defer cancel()
	return errors.Join(provider.ForceFlush(flushContext), shutdown())
}
