// Package service owns construction, startup, serving, and bounded shutdown.
package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	grpcgo "google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/igor-baiborodine/insurance-hub/libs/servicekit/health"

	paymentv1 "github.com/igor-baiborodine/insurance-hub/services/payment-service/gen/payment/v1"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/config"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/gateway"
	transport "github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/grpc"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/importer"
	paymentkafka "github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/kafka"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/objectstore"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/postgres"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/telemetry"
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

// databasePool is the process-owned Payment writer pool.
type databasePool interface {
	postgres.QueryRower
	postgres.TxBeginner
	Close()
}

type managedDependency interface {
	Check(context.Context) error
	Close()
}

type statementObjectStore interface {
	managedDependency
	application.StatementObjects
	importer.SourceCatalog
}

type eventWorker interface {
	Preflight(context.Context) error
	Check(context.Context) error
	Run(context.Context) error
	Shutdown(context.Context) error
}

type kafkaDependency interface {
	Preflight(context.Context) error
}

type dependencies struct {
	openPool              func(context.Context, config.Database) (databasePool, error)
	checkDatabase         func(context.Context, postgres.QueryRower, time.Duration) error
	newObjectStore        func(config.ObjectStore) (statementObjectStore, error)
	newWorker             func(paymentkafka.Settings) (kafkaDependency, error)
	newRegistrationWorker func(
		paymentkafka.RegistrationSettings,
		*paymentkafka.RegistrationHandler,
	) (eventWorker, error)
	newStatementWorker func(
		importer.Settings,
		importer.SourceCatalog,
		importer.PostedSourceReader,
		importer.StatementImporter,
	) (eventWorker, error)
	newAccountReads func(databasePool) (transport.AccountReads, error)
	listen          func(string, string) (net.Listener, error)
	newTelemetry    func(context.Context, string, config.Telemetry) (telemetryProvider, error)
	newGRPCServer   func(*slog.Logger, trace.TracerProvider, propagation.TextMapPropagator, transport.Settings, transport.AccountReads) (grpcServer, error)
	newConnection   func(string, telemetryProvider, config.Config) (gatewayConnection, error)
	newGateway      func(paymentv1.PaymentServiceClient, gateway.Settings) (http.Handler, error)
	newUnavailable  func(gateway.Settings) (http.Handler, error)
	newBusiness     func(http.Handler, config.Config) httpServer
	newManagement   func(*health.State) httpServer
}

