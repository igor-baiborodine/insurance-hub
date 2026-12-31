package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	kitconfig "github.com/igor-baiborodine/insurance-hub/libs/servicekit/config"
	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	documentv1 "github.com/igor-baiborodine/insurance-hub/services/document-service/gen/document/v1"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/config"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/domain"
	documentkafka "github.com/igor-baiborodine/insurance-hub/services/document-service/internal/kafka"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/telemetry"
)

func TestRun_ComposesHTTPToActualRPCAndTracksDependencyReadiness(t *testing.T) {
	// given
	settings := testConfig()
	deps := productionDependencies()
	reader := sdkmetric.NewManualReader()
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return &recordingTelemetry{
			meters: sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)),
		}, nil
	}
	deps.newGeneration = func(
		context.Context,
		config.Events,
		int,
		*kittelemetry.DependencyObserver,
		application.DocumentMetadataLookup,
		metric.MeterProvider,
	) (generationRuntime, error) {
		t.Fatal("disabled mode constructed generation resources")
		return nil, nil
	}
	deps.newWorker = func(documentkafka.Settings, documentkafka.GenerateDocument, *slog.Logger) (eventWorker, error) {
		t.Fatal("disabled mode constructed a Kafka consumer")
		return nil, nil
	}
	addresses := make(chan string, 3)
	deps.listen = func(network, address string) (net.Listener, error) {
		listener, err := net.Listen(network, address)
		if err == nil {
			addresses <- listener.Addr().String()
		}
		return listener, err
	}
	var databaseReady atomic.Bool
	var objectStoreReady atomic.Bool
	databaseReady.Store(true)
	objectStoreReady.Store(true)
	database := &fakeManagedDependency{
		ready:   &databaseReady,
		failure: errors.New("database unavailable"),
	}
	objectStore := &fakeManagedDependency{
		ready:   &objectStoreReady,
		failure: errors.New("object storage unavailable"),
	}
	deps.newDatabase = func(
		context.Context,
		config.Database,
		int,
		int,
		metric.MeterProvider,
	) (documentMetadata, managedDependency, error) {
		return metadataReaderFunc(func(
			_ context.Context,
			policyNumber string,
		) ([]domain.StoredDocument, error) {
			return []domain.StoredDocument{{
				PolicyNumber: policyNumber,
				Bytes:        []byte("%PDF-362"),
			}}, nil
		}), database, nil
	}
	deps.newObjectStore = func(
		config.ObjectStore,
		int,
	) (application.ContentReader, managedDependency, error) {
		return contentReaderFunc(func(
			_ context.Context,
			content []byte,
		) ([]byte, bool, error) {
			return content, true, nil
		}), objectStore, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	runResult := make(chan error, 1)
	var logs bytes.Buffer
	go func() {
		runResult <- run(ctx, settings, slog.New(slog.NewJSONHandler(&logs, nil)), deps)
	}()
	grpcAddress := receiveString(t, addresses)
	httpAddress := receiveString(t, addresses)
	healthAddress := receiveString(t, addresses)
	client := &http.Client{Timeout: time.Second}
	waitForHTTPStatus(t, client, "http://"+healthAddress+"/readyz", http.StatusOK)

	// when
	response, err := client.Get("http://" + httpAddress + "/documents/SYN-362")
	if err != nil {
		t.Fatal(err)
	}

	// then
	assertResponse(
		t,
		response,
		http.StatusOK,
		`{"documents":[{"policyNumber":"SYN-362","content":"JVBERi0zNjI="}]}`,
	)
	connection, err := grpc.NewClient(
		grpcAddress,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	direct, err := documentv1.NewDocumentServiceClient(connection).FindDocuments(
		context.Background(),
		&documentv1.FindDocumentsRequest{PolicyNumber: "SYN-362"},
	)
	if err != nil || len(direct.GetDocuments()) != 1 {
		t.Fatalf("direct lookup = (%v, %v)", direct, err)
	}

	// when
	databaseReady.Store(false)

	// then
	waitForHTTPStatus(
		t,
		client,
		"http://"+healthAddress+"/readyz",
		http.StatusServiceUnavailable,
	)
	waitForHTTPStatus(t, client, "http://"+healthAddress+"/livez", http.StatusOK)
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &metrics); err != nil {
		t.Fatal(err)
	}
	// The withdrawal stops at PostgreSQL, so the object store keeps its last healthy value.
	readiness := dependencyReadiness(metrics)
	if fmt.Sprint(readiness) != "map[gateway:1 object_store:1 postgresql:0]" {
		t.Errorf("dependency readiness after the database withdrew = %v", readiness)
	}
	cancel()
	select {
	case err := <-runResult:
		if err != nil {
			t.Fatalf("run service: %v", err)
		}
	case <-time.After(12 * time.Second):
		t.Fatal("service did not stop")
	}
	var startups []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatalf("decode log %q: %v", line, err)
		}
		if entry["msg"] == "service started" {
			startups = append(startups, entry)
		}
	}
	if len(startups) != 1 || startups[0]["grpc_address"] != grpcAddress ||
		startups[0]["http_address"] != httpAddress ||
		startups[0]["health_address"] != healthAddress {
		t.Errorf("startup records = %v", startups)
	}
}

