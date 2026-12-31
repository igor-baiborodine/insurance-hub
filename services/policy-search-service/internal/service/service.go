// Package service owns construction, startup, serving, and bounded shutdown.
package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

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

	policysearchv1 "github.com/igor-baiborodine/insurance-hub/services/policy-search-service/gen/policysearch/v1"
	"github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/config"
	"github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/gateway"
	transport "github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/grpc"
	policykafka "github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/kafka"
	"github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/telemetry"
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

type eventWorker interface {
	Connect() error
	Check(context.Context) error
	Run(context.Context) error
	Shutdown(context.Context) error
}

// readinessWorker names an event worker in the readiness telemetry.
type readinessWorker struct {
	eventWorker
	readiness string
}

type dependencies struct {
	listen         func(string, string) (net.Listener, error)
	newTelemetry   func(context.Context, string, config.Telemetry) (telemetryProvider, error)
	newQuery       func(config.Elasticsearch, *kittelemetry.DependencyObserver) (queryRuntime, error)
	newProjection  func(config.Elasticsearch, *kittelemetry.DependencyObserver) (projectionRuntime, error)
	newWorker      func(policykafka.Settings, policykafka.ProjectPolicy, *slog.Logger) (eventWorker, error)
	preflight      func(context.Context, policykafka.Settings, []string) error
	newGRPCServer  func(*slog.Logger, trace.TracerProvider, propagation.TextMapPropagator, transport.Settings, transport.SearchPolicies) (grpcServer, error)
	newConnection  func(string, telemetryProvider, config.Config) (gatewayConnection, error)
	newGateway     func(policysearchv1.PolicySearchServiceClient, gateway.Settings) (http.Handler, error)
	newUnavailable func(gateway.Settings) (http.Handler, error)
	newBusiness    func(http.Handler, config.Config) httpServer
	newManagement  func(*health.State) httpServer
}