func productionDependencies() dependencies {
	return dependencies{
		openPool: func(ctx context.Context, settings config.Database) (databasePool, error) {
			return postgres.OpenPool(ctx, settings)
		},
		checkDatabase: postgres.CheckReadiness,
		newObjectStore: func(settings config.ObjectStore) (statementObjectStore, error) {
			return objectstore.NewReader(settings)
		},
		newWorker: func(settings paymentkafka.Settings) (kafkaDependency, error) {
			return paymentkafka.NewWorker(settings)
		},
		newRegistrationWorker: func(
			settings paymentkafka.RegistrationSettings,
			handler *paymentkafka.RegistrationHandler,
		) (eventWorker, error) {
			return paymentkafka.NewRegistrationWorker(settings, handler)
		},
		newStatementWorker: func(
			settings importer.Settings,
			catalog importer.SourceCatalog,
			posted importer.PostedSourceReader,
			imports importer.StatementImporter,
		) (eventWorker, error) {
			return importer.NewWorker(settings, catalog, posted, imports)
		},
		newAccountReads: func(pool databasePool) (transport.AccountReads, error) {
			store, err := postgres.NewStore(pool)
			if err != nil {
				return nil, err
			}
			return application.NewAccountReads(store, time.Now)
		},
		listen: net.Listen,
		newTelemetry: func(ctx context.Context, name string, settings config.Telemetry) (telemetryProvider, error) {
			return telemetry.New(ctx, name, settings)
		},
		newGRPCServer: func(logger *slog.Logger, tracer trace.TracerProvider, propagator propagation.TextMapPropagator, settings transport.Settings, reads transport.AccountReads) (grpcServer, error) {
			return transport.NewServer(logger, tracer, propagator, settings, reads)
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

func readBoundedFile(path string, maximum int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if err != nil || int64(len(data)) > maximum {
		return nil, errors.New("file exceeds accepted certificate size")
	}
	return data, nil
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
			otelgrpc.WithMeterProvider(provider.MeterProvider()),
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
	pool                  databasePool
	objectStore           statementObjectStore
	kafka                 kafkaDependency
	worker                eventWorker
	workerCancel          context.CancelFunc
	workerResult          chan error
	workerWG              sync.WaitGroup
	statementWorker       eventWorker
	statementWorkerCancel context.CancelFunc
	statementWorkerResult chan error
	state                 *health.State
	provider              telemetryProvider
	grpcServer            grpcServer
	grpcListener          net.Listener
	connection            gatewayConnection
	businessServer        httpServer
	businessListener      net.Listener
	managementServer      httpServer
	managementListener    net.Listener
	tracker               *handlerTracker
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
	checkDatabase := func(ctx context.Context) error {
		return deps.checkDatabase(ctx, runtime.pool, settings.Database.QueryTimeout)
	}
	pool, err := deps.openPool(startupCtx, settings.Database)
	if err != nil {
		return fail(fmt.Errorf("run service: open PostgreSQL: %w", err))
	}
	runtime.pool = pool
	if err := checkDatabase(startupCtx); err != nil {
		return fail(fmt.Errorf("run service: verify PostgreSQL: %w", err))
	}
	logger.InfoContext(ctx, "payment database ready",
		slog.String("database_role", postgres.WriterRole))
	runtime.objectStore, err = deps.newObjectStore(settings.ObjectStore)
	if err != nil {
		return fail(fmt.Errorf("run service: initialize MinIO: %w", err))
	}
	if err := runtime.objectStore.Check(startupCtx); err != nil {
		return fail(fmt.Errorf("run service: verify MinIO: %w", err))
	}
	if err := runtime.configureStatementWorker(
		settings.StatementImports,
		logger,
		provider,
		deps,
	); err != nil {
		return fail(fmt.Errorf("run service: configure statement importer: %w", err))
	}
	if err := runtime.configureWorker(settings.Kafka, logger, provider, deps); err != nil {
		return fail(fmt.Errorf("run service: configure Kafka: %w", err))
	}
	observer, err := telemetry.NewRequestObserver(logger, provider.MeterProvider())
	if err != nil {
		return fail(err)
	}
	dependencyObserver, err := telemetry.NewDependencyObserver(provider.MeterProvider())
	if err != nil {
		return fail(err)
	}
	accountReads, err := deps.newAccountReads(runtime.pool)
	if err != nil {
		return fail(fmt.Errorf("run service: initialize account reads: %w", err))
	}
	runtime.grpcServer, err = deps.newGRPCServer(
		logger, provider.TracerProvider(), provider.GRPCPropagator(),
		transport.Settings{
			RequestTimeout:  settings.RequestTimeout,
			MaxReceiveBytes: settings.MaxReceiveBytes,
			MaxSendBytes:    settings.MaxSendBytes,
			Observer:        observer,
			MeterProvider:   provider.MeterProvider(),
		}, accountReads,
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
	target, err := internalDialTarget(runtime.grpcListener.Addr())
	if err != nil {
		return fail(fmt.Errorf("run service: derive gateway target: %w", err))
	}
	runtime.connection, err = deps.newConnection(target, provider, settings)
	if err != nil {
		return fail(fmt.Errorf("run service: %w", err))
	}
	readyContext, cancelReady := context.WithTimeout(startupCtx, settings.ProbeTimeout)
	err = waitForConnection(readyContext, runtime.connection)
	if err != nil {
		err = fmt.Errorf("gateway connection not ready: %w", err)
	}
	if err == nil {
		if checkErr := checkDatabase(readyContext); checkErr != nil {
			err = fmt.Errorf("verify PostgreSQL: %w", checkErr)
		}
	}
	if err == nil {
		if checkErr := runtime.objectStore.Check(readyContext); checkErr != nil {
			err = fmt.Errorf("verify MinIO: %w", checkErr)
		}
	}
	if err == nil {
		if checkErr := runtime.kafka.Preflight(readyContext); checkErr != nil {
			err = fmt.Errorf("verify Kafka: %w", checkErr)
		}
	}
	if err == nil && runtime.statementWorker != nil {
		if checkErr := runtime.statementWorker.Preflight(readyContext); checkErr != nil {
			err = fmt.Errorf("verify statement importer: %w", checkErr)
		}
	}
	if err == nil {
		runtime.startWorker(ctx)
		err = runtime.checkWorker(readyContext)
	}
	cancelReady()
	if err != nil {
		return fail(fmt.Errorf("run service: %w", err))
	}
	// Readiness includes PostgreSQL, MinIO and each enabled background worker. Each evaluated
	// dependency records its result so a withdrawal names the failing boundary.
	state, err := health.NewState(settings.ProbeTimeout, func(probeCtx context.Context) error {
		var gatewayErr error
		if runtime.connection.GetState() != connectivity.Ready {
			gatewayErr = errors.New("gateway connection is not ready")
		}
		dependencyObserver.Record(probeCtx, "gateway", gatewayErr)
		if gatewayErr != nil {
			return gatewayErr
		}
		databaseErr := checkDatabase(probeCtx)
		dependencyObserver.Record(probeCtx, "database", databaseErr)
		if databaseErr != nil {
			return databaseErr
		}
		objectStoreErr := runtime.objectStore.Check(probeCtx)
		dependencyObserver.Record(probeCtx, "object_store", objectStoreErr)
		if objectStoreErr != nil {
			return objectStoreErr
		}
		if runtime.worker != nil {
			registrationErr := runtime.worker.Check(probeCtx)
			dependencyObserver.Record(probeCtx, "registration", registrationErr)
			if registrationErr != nil {
				return registrationErr
			}
		}
		if runtime.statementWorker != nil {
			statementErr := runtime.statementWorker.Check(probeCtx)
			dependencyObserver.Record(probeCtx, "statement", statementErr)
			return statementErr
		}
		return nil
	})
	if err != nil {
		return fail(fmt.Errorf("run service: %w", err))
	}
	runtime.state = state
	gatewaySettings := gateway.Settings{
		RequestTimeout: settings.RequestTimeout,
		MaxBodyBytes:   settings.HTTPMaxBodyBytes,
		TracerProvider: provider.TracerProvider(),
		MeterProvider:  provider.MeterProvider(),
		Propagator:     provider.HTTPPropagator(),
		Observer:       observer,
	}
	handler, err := deps.newGateway(
		paymentv1.NewPaymentServiceClient(runtime.connection),
		gatewaySettings,
	)
	if err != nil {
		return fail(fmt.Errorf("run service: %w", err))
	}
	unavailable, err := deps.newUnavailable(gatewaySettings)
	if err != nil {
		return fail(fmt.Errorf("run service: %w", err))
	}
	runtime.tracker = newHandlerTracker(handler, unavailable)
	runtime.businessServer = deps.newBusiness(runtime.tracker, settings)
	runtime.managementServer = deps.newManagement(state)
	businessResult := make(chan error, 1)
	managementResult := make(chan error, 1)
	go func() { businessResult <- runtime.businessServer.Serve(runtime.businessListener) }()
	go func() { managementResult <- runtime.managementServer.Serve(runtime.managementListener) }()
	select {
	case err := <-grpcResult:
		return fail(unexpectedServeError("gRPC", err))
	case err := <-businessResult:
		return fail(unexpectedServeError("business HTTP", err))
	case err := <-managementResult:
		return fail(unexpectedServeError("management HTTP", err))
	case err := <-runtime.workerResult:
		return fail(unexpectedWorkerError(err))
	case err := <-runtime.statementWorkerResult:
		return fail(unexpectedStatementWorkerError(err))
	default:
	}
	runtime.state.SetReady(true)
	logger.InfoContext(ctx, "service started",
		slog.String("grpc_address", runtime.grpcListener.Addr().String()),
		slog.String("http_address", runtime.businessListener.Addr().String()),
		slog.String("health_address", runtime.managementListener.Addr().String()),
		slog.Bool("event_workers_enabled", runtime.worker != nil),
		slog.Bool("statement_imports_enabled", runtime.statementWorker != nil),
	)

	var serveErr error
	select {
	case <-ctx.Done():
	case err := <-grpcResult:
		serveErr = unexpectedServeError("gRPC", err)
	case err := <-businessResult:
		serveErr = unexpectedServeError("business HTTP", err)
	case err := <-managementResult:
		serveErr = unexpectedServeError("management HTTP", err)
	case err := <-runtime.workerResult:
		if ctx.Err() == nil {
			serveErr = unexpectedWorkerError(err)
		}
	case err := <-runtime.statementWorkerResult:
		if ctx.Err() == nil {
			serveErr = unexpectedStatementWorkerError(err)
		}
	}
	return errors.Join(
		serveErr,
		runtime.shutdown(settings.ShutdownTimeout, settings.ExporterTimeout),
	)
}

func (runtime *runningService) configureStatementWorker(
	settings config.StatementImports,
	logger *slog.Logger,
	provider telemetryProvider,
	deps dependencies,
) error {
	observer, err := telemetry.NewStatementObserver(
		logger,
		provider.MeterProvider(),
		provider.TracerProvider(),
		settings.Enabled,
	)
	if err != nil || !settings.Enabled {
		return err
	}
	store, err := postgres.NewStore(runtime.pool)
	if err != nil {
		return err
	}
	postings, err := application.NewStatementPostings(store, time.Now)
	if err != nil {
		return err
	}
	imports, err := application.NewStatementImports(runtime.objectStore, postings, store)
	if err != nil {
		return err
	}
	runtime.statementWorker, err = deps.newStatementWorker(
		importer.Settings{
			Interval: settings.Interval,
			Now:      time.Now,
			Observe:  observer.Start,
		},
		runtime.objectStore,
		store,
		imports,
	)
	return err
}

func (runtime *runningService) configureWorker(
	settings config.Kafka,
	logger *slog.Logger,
	provider telemetryProvider,
	deps dependencies,
) error {
	caCertificate, err := readBoundedFile(settings.CAFile, 1<<20)
	if err != nil {
		return errors.New("read Kafka CA file")
	}
	if len(bytes.TrimSpace(caCertificate)) == 0 {
		return errors.New("read Kafka CA file: empty certificate")
	}
	trusted := paymentkafka.Settings{
		Brokers: settings.Brokers, Topic: settings.RegisteredTopic,
		ClientID: "payment-service", CACert: caCertificate,
	}
	observer, err := telemetry.NewEventObserver(
		logger,
		provider.MeterProvider(),
		provider.TracerProvider(),
		settings.Consume,
	)
	if err != nil {
		return err
	}
	if !settings.Consume {
		runtime.kafka, err = deps.newWorker(trusted)
		return err
	}
	store, err := postgres.NewStore(runtime.pool)
	if err != nil {
		return err
	}
	registrations, err := application.NewPolicyRegistrations(store, time.Now)
	if err != nil {
		return err
	}
	handler, err := paymentkafka.NewRegistrationHandler(registrations)
	if err != nil {
		return err
	}
	runtime.worker, err = deps.newRegistrationWorker(
		paymentkafka.RegistrationSettings{
			Settings: trusted, Group: settings.Group,
			Observe: observer.Start, CommitFailure: observer.RecordCommitFailure,
		},
		handler,
	)
	if err == nil {
		runtime.kafka = runtime.worker
	}
	return err
}

func (runtime *runningService) startWorker(parent context.Context) {
	if runtime.worker != nil {
		workerCtx, cancel := context.WithCancel(parent)
		runtime.workerCancel = cancel
		runtime.workerResult = make(chan error, 1)
		runtime.workerWG.Add(1)
		go func() {
			defer runtime.workerWG.Done()
			runtime.workerResult <- runtime.worker.Run(workerCtx)
		}()
	}
	if runtime.statementWorker != nil {
		workerCtx, cancel := context.WithCancel(parent)
		runtime.statementWorkerCancel = cancel
		runtime.statementWorkerResult = make(chan error, 1)
		runtime.workerWG.Add(1)
		go func() {
			defer runtime.workerWG.Done()
			runtime.statementWorkerResult <- runtime.statementWorker.Run(workerCtx)
		}()
	}
}

func (runtime *runningService) checkWorker(ctx context.Context) error {
	if runtime.worker != nil {
		if err := runtime.worker.Check(ctx); err != nil {
			return err
		}
	}
	if runtime.statementWorker != nil {
		return runtime.statementWorker.Check(ctx)
	}
	return nil
}

func unexpectedWorkerError(err error) error {
	if err == nil {
		err = errors.New("stopped unexpectedly")
	}
	return fmt.Errorf("registration worker stopped: %w", err)
}

func unexpectedStatementWorkerError(err error) error {
	if err == nil {
		err = errors.New("stopped unexpectedly")
	}
	return fmt.Errorf("statement importer stopped: %w", err)
}

func waitForConnection(ctx context.Context, connection gatewayConnection) error {
	connection.Connect()
	for {
		state := connection.GetState()
		if state == connectivity.Ready {
			return nil
		}
		if state == connectivity.Shutdown {
			return errors.New("connection entered shutdown")
		}
		if !connection.WaitForStateChange(ctx, state) {
			return ctx.Err()
		}
	}
}

func internalDialTarget(address net.Addr) (string, error) {
	host, port, err := net.SplitHostPort(address.String())
	if err != nil {
		return "", errors.New("listener address is not TCP host:port")
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		if ip.To4() != nil {
			host = "127.0.0.1"
		} else {
			host = "::1"
		}
	}
	return net.JoinHostPort(host, port), nil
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
	}
	if runtime.statementWorkerCancel != nil {
		runtime.statementWorkerCancel()
	}

	if runtime.tracker != nil {
		runtime.tracker.beginDrain()
	}
	if runtime.businessServer != nil {
		if err := runtime.businessServer.Shutdown(
			graceful,
		); err != nil &&
			!errors.Is(err, http.ErrServerClosed) {
			shutdownErrors = append(
				shutdownErrors,
				fmt.Errorf("shutdown business HTTP: %w", err),
			)
			if closeErr := runtime.businessServer.Close(); closeErr != nil &&
				!errors.Is(closeErr, http.ErrServerClosed) {
				shutdownErrors = append(
					shutdownErrors,
					fmt.Errorf("force close business HTTP: %w", closeErr),
				)
			}
		}
	}
	if runtime.tracker != nil && !runtime.tracker.wait(graceful) {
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
		stopped := make(chan struct{})
		go func() { runtime.grpcServer.GracefulStop(); close(stopped) }()
		select {
		case <-stopped:
		case <-graceful.Done():
			forced := make(chan struct{})
			go func() { runtime.grpcServer.Stop(); close(forced) }()
			select {
			case <-stopped:
			case <-forced:
			case <-overall.Done():
				shutdownErrors = append(
					shutdownErrors,
					fmt.Errorf("stop gRPC server: %w", overall.Err()),
				)
			}
		}
	}
	for _, item := range []struct {
		name string
		item net.Listener
	}{{"business HTTP", runtime.businessListener}, {"gRPC", runtime.grpcListener}} {
		if item.item != nil {
			if err := closeListener(
				"close "+item.name+" listener",
				item.item,
			); err != nil {
				shutdownErrors = append(shutdownErrors, err)
			}
		}
	}
	if runtime.managementServer != nil {
		if err := runtime.managementServer.Shutdown(
			graceful,
		); err != nil &&
			!errors.Is(err, http.ErrServerClosed) {
			shutdownErrors = append(
				shutdownErrors,
				fmt.Errorf("shutdown management HTTP: %w", err),
			)
			if closeErr := runtime.managementServer.Close(); closeErr != nil &&
				!errors.Is(closeErr, http.ErrServerClosed) {
				shutdownErrors = append(
					shutdownErrors,
					fmt.Errorf("force close management HTTP: %w", closeErr),
				)
			}
		}
	}
	if runtime.managementListener != nil {
		if err := closeListener(
			"close management listener",
			runtime.managementListener,
		); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	if runtime.workerCancel != nil || runtime.statementWorkerCancel != nil {
		workerStopped := make(chan struct{})
		go func() { runtime.workerWG.Wait(); close(workerStopped) }()
		select {
		case <-workerStopped:
		case <-graceful.Done():
			shutdownErrors = append(
				shutdownErrors,
				fmt.Errorf("stop registration worker: %w", graceful.Err()),
			)
		}
	}
	if runtime.worker != nil {
		if err := runtime.worker.Shutdown(graceful); err != nil {
			shutdownErrors = append(
				shutdownErrors,
				fmt.Errorf("shutdown registration worker: %w", err),
			)
		}
	}
	if runtime.statementWorker != nil {
		if err := runtime.statementWorker.Shutdown(graceful); err != nil {
			shutdownErrors = append(
				shutdownErrors,
				fmt.Errorf("shutdown statement importer: %w", err),
			)
		}
	}
	if runtime.objectStore != nil {
		runtime.objectStore.Close()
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

type handlerTracker struct {
	next        http.Handler
	unavailable http.Handler
	mu          sync.Mutex
	draining    bool
	active      sync.WaitGroup
}

func newHandlerTracker(next, unavailable http.Handler) *handlerTracker {
	return &handlerTracker{next: next, unavailable: unavailable}
}

func (tracker *handlerTracker) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	tracker.mu.Lock()
	if tracker.draining {
		tracker.mu.Unlock()
		tracker.unavailable.ServeHTTP(writer, request)
		return
	}
	tracker.active.Add(1)
	tracker.mu.Unlock()
	defer tracker.active.Done()
	tracker.next.ServeHTTP(writer, request)
}

func (tracker *handlerTracker) beginDrain() {
	tracker.mu.Lock()
	tracker.draining = true
	tracker.mu.Unlock()
}

func (tracker *handlerTracker) wait(ctx context.Context) bool {
	done := make(chan struct{})
	go func() { tracker.active.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

func unexpectedServeError(name string, err error) error {
	if err == nil {
		return fmt.Errorf("serve %s: stopped unexpectedly", name)
	}
	return fmt.Errorf("serve %s: %w", name, err)
}

func closeListener(operation string, listener net.Listener) error {
	if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("%s: %w", operation, err)
	}
	return nil
}

var _ grpcServer = (*grpcgo.Server)(nil)