func TestRun_StartupFailuresNameTheDependency(t *testing.T) {
	failure := errors.New("synthetic dependency failure")
	for _, test := range []struct {
		name           string
		openErr        error
		databasePasses int64
		objectStoreErr error
		objectPasses   int64
		want           string
	}{
		{name: "PostgreSQL unreachable", openErr: failure, want: "open PostgreSQL"},
		{name: "PostgreSQL check fails", want: "verify PostgreSQL"},
		{
			name: "PostgreSQL lost before readiness", databasePasses: 1, objectPasses: 2,
			want: "verify PostgreSQL",
		},
		{
			name: "MinIO client fails", databasePasses: 2, objectStoreErr: failure,
			want: "initialize MinIO",
		},
		{name: "MinIO check fails", databasePasses: 2, want: "verify MinIO"},
		{
			name: "MinIO lost before readiness", databasePasses: 2, objectPasses: 1,
			want: "verify MinIO",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			// given
			database := &checkLimitedDependency{
				passes:  test.databasePasses,
				failure: failure,
			}
			objectStore := &checkLimitedDependency{
				passes:  test.objectPasses,
				failure: failure,
			}
			deps := productionDependencies()
			deps.newDatabase = func(
				context.Context,
				config.Database,
				int,
				int,
				metric.MeterProvider,
			) (documentMetadata, managedDependency, error) {
				if test.openErr != nil {
					return nil, nil, test.openErr
				}
				return metadataReaderFunc(nil), database, nil
			}
			deps.newObjectStore = func(
				config.ObjectStore,
				int,
			) (application.ContentReader, managedDependency, error) {
				if test.objectStoreErr != nil {
					return nil, nil, test.objectStoreErr
				}
				return contentReaderFunc(nil), objectStore, nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			// when
			err := run(ctx, testConfig(), discardLogger(), deps)

			// then the failure names the dependency, not the gateway connection
			if err == nil ||
				!strings.Contains(err.Error(), "run service: "+test.want+":") {
				t.Fatalf("run error = %v, want %q", err, test.want)
			}
			if test.openErr == nil && !database.closed.Load() {
				t.Error("PostgreSQL stayed open after the failed startup")
			}
		})
	}
}