func productionDependencies() dependencies {
	return dependencies{
		listen: net.Listen,
		newTelemetry: func(ctx context.Context, name string, settings config.Telemetry) (telemetryProvider, error) {
			return telemetry.New(ctx, name, settings)
		},
		newQuery:      newProductionQuery,
		newProjection: newProductionProjection,
		newWorker: func(settings policykafka.Settings, project policykafka.ProjectPolicy, logger *slog.Logger) (eventWorker, error) {
			return policykafka.NewWorker(settings, project, logger)
		},
		preflight: policykafka.Preflight,
		newGRPCServer: func(logger *slog.Logger, tracer trace.TracerProvider, propagator propagation.TextMapPropagator, settings transport.Settings, search transport.SearchPolicies) (grpcServer, error) {
			return transport.NewServer(logger, tracer, propagator, settings, search)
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
	state              *health.State
	provider           telemetryProvider
	query              queryRuntime
	grpcServer         grpcServer
	grpcListener       net.Listener
	connection         gatewayConnection
	businessServer     httpServer
	businessListener   net.Listener
	managementServer   httpServer
	managementListener net.Listener
	tracker            *lifecycle.HandlerTracker
	projection         projectionRuntime
	workers            []readinessWorker
	workerPreflight    policykafka.Settings
	workerTopics       []string
	workerCancel       context.CancelFunc
	workerResults      chan error
	workerWG           sync.WaitGroup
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
	observer, err := telemetry.NewRequestObserver(logger, provider.MeterProvider())
	if err != nil {
		return fail(err)
	}
	dependencyObserver, err := telemetry.NewDependencyObserver(
		logger,
		provider.MeterProvider(),
		provider.TracerProvider(),
	)
	if err != nil {
		return fail(err)
	}
	eventObserver, err := telemetry.NewEventObserver(
		logger,
		provider.MeterProvider(),
		provider.TracerProvider(),
		settings.Events.Enabled,
	)
	if err != nil {
		return fail(err)
	}
	runtime.query, err = deps.newQuery(settings.Elasticsearch, dependencyObserver)
	if err != nil {
		return fail(fmt.Errorf("run service: %w", err))
	}
	if settings.Events.Enabled {
		if err := runtime.configureWorkers(
			settings.Events,
			logger,
			deps,
			dependencyObserver,
			eventObserver,
			provider.HTTPPropagator(),
		); err != nil {
			return fail(fmt.Errorf("run service: %w", err))
		}
	}
	runtime.grpcServer, err = deps.newGRPCServer(
		logger, provider.TracerProvider(), provider.GRPCPropagator(),
		transport.Settings{
			RequestTimeout:  settings.RequestTimeout,
			MaxReceiveBytes: settings.MaxReceiveBytes,
			MaxSendBytes:    settings.MaxSendBytes,
			Observer:        observer,
		}, runtime.query.SearchPolicies,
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
	cancelReady()
	if err != nil {
		return fail(fmt.Errorf("run service: gateway connection not ready: %w", err))
	}
	dependencyContext, cancelDependency := context.WithTimeout(
		startupCtx,
		settings.ProbeTimeout,
	)
	err = runtime.query.Check(dependencyContext)
	cancelDependency()
	if err != nil {
		return fail(fmt.Errorf("run service: Elasticsearch not ready: %w", err))
	}
	if runtime.projection != nil {
		projectionContext, cancelProjection := context.WithTimeout(
			startupCtx,
			settings.ProbeTimeout,
		)
		err = runtime.projection.Check(projectionContext)
		cancelProjection()
		if err != nil {
			return fail(
				fmt.Errorf(
					"run service: projection Elasticsearch not ready: %w",
					err,
				),
			)
		}
	}
	if err := runtime.connectWorkers(
		startupCtx,
		settings.ProbeTimeout,
		deps.preflight,
	); err != nil {
		return fail(fmt.Errorf("run service: event workers not startable: %w", err))
	}
	runtime.startWorkers(ctx)
	// The first group assignment can outlast one probe, so it uses the startup budget.
	err = runtime.checkWorkers(startupCtx)
	if err != nil {
		return fail(fmt.Errorf("run service: event workers not ready: %w", err))
	}
	if len(runtime.workers) > 0 {
		logger.InfoContext(ctx, "event workers ready")
	}
	// Readiness includes Elasticsearch and, when enabled, the projection writer and both event
	// workers. Each evaluated dependency records its result so a withdrawal names the failing
	// boundary.
	state, err := health.NewState(
		settings.ProbeTimeout,
		func(checkContext context.Context) error {
			var gatewayErr error
			if runtime.connection.GetState() != connectivity.Ready {
				gatewayErr = errors.New("gateway connection is not ready")
			}
			dependencyObserver.Record(
				checkContext,
				telemetry.ReadinessGateway,
				gatewayErr,
			)
			if gatewayErr != nil {
				return gatewayErr
			}
			elasticsearchErr := runtime.checkElasticsearch(checkContext)
			dependencyObserver.Record(
				checkContext,
				telemetry.DependencyElasticsearch,
				elasticsearchErr,
			)
			if elasticsearchErr != nil {
				return elasticsearchErr
			}
			for _, worker := range runtime.workers {
				workerErr := worker.Check(checkContext)
				dependencyObserver.Record(checkContext, worker.readiness, workerErr)
				if workerErr != nil {
					return workerErr
				}
			}
			return nil
		},
	)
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
		policysearchv1.NewPolicySearchServiceClient(runtime.connection),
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
	case err := <-runtime.workerResults:
		if ctx.Err() == nil {
			if err == nil {
				err = errors.New("stopped unexpectedly")
			}
			serveErr = fmt.Errorf("event worker stopped: %w", err)
		}
	}
	return errors.Join(
		serveErr,
		runtime.shutdown(settings.ShutdownTimeout, settings.ExporterTimeout),
	)
}

func (runtime *runningService) configureWorkers(
	settings config.Events,
	logger *slog.Logger,
	deps dependencies,
	dependencyObserver *kittelemetry.DependencyObserver,
	eventObserver *telemetry.EventObserver,
	propagator propagation.TextMapPropagator,
) error {
	caCertificate, err := os.ReadFile(settings.CAFile)
	if err != nil {
		return errors.New("read Kafka CA file")
	}
	if len(bytes.TrimSpace(caCertificate)) == 0 {
		return errors.New("read Kafka CA file: empty certificate")
	}
	runtime.projection, err = deps.newProjection(settings.Writer, dependencyObserver)
	if err != nil {
		return err
	}
	runtime.workerPreflight = policykafka.Settings{
		Brokers:  settings.Brokers,
		Group:    settings.Group,
		ClientID: "policy-search-preflight",
		CACert:   caCertificate,
	}
	runtime.workerTopics = []string{settings.RegisteredTopic, settings.TerminatedTopic}
	for _, item := range []struct {
		readiness string
		settings  policykafka.Settings
	}{
		{telemetry.ReadinessRegistration, policykafka.Settings{Brokers: settings.Brokers, Group: settings.Group, Topic: settings.RegisteredTopic, ClientID: "policy-registered-listener", CACert: caCertificate, EventType: "registered"}},
		{telemetry.ReadinessTermination, policykafka.Settings{Brokers: settings.Brokers, Group: settings.Group, Topic: settings.TerminatedTopic, ClientID: "policy-terminated-listener", CACert: caCertificate, EventType: "terminated"}},
	} {
		workerSettings := item.settings
		workerSettings.Propagator = propagator
		workerSettings.CommitFailure = eventObserver.RecordCommitFailure
		workerSettings.Observe = func(ctx context.Context, eventType string) (context.Context, func(context.Context, string, error)) {
			observedCtx, observation := eventObserver.Start(ctx, eventType)
			return observedCtx, observation.Finish
		}
		worker, workerErr := deps.newWorker(
			workerSettings,
			runtime.projection.ProjectPolicy,
			logger,
		)
		if workerErr != nil {
			return workerErr
		}
		runtime.workers = append(
			runtime.workers,
			readinessWorker{eventWorker: worker, readiness: item.readiness},
		)
	}
	return nil
}

// connectWorkers runs one group preflight for both topics, then creates each worker's consumer.
// Both workers share the group, so a worker that connected first would otherwise make the group
// look active to the second.
func (runtime *runningService) connectWorkers(
	ctx context.Context,
	timeout time.Duration,
	preflight func(context.Context, policykafka.Settings, []string) error,
) error {
	if len(runtime.workers) == 0 {
		return nil
	}
	preflightContext, cancel := context.WithTimeout(ctx, timeout)
	err := preflight(preflightContext, runtime.workerPreflight, runtime.workerTopics)
	cancel()
	if err != nil {
		return err
	}
	for _, worker := range runtime.workers {
		if err := worker.Connect(); err != nil {
			return err
		}
	}
	return nil
}

// checkElasticsearch checks the query client and, when the workers are enabled, the projection
// writer, so both Elasticsearch clients report under one readiness name.
func (runtime *runningService) checkElasticsearch(ctx context.Context) error {
	if err := runtime.query.Check(ctx); err != nil {
		return err
	}
	if len(runtime.workers) == 0 {
		return nil
	}
	if runtime.projection == nil {
		return errors.New("projection is unavailable")
	}
	return runtime.projection.Check(ctx)
}

// checkWorkers waits for each worker's group assignment. Startup checks the projection writer
// before it, and readiness checks it through checkElasticsearch.
func (runtime *runningService) checkWorkers(ctx context.Context) error {
	for _, worker := range runtime.workers {
		if err := worker.Check(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (runtime *runningService) startWorkers(parent context.Context) {
	if len(runtime.workers) == 0 {
		return
	}
	workerCtx, cancel := context.WithCancel(parent)
	runtime.workerCancel = cancel
	runtime.workerResults = make(chan error, len(runtime.workers))
	for _, worker := range runtime.workers {
		runtime.workerWG.Add(1)
		go func(item eventWorker) {
			defer runtime.workerWG.Done()
			runtime.workerResults <- item.Run(workerCtx)
		}(worker)
	}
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
	if runtime.workerCancel != nil {
		runtime.workerCancel()
		workersStopped := make(chan struct{})
		go func() { runtime.workerWG.Wait(); close(workersStopped) }()
		select {
		case <-workersStopped:
		case <-graceful.Done():
			shutdownErrors = append(
				shutdownErrors,
				fmt.Errorf("stop event workers: %w", graceful.Err()),
			)
		}
	}
	for _, worker := range runtime.workers {
		if err := worker.Shutdown(graceful); err != nil {
			shutdownErrors = append(
				shutdownErrors,
				fmt.Errorf("shutdown event worker: %w", err),
			)
		}
	}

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
	if runtime.query != nil {
		runtime.query.CloseIdleConnections()
	}
	if runtime.projection != nil {
		runtime.projection.CloseIdleConnections()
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
