// Package service owns construction, startup, serving, and bounded shutdown.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	grpcgo "google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/igor-baiborodine/insurance-hub/libs/servicekit/health"
	"github.com/igor-baiborodine/insurance-hub/libs/servicekit/lifecycle"
	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"

	pricingv1 "github.com/igor-baiborodine/insurance-hub/services/pricing-service/gen/pricing/v1"
	"github.com/igor-baiborodine/insurance-hub/services/pricing-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/pricing-service/internal/config"
	"github.com/igor-baiborodine/insurance-hub/services/pricing-service/internal/gateway"
	transport "github.com/igor-baiborodine/insurance-hub/services/pricing-service/internal/grpc"
	"github.com/igor-baiborodine/insurance-hub/services/pricing-service/internal/postgres"
	"github.com/igor-baiborodine/insurance-hub/services/pricing-service/internal/telemetry"
)

const gatewayConnectionIdleTimeout time.Duration = 0

// Run starts the configured service and blocks until cancellation or an unexpected serving error.
func Run(ctx context.Context, settings config.Config, logger *slog.Logger) error {
	return run(ctx, settings, logger, productionDependencies())
}

type telemetryProvider interface {
	MeterProvider() metric.MeterProvider
	TracerProvider() trace.TracerProvider
	HTTPPropagator() propagation.TextMapPropagator
	GRPCPropagator() propagation.TextMapPropagator
	Shutdown(context.Context) error
}

type grpcServer interface {
	Serve(net.Listener) error
	GracefulStop()
	Stop()
}

type httpServer interface {
	Serve(net.Listener) error
	Shutdown(context.Context) error
	Close() error
}

type gatewayConnection interface {
	grpcgo.ClientConnInterface
	Connect()
	GetState() connectivity.State
	WaitForStateChange(context.Context, connectivity.State) bool
	Close() error
}

type dependencies struct {
	openPool        func(context.Context, config.Database) (*pgxpool.Pool, error)
	checkDatabase   func(context.Context, *pgxpool.Pool, time.Duration, time.Duration) error
	newPoolObserver func(*pgxpool.Pool, metric.MeterProvider) (*kittelemetry.PoolObserver, error)
	newReader       func(*pgxpool.Pool, time.Duration, time.Duration, postgres.CallObserver, *kittelemetry.PoolObserver) (application.TariffReader, error)
	listen          func(string, string) (net.Listener, error)
	newTelemetry    func(context.Context, string, config.Telemetry) (telemetryProvider, error)
	newGRPCServer   func(*slog.Logger, trace.TracerProvider, propagation.TextMapPropagator, transport.Settings, transport.CalculatePrice) (grpcServer, error)
	newConnection   func(string, telemetryProvider, config.Config) (gatewayConnection, error)
	newGateway      func(pricingv1.PricingServiceClient, gateway.Settings) (http.Handler, error)
	newUnavailable  func(gateway.Settings) (http.Handler, error)
	newBusiness     func(http.Handler, config.Config) httpServer
	newManagement   func(*health.State) httpServer
}

func productionDependencies() dependencies {
	return dependencies{
		openPool:      postgres.OpenPool,
		checkDatabase: postgres.CheckReadAccess,
		newPoolObserver: func(pool *pgxpool.Pool, meterProvider metric.MeterProvider) (*kittelemetry.PoolObserver, error) {
			return postgres.NewPoolObserver(pool, meterProvider)
		},
		newReader: func(pool *pgxpool.Pool, acquireTimeout, queryTimeout time.Duration, calls postgres.CallObserver, poolObserver *kittelemetry.PoolObserver) (application.TariffReader, error) {
			return postgres.NewReader(
				pool,
				acquireTimeout,
				queryTimeout,
				calls,
				poolObserver,
			)
		},
		listen: net.Listen,
		newTelemetry: func(ctx context.Context, name string, settings config.Telemetry) (telemetryProvider, error) {
			return telemetry.New(ctx, name, settings)
		},
		newGRPCServer: func(logger *slog.Logger, tracer trace.TracerProvider, propagator propagation.TextMapPropagator, settings transport.Settings, calculatePrice transport.CalculatePrice) (grpcServer, error) {
			return transport.NewServer(
				logger,
				tracer,
				propagator,
				settings,
				calculatePrice,
			)
		},
		newConnection:  newGatewayConnection,
		newGateway:     gateway.NewHandler,
		newUnavailable: gateway.NewUnavailableHandler,
		newBusiness: func(handler http.Handler, settings config.Config) httpServer {
			return &http.Server{
				Handler:           handler,
				ReadHeaderTimeout: settings.ReadHeaderTimeout,
				ReadTimeout:       settings.ReadTimeout,
				WriteTimeout:      settings.WriteTimeout,
				IdleTimeout:       settings.IdleTimeout,
				MaxHeaderBytes:    settings.HTTPMaxHeaderBytes,
			}
		},
		newManagement: func(state *health.State) httpServer { return health.NewManagementServer(state) },
	}
}