func TestRun_ForcesStalledRPCWithinShutdownBudget(t *testing.T) {
	// given
	settings := testConfig()
	settings.RequestTimeout = 50 * time.Millisecond
	settings.ShutdownTimeout = 600 * time.Millisecond
	settings.ExporterTimeout = 300 * time.Millisecond
	deps := productionDependencies()
	provider := &recordingTelemetry{}
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return provider, nil
	}
	addresses := make(chan string, 3)
	deps.listen = func(network, address string) (net.Listener, error) {
		listener, err := net.Listen(network, address)
		if err == nil {
			addresses <- listener.Addr().String()
		}
		return listener, err
	}
	var ready atomic.Bool
	ready.Store(true)
	started := make(chan struct{})
	release := make(chan struct{})
	deps.newDatabase = func(
		context.Context,
		config.Database,
		int,
		int,
		metric.MeterProvider,
	) (documentMetadata, managedDependency, error) {
		return metadataReaderFunc(
			func(context.Context, string) ([]domain.StoredDocument, error) {
				close(started)
				<-release
				return nil, nil
			},
		), &fakeManagedDependency{
			ready: &ready,
		}, nil
	}
	deps.newObjectStore = func(
		config.ObjectStore,
		int,
	) (application.ContentReader, managedDependency, error) {
		return contentReaderFunc(
			func(_ context.Context, content []byte) ([]byte, bool, error) {
				return content, true, nil
			},
		), &fakeManagedDependency{
			ready: &ready,
		}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runResult := make(chan error, 1)
	go func() { runResult <- run(ctx, settings, discardLogger(), deps) }()
	grpcAddress := receiveString(t, addresses)
	receiveString(t, addresses)
	healthAddress := receiveString(t, addresses)
	waitForHTTPStatus(
		t,
		&http.Client{Timeout: time.Second},
		"http://"+healthAddress+"/readyz",
		http.StatusOK,
	)
	connection, err := grpc.NewClient(
		grpcAddress,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()

	// when
	requestDone := make(chan time.Time, 1)
	go func() {
		defer func() { requestDone <- time.Now() }()
		callCtx, cancelCall := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancelCall()
		_, _ = documentv1.NewDocumentServiceClient(connection).FindDocuments(
			callCtx, &documentv1.FindDocumentsRequest{PolicyNumber: "SYN-362"},
		)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("stalled lookup did not start")
	}
	shutdownStarted := time.Now()
	cancel()
	select {
	case err = <-runResult:
	case <-time.After(2 * time.Second):
		t.Fatal("forced shutdown did not complete")
	}
	elapsed := time.Since(shutdownStarted)
	close(release)

	// then
	if elapsed > settings.ShutdownTimeout+150*time.Millisecond {
		t.Errorf("shutdown took %v, budget %v", elapsed, settings.ShutdownTimeout)
	}
	// A forced gRPC stop that finishes within the overall budget is not a shutdown error.
	if err != nil && !strings.Contains(err.Error(), "deadline exceeded") {
		t.Errorf("forced shutdown error = %v", err)
	}
	if provider.shutdowns.Load() != 1 {
		t.Errorf("telemetry shutdowns = %d, want 1", provider.shutdowns.Load())
	}
	select {
	case finished := <-requestDone:
		// The graceful deadline (shutdown minus exporter) forces gRPC to stop before the overall one.
		forceClose := settings.ShutdownTimeout - settings.ExporterTimeout/2
		if released := finished.Sub(shutdownStarted); released > forceClose {
			t.Errorf(
				"stalled RPC released after %v, want before %v",
				released,
				forceClose,
			)
		}
	case <-time.After(time.Second):
		t.Error("stalled RPC remained blocked after forced shutdown")
	}
}

func TestRun_UsesStartupBudgetForInitialWorkerAssignment(t *testing.T) {
	// given
	settings := testConfig()
	settings.ProbeTimeout = 25 * time.Millisecond
	settings.StartupTimeout = time.Second
	caFile := t.TempDir() + "/ca.crt"
	if err := os.WriteFile(caFile, []byte("test CA"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings.Events = config.Events{
		Enabled: true, Brokers: []string{"kafka.example:9093"}, Group: "document-service",
		RegisteredTopic: "policy-registered", CAFile: caFile,
	}
	deps := productionDependencies()
	addresses := make(chan string, 3)
	deps.listen = func(network, address string) (net.Listener, error) {
		listener, err := net.Listen(network, address)
		if err == nil {
			addresses <- listener.Addr().String()
		}
		return listener, err
	}
	ready := &atomic.Bool{}
	ready.Store(true)
	dependency := &fakeManagedDependency{ready: ready, failure: errors.New("unavailable")}
	deps.newDatabase = func(
		context.Context,
		config.Database,
		int,
		int,
		metric.MeterProvider,
	) (documentMetadata, managedDependency, error) {
		return metadataReaderFunc(func(
			context.Context,
			string,
		) ([]domain.StoredDocument, error) {
			return nil, nil
		}), dependency, nil
	}
	deps.newObjectStore = func(
		config.ObjectStore,
		int,
	) (application.ContentReader, managedDependency, error) {
		return contentReaderFunc(func(
			context.Context,
			[]byte,
		) ([]byte, bool, error) {
			return nil, false, nil
		}), dependency, nil
	}
	generation := &fakeGenerationRuntime{}
	deps.newGeneration = func(
		context.Context,
		config.Events,
		int,
		*kittelemetry.DependencyObserver,
		application.DocumentMetadataLookup,
		metric.MeterProvider,
	) (generationRuntime, error) {
		return generation, nil
	}
	worker := &delayedAssignmentWorker{delay: 100 * time.Millisecond}
	deps.newWorker = func(
		documentkafka.Settings,
		documentkafka.GenerateDocument,
		*slog.Logger,
	) (eventWorker, error) {
		return worker, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	runResult := make(chan error, 1)
	started := time.Now()
	go func() { runResult <- run(ctx, settings, discardLogger(), deps) }()
	_ = receiveString(t, addresses)
	_ = receiveString(t, addresses)
	healthAddress := receiveString(t, addresses)

	// when
	waitForHTTPStatus(
		t,
		&http.Client{Timeout: time.Second},
		"http://"+healthAddress+"/readyz",
		http.StatusOK,
	)

	// then
	if elapsed := time.Since(started); elapsed < worker.delay {
		t.Fatalf(
			"service became ready after %s, before assignment delay %s",
			elapsed,
			worker.delay,
		)
	}
	cancel()
	select {
	case err := <-runResult:
		if err != nil {
			t.Fatalf("run service: %v", err)
		}
	case <-time.After(12 * time.Second):
		t.Fatal("service did not stop")
	}
}

func TestRunningService_ConfiguresExactWorkerCoordinatesAndClosesLifecycle(t *testing.T) {
	// given
	caFile := t.TempDir() + "/ca.crt"
	if err := os.WriteFile(caFile, []byte("test CA"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := config.Events{
		Enabled: true, Brokers: []string{"kafka.example:9093"},
		Group: "document-service", RegisteredTopic: "policy-registered", CAFile: caFile,
	}
	generation := &fakeGenerationRuntime{}
	worker := &fakeEventWorker{}
	dependencyObserver := newTestDependencyObserver(t)
	deps := productionDependencies()
	deps.newGeneration = func(
		_ context.Context,
		got config.Events,
		maximumBytes int,
		gotObserver *kittelemetry.DependencyObserver,
		gotLookup application.DocumentMetadataLookup,
		gotMeterProvider metric.MeterProvider,
	) (generationRuntime, error) {
		if got.Group != "document-service" || maximumBytes != 8*1024*1024 ||
			gotObserver != dependencyObserver || gotLookup == nil || gotMeterProvider == nil {
			t.Fatalf("generation settings = (%+v, %d)", got, maximumBytes)
		}
		return generation, nil
	}
	deps.newWorker = func(
		got documentkafka.Settings,
		owned documentkafka.GenerateDocument,
		_ *slog.Logger,
	) (eventWorker, error) {
		if got.ClientID != "policy-registered-document-listener" ||
			got.Group != "document-service" || got.Topic != "policy-registered" ||
			got.EventType != "registered" || got.Propagator == nil || got.Observe == nil ||
			got.CommitFailure == nil || string(got.CACert) != "test CA" || owned == nil {
			t.Fatalf("worker settings = %+v", got)
		}
		if _, err := owned(context.Background(), domain.PolicyRegistration{}); err != nil ||
			generation.executions.Load() != 1 {
			t.Fatal("worker does not invoke the owned generation")
		}
		return worker, nil
	}
	eventObserver, err := telemetry.NewEventObserver(
		discardLogger(), metricnoop.NewMeterProvider(), tracenoop.NewTracerProvider(), true,
	)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &runningService{}

	// when
	err = runtime.configureWorker(
		context.Background(), settings, 8*1024*1024, discardLogger(), deps,
		eventObserver, dependencyObserver, propagation.TraceContext{},
		metadataReaderFunc(nil), metricnoop.NewMeterProvider(),
	)
	if err == nil {
		err = runtime.worker.Preflight(context.Background())
	}
	if err == nil {
		runtime.startWorker(context.Background())
		err = runtime.checkWorker(context.Background())
	}
	shutdownErr := runtime.shutdown(time.Second, 100*time.Millisecond)

	// then
	if err != nil || shutdownErr != nil || !worker.started.Load() ||
		!worker.preflighted.Load() || !worker.shutdown.Load() || generation.checks.Load() == 0 ||
		!generation.closed.Load() {
		t.Fatalf(
			"lifecycle = configure:%v shutdown:%v started:%t preflight:%t worker-shutdown:%t generation-checks:%d generation-closed:%t",
			err,
			shutdownErr,
			worker.started.Load(),
			worker.preflighted.Load(),
			worker.shutdown.Load(),
			generation.checks.Load(),
			generation.closed.Load(),
		)
	}
}

func TestRunningService_WorkerConstructionFailureReleasesGeneration(t *testing.T) {
	// given
	caFile := t.TempDir() + "/ca.crt"
	if err := os.WriteFile(caFile, []byte("test CA"), 0o600); err != nil {
		t.Fatal(err)
	}
	generation := &fakeGenerationRuntime{}
	failure := errors.New("construct registration worker")
	dependencyObserver := newTestDependencyObserver(t)
	deps := productionDependencies()
	deps.newGeneration = func(
		context.Context,
		config.Events,
		int,
		*kittelemetry.DependencyObserver,
		application.DocumentMetadataLookup,
		metric.MeterProvider,
	) (generationRuntime, error) {
		return generation, nil
	}
	deps.newWorker = func(documentkafka.Settings, documentkafka.GenerateDocument, *slog.Logger) (eventWorker, error) {
		return nil, failure
	}
	eventObserver, err := telemetry.NewEventObserver(
		discardLogger(), metricnoop.NewMeterProvider(), tracenoop.NewTracerProvider(), true,
	)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &runningService{}

	// when
	err = runtime.configureWorker(
		context.Background(),
		config.Events{Enabled: true, CAFile: caFile},
		8*1024*1024,
		discardLogger(),
		deps,
		eventObserver,
		dependencyObserver,
		propagation.TraceContext{},
		metadataReaderFunc(nil),
		metricnoop.NewMeterProvider(),
	)
	shutdownErr := runtime.shutdown(time.Second, 100*time.Millisecond)

	// then
	if !errors.Is(err, failure) || shutdownErr != nil || !generation.closed.Load() {
		t.Fatalf(
			"failure = %v, shutdown = %v, generation closed = %t",
			err,
			shutdownErr,
			generation.closed.Load(),
		)
	}
}

type metadataReaderFunc func(context.Context, string) ([]domain.StoredDocument, error)

func (function metadataReaderFunc) FindByPolicyNumber(
	ctx context.Context,
	policyNumber string,
) ([]domain.StoredDocument, error) {
	return function(ctx, policyNumber)
}

func (metadataReaderFunc) HasObjectKey(context.Context, string, string) (bool, error) {
	return false, nil
}

type contentReaderFunc func(context.Context, []byte) ([]byte, bool, error)

func (function contentReaderFunc) Read(
	ctx context.Context,
	stored []byte,
) ([]byte, bool, error) {
	return function(ctx, stored)
}

func TestObservedContentReader_RecordsOnlyObjectFetches(t *testing.T) {
	// given
	var output bytes.Buffer
	observer, err := telemetry.NewDependencyObserver(
		slog.New(slog.NewJSONHandler(&output, nil)),
		metricnoop.NewMeterProvider(),
		tracenoop.NewTracerProvider(),
	)
	if err != nil {
		t.Fatal(err)
	}
	reader := newObservedContentReader(
		contentReaderFunc(func(_ context.Context, stored []byte) ([]byte, bool, error) {
			if string(stored) == "inline" {
				return stored, true, nil
			}
			return nil, false, nil
		}),
		observer,
	)

	// when
	if _, present, readErr := reader.Read(
		context.Background(),
		[]byte("inline"),
	); readErr != nil ||
		!present {
		t.Fatalf("inline read = (%t, %v)", present, readErr)
	}

	// then
	if output.Len() != 0 {
		t.Fatalf("inline dependency signal = %s", output.Bytes())
	}

	// when
	if _, present, readErr := reader.Read(
		context.Background(),
		[]byte("2026/02/missing.pdf"),
	); readErr != nil || present {
		t.Fatalf("object read = (%t, %v)", present, readErr)
	}

	// then
	if !bytes.Contains(output.Bytes(), []byte(`"dependency":"object_store"`)) ||
		!bytes.Contains(
			output.Bytes(),
			[]byte(`"operation":"read_document","outcome":"error"`),
		) ||
		bytes.Contains(output.Bytes(), []byte("missing.pdf")) {
		t.Fatalf("object dependency signal = %s", output.Bytes())
	}
}

func newTestDependencyObserver(t *testing.T) *kittelemetry.DependencyObserver {
	t.Helper()
	observer, err := telemetry.NewDependencyObserver(
		discardLogger(),
		metricnoop.NewMeterProvider(),
		tracenoop.NewTracerProvider(),
	)
	if err != nil {
		t.Fatal(err)
	}
	return observer
}

type recordingTelemetry struct {
	shutdowns atomic.Int64
	meters    metric.MeterProvider
}

func (provider *recordingTelemetry) MeterProvider() metric.MeterProvider {
	if provider.meters != nil {
		return provider.meters
	}
	return metricnoop.NewMeterProvider()
}

func (*recordingTelemetry) TracerProvider() trace.TracerProvider {
	return tracenoop.NewTracerProvider()
}

func (*recordingTelemetry) HTTPPropagator() propagation.TextMapPropagator {
	return propagation.TraceContext{}
}

func (*recordingTelemetry) GRPCPropagator() propagation.TextMapPropagator {
	return propagation.TraceContext{}
}

func (provider *recordingTelemetry) Shutdown(context.Context) error {
	provider.shutdowns.Add(1)
	return nil
}

// dependencyReadiness returns the latest readiness gauge value per dependency name.
func dependencyReadiness(metrics metricdata.ResourceMetrics) map[string]int64 {
	readiness := map[string]int64{}
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			gauge, ok := recorded.Data.(metricdata.Gauge[int64])
			if recorded.Name != "insurance_hub.document.dependency.ready" || !ok {
				continue
			}
			for _, point := range gauge.DataPoints {
				dependency, _ := point.Attributes.Value(
					"insurance_hub.document.dependency",
				)
				readiness[dependency.AsString()] = point.Value
			}
		}
	}
	return readiness
}

// checkLimitedDependency passes its first checks, then fails every later one, as a dependency
// lost between its startup check and readiness would.
type checkLimitedDependency struct {
	passes  int64
	calls   atomic.Int64
	failure error
	closed  atomic.Bool
}

func (dependency *checkLimitedDependency) Check(context.Context) error {
	if dependency.calls.Add(1) > dependency.passes {
		return dependency.failure
	}
	return nil
}

func (dependency *checkLimitedDependency) Close() { dependency.closed.Store(true) }

type fakeManagedDependency struct {
	ready   *atomic.Bool
	failure error
	closed  atomic.Bool
}

type fakeGenerationRuntime struct {
	executions atomic.Int64
	checks     atomic.Int64
	closed     atomic.Bool
}

func (generation *fakeGenerationRuntime) Execute(
	context.Context,
	domain.PolicyRegistration,
) (application.GenerationResult, error) {
	generation.executions.Add(1)
	return application.GenerationResult{}, nil
}

func (generation *fakeGenerationRuntime) Check(context.Context) error {
	generation.checks.Add(1)
	return nil
}

func (generation *fakeGenerationRuntime) Close() { generation.closed.Store(true) }

type fakeEventWorker struct {
	preflighted atomic.Bool
	started     atomic.Bool
	shutdown    atomic.Bool
}

type delayedAssignmentWorker struct {
	delay    time.Duration
	assigned atomic.Bool
}

func (*delayedAssignmentWorker) Preflight(context.Context) error { return nil }

func (worker *delayedAssignmentWorker) Check(ctx context.Context) error {
	if worker.assigned.Load() {
		return nil
	}
	timer := time.NewTimer(worker.delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		worker.assigned.Store(true)
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (*delayedAssignmentWorker) Run(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

func (*delayedAssignmentWorker) Shutdown(context.Context) error { return nil }

func (worker *fakeEventWorker) Preflight(context.Context) error {
	worker.preflighted.Store(true)
	return nil
}

func (*fakeEventWorker) Check(context.Context) error { return nil }

func (worker *fakeEventWorker) Run(ctx context.Context) error {
	worker.started.Store(true)
	<-ctx.Done()
	return nil
}

func (worker *fakeEventWorker) Shutdown(context.Context) error {
	worker.shutdown.Store(true)
	return nil
}

func (dependency *fakeManagedDependency) Check(context.Context) error {
	if !dependency.ready.Load() {
		return dependency.failure
	}
	return nil
}

func (dependency *fakeManagedDependency) Close() { dependency.closed.Store(true) }

func testConfig() config.Config {
	identity := config.DevelopmentIdentity(config.DefaultServiceName)
	return config.Config{
		Runtime: kitconfig.Runtime{
			RequestTimeout:  100 * time.Millisecond,
			ProbeTimeout:    100 * time.Millisecond,
			ShutdownTimeout: 10 * time.Second,
			LogLevel:        slog.LevelInfo,
		},
		GRPC: kitconfig.GRPC{MaxReceiveBytes: 1024 * 1024, MaxSendBytes: 1024 * 1024},
		HTTPServer: kitconfig.HTTPServer{
			ReadHeaderTimeout: 100 * time.Millisecond,
			ReadTimeout:       200 * time.Millisecond,
			WriteTimeout:      200 * time.Millisecond,
			IdleTimeout:       time.Second,
		},
		Telemetry: kitconfig.Telemetry{
			Identity: identity.Identity, ExporterTimeout: 50 * time.Millisecond,
		},
		ServiceName: config.DefaultServiceName,
		GRPCAddress: mustAddress("127.0.0.1:0"), HTTPAddress: mustAddress("127.0.0.1:0"),
		HealthAddress: mustAddress("127.0.0.1:0"), HTTPMaxHeaderBytes: 16 * 1024,
		HTTPMaxBodyBytes: 4 * 1024, HTTPMaxResponseBytes: 24 * 1024 * 1024,
		Database: config.Database{
			MaxConnections: 1, ConnectTimeout: time.Second,
			AcquireTimeout: time.Second, QueryTimeout: time.Second,
		},
		StartupTimeout: time.Second, MaximumDocumentBytes: 8 * 1024 * 1024,
		MaximumResponseBytes: 16 * 1024 * 1024, MaximumConcurrentLookups: 2,
	}
}

func mustAddress(value string) config.Address {
	address, err := kitconfig.ParseAddress("test", value)
	if err != nil {
		panic(err)
	}
	return address
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

func receiveString(t *testing.T, values <-chan string) string {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(time.Second):
		t.Fatal("listener address not received")
		return ""
	}
}

func waitForHTTPStatus(
	t *testing.T,
	client *http.Client,
	endpoint string,
	want int,
) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get(endpoint)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == want {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s did not return %d", endpoint, want)
}

func assertResponse(t *testing.T, response *http.Response, status int, body string) {
	t.Helper()
	defer func() { _ = response.Body.Close() }()
	actual, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status || strings.TrimSpace(string(actual)) != body {
		t.Fatalf(
			"response = (%d, %q), want (%d, %q)",
			response.StatusCode,
			actual,
			status,
			body,
		)
	}
}