func newGatewayConnection(
	target string,
	provider telemetryProvider,
	settings config.Config,
) (gatewayConnection, error) {
	connection, err := grpcgo.NewClient(
		target,
		grpcgo.WithTransportCredentials(insecure.NewCredentials()),
		grpcgo.WithStatsHandler(otelgrpc.NewClientHandler(
			otelgrpc.WithTracerProvider(provider.TracerProvider()),
			// The service's own request metrics are the serving contract.
			otelgrpc.WithMeterProvider(metricnoop.NewMeterProvider()),
			otelgrpc.WithPropagators(provider.GRPCPropagator()),
		)),
		grpcgo.WithUnaryInterceptor(gateway.ClearApplicationMetadata),
		grpcgo.WithIdleTimeout(gatewayConnectionIdleTimeout),
		grpcgo.WithDefaultCallOptions(
			grpcgo.MaxCallSendMsgSize(settings.MaxReceiveBytes),
			grpcgo.MaxCallRecvMsgSize(settings.MaxSendBytes),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("create gateway connection: %w", err)
	}
	return connection, nil
}

type runningService struct {
	pool               *pgxpool.Pool
	poolObserver       *kittelemetry.PoolObserver
	state              *health.State
	provider           telemetryProvider
	grpcServer         grpcServer
	grpcListener       net.Listener
	connection         gatewayConnection
	businessServer     httpServer
	businessListener   net.Listener
	managementServer   httpServer
	managementListener net.Listener
	tracker            *lifecycle.HandlerTracker
}

func run(
	ctx context.Context,
	settings config.Config,
	logger *slog.Logger,
	deps dependencies,
) error {
	if logger == nil {
		return errors.New("run service: logger is required")
	}
	if settings.ShutdownTimeout <= 0 || settings.ExporterTimeout <= 0 ||
		settings.ExporterTimeout >= settings.ShutdownTimeout {
		return errors.New("run service: shutdown budgets must be positive and reserved")
	}

	if settings.StartupTimeout <= 0 {
		return errors.New("run service: startup timeout must be positive")
	}
	if settings.Database.URL.Value() == "" && settings.Identity.Environment != "" &&
		settings.Identity.Environment != "development" {
		return errors.New(
			"PRICING_DATABASE_URL is required for the deployed Pricing reader",
		)
	}
	startupCtx, cancelStartup := context.WithTimeout(ctx, settings.StartupTimeout)
	defer cancelStartup()

	runtime := &runningService{}
	provider, err := deps.newTelemetry(startupCtx, settings.ServiceName, settings.Telemetry)
	if err != nil {
		return fmt.Errorf("run service: %w", err)
	}
	runtime.provider = provider
	fail := func(failure error) error {
		return errors.Join(
			failure,
			runtime.shutdown(settings.ShutdownTimeout, settings.ExporterTimeout),
		)
	}
	checkDatabase := func(ctx context.Context) error {
		if runtime.pool == nil {
			return nil
		}
		return deps.checkDatabase(
			ctx,
			runtime.pool,
			settings.Database.AcquireTimeout,
			settings.Database.QueryTimeout,
		)
	}
	if settings.Database.URL.Value() != "" {
		runtime.pool, err = deps.openPool(startupCtx, settings.Database)
		if err != nil {
			return fail(fmt.Errorf("run service: open Pricing database: %w", err))
		}
		if err := checkDatabase(startupCtx); err != nil {
			return fail(fmt.Errorf("run service: verify Pricing database: %w", err))
		}
		runtime.poolObserver, err = deps.newPoolObserver(
			runtime.pool,
			provider.MeterProvider(),
		)
		if err != nil {
			return fail(
				fmt.Errorf("run service: create database pool observer: %w", err),
			)
		}
	}
	dependencyObserver, err := telemetry.NewDependencyObserver(
		logger, provider.MeterProvider(), provider.TracerProvider(),
	)
	if err != nil {
		return fail(fmt.Errorf("run service: %w", err))
	}
	reader, err := deps.newReader(
		runtime.pool,
		settings.Database.AcquireTimeout,
		settings.Database.QueryTimeout,
		dependencyObserver,
		runtime.poolObserver,
	)
	if err != nil {
		return fail(fmt.Errorf("run service: initialize Pricing reader: %w", err))
	}
	calculatePrice, err := application.NewCalculatePrice(reader)
	if err != nil {
		return fail(fmt.Errorf("run service: initialize Pricing calculation: %w", err))
	}
	observer, err := telemetry.NewRequestObserver(logger, provider.MeterProvider())
	if err != nil {
		return fail(err)
	}
	runtime.grpcServer, err = deps.newGRPCServer(
		logger, provider.TracerProvider(), provider.GRPCPropagator(),
		transport.Settings{
			RequestTimeout:  settings.RequestTimeout,
			MaxReceiveBytes: settings.MaxReceiveBytes,
			MaxSendBytes:    settings.MaxSendBytes,
			Observer:        observer,
		}, calculatePrice.Execute,
	)
	if err != nil {
		return fail(fmt.Errorf("run service: initialize gRPC transport: %w", err))
	}
	if runtime.grpcListener, err = deps.listen(
		"tcp",
		settings.GRPCAddress.String(),
	); err != nil {
		return fail(fmt.Errorf("run service: listen for gRPC: %w", err))
	}
	if runtime.businessListener, err = deps.listen(
		"tcp",
		settings.HTTPAddress.String(),
	); err != nil {
		return fail(fmt.Errorf("run service: listen for business HTTP: %w", err))
	}
	if runtime.managementListener, err = deps.listen(
		"tcp",
		settings.HealthAddress.String(),
	); err != nil {
		return fail(fmt.Errorf("run service: listen for management HTTP: %w", err))
	}

	grpcResult := make(chan error, 1)
	go func() { grpcResult <- runtime.grpcServer.Serve(runtime.grpcListener) }()
	target, err := lifecycle.InternalDialTarget(runtime.grpcListener.Addr())
	if err != nil {
		return fail(fmt.Errorf("run service: derive gateway target: %w", err))
	}
	runtime.connection, err = deps.newConnection(target, provider, settings)
	if err != nil {
		return fail(fmt.Errorf("run service: %w", err))
	}
	readyContext, cancelReady := context.WithTimeout(startupCtx, settings.ProbeTimeout)
	err = lifecycle.WaitForConnection(readyContext, runtime.connection)
	if err == nil {
		err = checkDatabase(readyContext)
	}
	cancelReady()
	if err != nil {
		return fail(fmt.Errorf("run service: dependency not ready: %w", err))
	}
	// Each evaluated readiness dependency records its result so a withdrawal names the failing
	// boundary.
	state, err := health.NewState(settings.ProbeTimeout, func(ctx context.Context) error {
		var gatewayErr error
		if runtime.connection.GetState() != connectivity.Ready {
			gatewayErr = errors.New("gateway connection is not ready")
		}
		dependencyObserver.Record(ctx, telemetry.ReadinessGateway, gatewayErr)
		if gatewayErr != nil {
			return gatewayErr
		}
		if runtime.pool == nil {
			return nil
		}
		err := checkDatabase(ctx)
		dependencyObserver.Record(ctx, telemetry.DependencyPostgreSQL, err)
		return err
	})
	if err != nil {
		return fail(fmt.Errorf("run service: %w", err))
	}
	runtime.state = state
	gatewaySettings := gateway.Settings{
		RequestTimeout: settings.RequestTimeout,
		MaxBodyBytes:   settings.HTTPMaxBodyBytes,
		TracerProvider: provider.TracerProvider(),
		Propagator:     provider.HTTPPropagator(),
		Observer:       observer,
	}
	handler, err := deps.newGateway(
		pricingv1.NewPricingServiceClient(runtime.connection),
		gatewaySettings,
	)
	if err != nil {
		return fail(fmt.Errorf("run service: %w", err))
	}
	unavailable, err := deps.newUnavailable(gatewaySettings)
	if err != nil {
		return fail(fmt.Errorf("run service: %w", err))
	}
	runtime.tracker = lifecycle.NewHandlerTracker(handler, unavailable)
	runtime.businessServer = deps.newBusiness(runtime.tracker, settings)
	runtime.managementServer = deps.newManagement(state)
	businessResult := make(chan error, 1)
	managementResult := make(chan error, 1)
	go func() { businessResult <- runtime.businessServer.Serve(runtime.businessListener) }()
	go func() { managementResult <- runtime.managementServer.Serve(runtime.managementListener) }()
	select {
	case err := <-grpcResult:
		return fail(lifecycle.UnexpectedServeError("gRPC", err))
	case err := <-businessResult:
		return fail(lifecycle.UnexpectedServeError("business HTTP", err))
	case err := <-managementResult:
		return fail(lifecycle.UnexpectedServeError("management HTTP", err))
	default:
	}
	runtime.state.SetReady(true)
	logger.InfoContext(ctx, "service started",
		slog.String("grpc_address", runtime.grpcListener.Addr().String()),
		slog.String("http_address", runtime.businessListener.Addr().String()),
		slog.String("health_address", runtime.managementListener.Addr().String()),
	)

	var serveErr error
	select {
	case <-ctx.Done():
	case err := <-grpcResult:
		serveErr = lifecycle.UnexpectedServeError("gRPC", err)
	case err := <-businessResult:
		serveErr = lifecycle.UnexpectedServeError("business HTTP", err)
	case err := <-managementResult:
		serveErr = lifecycle.UnexpectedServeError("management HTTP", err)
	}
	return errors.Join(
		serveErr,
		runtime.shutdown(settings.ShutdownTimeout, settings.ExporterTimeout),
	)
}

func (runtime *runningService) shutdown(timeout, exporterTimeout time.Duration) error {
	if runtime.state != nil {
		runtime.state.SetReady(false)
	}
	started := time.Now()
	overall, cancelOverall := context.WithDeadline(context.Background(), started.Add(timeout))
	defer cancelOverall()
	graceful, cancelGraceful := context.WithDeadline(
		overall,
		started.Add(timeout-exporterTimeout),
	)
	defer cancelGraceful()
	var shutdownErrors []error

	if runtime.tracker != nil {
		runtime.tracker.BeginDrain()
	}
	if runtime.businessServer != nil {
		if err := lifecycle.ShutdownHTTP(
			graceful,
			"business HTTP",
			runtime.businessServer,
		); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if runtime.tracker != nil && !runtime.tracker.Wait(graceful) {
		shutdownErrors = append(
			shutdownErrors,
			fmt.Errorf("drain business HTTP handlers: %w", graceful.Err()),
		)
	}
	if runtime.connection != nil {
		if err := runtime.connection.Close(); err != nil {
			shutdownErrors = append(
				shutdownErrors,
				fmt.Errorf("close gateway connection: %w", err),
			)
		}
	}
	if runtime.grpcServer != nil {
		if err := lifecycle.StopGRPC(graceful, overall, runtime.grpcServer); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	for _, item := range []struct {
		name string
		item net.Listener
	}{{"business HTTP", runtime.businessListener}, {"gRPC", runtime.grpcListener}} {
		if item.item != nil {
			if err := lifecycle.CloseListener(
				"close "+item.name+" listener",
				item.item,
			); err != nil {
				shutdownErrors = append(shutdownErrors, err)
			}
		}
	}
	if runtime.managementServer != nil {
		if err := lifecycle.ShutdownHTTP(
			graceful,
			"management HTTP",
			runtime.managementServer,
		); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if runtime.managementListener != nil {
		if err := lifecycle.CloseListener(
			"close management listener",
			runtime.managementListener,
		); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if runtime.poolObserver != nil {
		if err := runtime.poolObserver.Close(); err != nil {
			shutdownErrors = append(
				shutdownErrors,
				fmt.Errorf("close database pool observer: %w", err),
			)
		}
	}
	if runtime.pool != nil {
		runtime.pool.Close()
	}
	if runtime.provider != nil {
		if err := runtime.provider.Shutdown(overall); err != nil {
			shutdownErrors = append(
				shutdownErrors,
				fmt.Errorf("shutdown telemetry: %w", err),
			)
		}
	}
	return errors.Join(shutdownErrors...)
}

var _ grpcServer = (*grpcgo.Server)(nil)
