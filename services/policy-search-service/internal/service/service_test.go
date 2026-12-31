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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	kitconfig "github.com/igor-baiborodine/insurance-hub/libs/servicekit/config"
	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	policysearchv1 "github.com/igor-baiborodine/insurance-hub/services/policy-search-service/gen/policysearch/v1"
	"github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/config"
	"github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/domain"
	policykafka "github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/kafka"
)

func TestRun_ProductionCompositionUsesActualRPCListenerAndGeneratedGateway(t *testing.T) {
	dateFrom, _ := domain.ParseDate("2026-01-02")
	query := &fakeQuery{policies: []domain.Policy{{
		Number: "POL-1", DateFrom: &dateFrom, PolicyHolder: "Synthetic Person",
	}}}
	settings := testConfig(t)
	deps, addresses := testDependencies(query)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- run(ctx, settings, discardLogger(), deps) }()
	grpcAddress := receiveString(t, addresses)
	httpAddress := receiveString(t, addresses)
	healthAddress := receiveString(t, addresses)
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusOK)

	request, err := http.NewRequest(
		http.MethodGet,
		"http://"+httpAddress+`/policies?q=holder%3A%22Synthetic+Person%22&q=ignored`,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer private")
	request.Header.Set("Grpc-Metadata-Principal", "forged")
	response, err := (&http.Client{Timeout: time.Second}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	assertResponse(
		t,
		response,
		http.StatusOK,
		`{"policies":[{"number":"POL-1","dateFrom":"2026-01-02","policyHolder":"Synthetic Person"}]}`,
	)
	if got := query.lastQuery(); got != `holder:"Synthetic Person"` {
		t.Fatalf("query = %q", got)
	}
	for _, key := range []string{"authorization", "principal", "forwarded", "x-forwarded-for"} {
		if values := query.lastMetadata().Get(key); len(values) != 0 {
			t.Errorf("metadata %s escaped: %v", key, values)
		}
	}

	connection, err := grpc.NewClient(
		grpcAddress,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	client := policysearchv1.NewPolicySearchServiceClient(connection)
	direct, err := client.SearchPolicies(
		context.Background(),
		&policysearchv1.SearchPoliciesRequest{Q: proto.String("direct")},
	)
	if err != nil || len(direct.GetPolicies()) != 1 {
		t.Fatalf("direct RPC = (%v, %v)", direct, err)
	}
	_, err = client.SearchPolicies(
		context.Background(),
		&policysearchv1.SearchPoliciesRequest{},
	)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("absent q status = %v", status.Code(err))
	}
	_ = connection.Close()

	missing, err := http.Get("http://" + httpAddress + "/policies")
	if err != nil {
		t.Fatal(err)
	}
	assertResponse(
		t,
		missing,
		http.StatusBadRequest,
		`{"message":"Required QueryValue [q] not specified","path":"/queryText","_links":{"self":{"href":"/policies","templated":false}}}`,
	)

	cancel()
	if err := receiveError(t, result); err != nil {
		t.Fatalf("run = %v", err)
	}
	if !query.closed {
		t.Error("Elasticsearch idle connections were not closed")
	}
}

func TestRun_LogsStartupAndDrainsInFlightHTTPRequest(t *testing.T) {
	// given
	started := make(chan struct{})
	release := make(chan struct{})
	query := &fakeQuery{search: func(context.Context, string) ([]domain.Policy, error) {
		close(started)
		<-release
		return nil, nil
	}}
	settings := testConfig(t)
	deps, addresses := testDependencies(query)
	var logs bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- run(ctx, settings, slog.New(slog.NewJSONHandler(&logs, nil)), deps) }()
	grpcAddress := receiveString(t, addresses)
	httpAddress := receiveString(t, addresses)
	healthAddress := receiveString(t, addresses)
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusOK)
	responses := make(chan *http.Response, 1)
	go func() {
		response, err := (&http.Client{Timeout: 2 * time.Second}).Get(
			"http://" + httpAddress + "/policies?q=drain",
		)
		if err != nil {
			close(responses)
			return
		}
		responses <- response
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("in-flight search did not start")
	}

	// when
	cancel()
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusServiceUnavailable)
	close(release)

	// then
	select {
	case response, ok := <-responses:
		if !ok {
			t.Fatal("in-flight HTTP request failed during drain")
		}
		assertResponse(t, response, http.StatusOK, `{}`)
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight HTTP request did not drain")
	}
	if err := receiveError(t, result); err != nil {
		t.Fatalf("run = %v", err)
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

func TestRun_ReadinessTracksElasticsearchAndRecovers(t *testing.T) {
	query := &fakeQuery{}
	settings := testConfig(t)
	deps, addresses := testDependencies(query)
	connection := newStatefulConnection(connectivity.Ready)
	deps.newConnection = func(string, telemetryProvider, config.Config) (gatewayConnection, error) {
		return connection, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- run(ctx, settings, discardLogger(), deps) }()
	_ = receiveString(t, addresses)
	_ = receiveString(t, addresses)
	healthAddress := receiveString(t, addresses)
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusOK)
	query.setCheckError(errors.New("dependency unavailable"))
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusServiceUnavailable)
	query.setCheckError(nil)
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusOK)
	connection.setState(connectivity.TransientFailure)
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusServiceUnavailable)
	connection.setState(connectivity.Ready)
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusOK)
	cancel()
	if err := receiveError(t, result); err != nil {
		t.Fatalf("run = %v", err)
	}
}

func TestRun_FailsStartupWhenElasticsearchIsUnavailableAndCleansUp(t *testing.T) {
	query := &fakeQuery{checkErr: errors.New("private dependency diagnostic")}
	settings := testConfig(t)
	deps, _ := testDependencies(query)
	err := run(context.Background(), settings, discardLogger(), deps)
	if err == nil || !strings.Contains(err.Error(), "Elasticsearch not ready") {
		t.Fatalf("run error = %v", err)
	}
	if !query.closed {
		t.Error("query runtime not closed after startup failure")
	}
}

func TestRun_DisabledWorkersAcquireNoEventResources(t *testing.T) {
	// given
	settings := testConfig(t)
	deps, _ := testDependencies(&fakeQuery{checkErr: errors.New("stop after composition")})
	deps.newProjection = func(config.Elasticsearch, *kittelemetry.DependencyObserver) (projectionRuntime, error) {
		t.Fatal("disabled mode constructed the writer client")
		return nil, nil
	}
	deps.newWorker = func(policykafka.Settings, policykafka.ProjectPolicy, *slog.Logger) (eventWorker, error) {
		t.Fatal("disabled mode constructed a Kafka client")
		return nil, nil
	}

	// when
	_ = run(context.Background(), settings, discardLogger(), deps)
}

func TestRun_EventWorkerGaugeUsesConfiguredMode(t *testing.T) {
	for _, test := range []struct {
		name    string
		enabled bool
		want    int64
	}{
		{name: "disabled", enabled: false, want: 0},
		{name: "enabled", enabled: true, want: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			// given
			reader := sdkmetric.NewManualReader()
			meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
			t.Cleanup(func() { _ = meterProvider.Shutdown(context.Background()) })
			provider := &workerMetricTelemetryProvider{
				meterProvider:  meterProvider,
				tracerProvider: tracenoop.NewTracerProvider(),
			}
			settings := testConfig(t)
			settings.Events.Enabled = test.enabled
			deps, _ := testDependencies(&fakeQuery{})
			deps.newTelemetry = func(
				context.Context,
				string,
				config.Telemetry,
			) (telemetryProvider, error) {
				return provider, nil
			}
			deps.newQuery = func(
				config.Elasticsearch,
				*kittelemetry.DependencyObserver,
			) (queryRuntime, error) {
				return nil, errors.New("stop after event observer")
			}

			// when
			err := run(context.Background(), settings, discardLogger(), deps)

			// then
			if err == nil ||
				!strings.Contains(err.Error(), "stop after event observer") {
				t.Fatalf("run error = %v", err)
			}
			assertWorkerEnabledMetrics(t, reader, map[string]int64{
				"registered": test.want,
				"terminated": test.want,
			})
		})
	}
}

func TestRun_EnabledWorkersStartReadinessAndBoundedShutdown(t *testing.T) {
	// given
	settings := testConfig(t)
	settings.Events = config.Events{
		Enabled:         true,
		Brokers:         []string{"kafka.example:9093"},
		Group:           "policy-search-service",
		RegisteredTopic: "policy-registered-service-test",
		TerminatedTopic: "policy-terminated-service-test",
		CAFile:          writeTestCA(t),
		Writer:          settings.Elasticsearch,
	}
	deps, addresses := testDependencies(&fakeQuery{})
	projection := &fakeProjectionRuntime{}
	deps.newProjection = func(config.Elasticsearch, *kittelemetry.DependencyObserver) (projectionRuntime, error) {
		return projection, nil
	}
	var workerSettings []policykafka.Settings
	workers := []*fakeEventWorker{{}, {}}
	deps.newWorker = func(
		settings policykafka.Settings,
		_ policykafka.ProjectPolicy,
		_ *slog.Logger,
	) (eventWorker, error) {
		workerSettings = append(workerSettings, settings)
		return workers[len(workerSettings)-1], nil
	}
	var preflightSettings policykafka.Settings
	var preflightTopics []string
	preflightCalls := 0
	deps.preflight = func(
		_ context.Context,
		settings policykafka.Settings,
		topics []string,
	) error {
		preflightCalls++
		preflightSettings, preflightTopics = settings, topics
		for _, worker := range workers {
			if worker.isConnected() {
				t.Error("a worker connected before the group preflight")
			}
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)

	// when
	go func() { result <- run(ctx, settings, discardLogger(), deps) }()
	_ = receiveString(t, addresses)
	_ = receiveString(t, addresses)
	healthAddress := receiveString(t, addresses)
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusOK)
	cancel()
	if err := receiveError(t, result); err != nil {
		t.Fatal(err)
	}

	// then
	if len(workerSettings) != 2 ||
		workerSettings[0].ClientID != "policy-registered-listener" ||
		workerSettings[0].EventType != "registered" ||
		workerSettings[0].Topic != settings.Events.RegisteredTopic ||
		workerSettings[1].ClientID != "policy-terminated-listener" ||
		workerSettings[1].EventType != "terminated" ||
		workerSettings[1].Topic != settings.Events.TerminatedTopic ||
		workerSettings[0].Propagator == nil || workerSettings[0].Observe == nil ||
		workerSettings[0].CommitFailure == nil || workerSettings[1].CommitFailure == nil {
		t.Fatalf("worker settings = %+v", workerSettings)
	}
	if preflightCalls != 1 || preflightSettings.Group != "policy-search-service" ||
		strings.Join(preflightSettings.Brokers, ",") != "kafka.example:9093" ||
		len(preflightSettings.CACert) == 0 ||
		!slices.Equal(preflightTopics, []string{
			settings.Events.RegisteredTopic,
			settings.Events.TerminatedTopic,
		}) {
		t.Fatalf(
			"preflight = calls:%d settings:%+v topics:%v",
			preflightCalls,
			preflightSettings,
			preflightTopics,
		)
	}
	for _, worker := range workers {
		started, stopped := worker.lifecycle()
		if !worker.isConnected() || !started || !stopped {
			t.Errorf("worker lifecycle = started:%t stopped:%t", started, stopped)
		}
	}
	if !projection.closed {
		t.Error("projection client remained open")
	}
}

func TestRun_RecordsDependencyReadiness(t *testing.T) {
	// given
	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = meterProvider.Shutdown(context.Background()) })
	settings := testConfig(t)
	settings.Events = config.Events{
		Enabled:         true,
		Brokers:         []string{"kafka.example:9093"},
		Group:           "policy-search-service",
		RegisteredTopic: "policy-registered-service-test",
		TerminatedTopic: "policy-terminated-service-test",
		CAFile:          writeTestCA(t),
		Writer:          settings.Elasticsearch,
	}
	deps, addresses := testDependencies(&fakeQuery{})
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return &workerMetricTelemetryProvider{
			meterProvider:  meterProvider,
			tracerProvider: tracenoop.NewTracerProvider(),
		}, nil
	}
	projection := &fakeProjectionRuntime{}
	deps.newProjection = func(config.Elasticsearch, *kittelemetry.DependencyObserver) (projectionRuntime, error) {
		return projection, nil
	}
	workers := []*fakeEventWorker{{}, {}}
	created := 0
	deps.newWorker = func(policykafka.Settings, policykafka.ProjectPolicy, *slog.Logger) (eventWorker, error) {
		created++
		return workers[created-1], nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- run(ctx, settings, discardLogger(), deps) }()
	_ = receiveString(t, addresses)
	_ = receiveString(t, addresses)
	healthAddress := receiveString(t, addresses)
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusOK)
	healthy := dependencyReadiness(t, reader)

	// when the projection writer withdraws, then recovers and the termination worker withdraws
	projection.setCheckError(errors.New("private writer diagnostic"))
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusServiceUnavailable)
	writerWithdrawn := dependencyReadiness(t, reader)
	projection.setCheckError(nil)
	workers[1].setCheckError(errors.New("private worker diagnostic"))
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusServiceUnavailable)
	workerWithdrawn := dependencyReadiness(t, reader)
	cancel()
	if err := receiveError(t, result); err != nil {
		t.Fatal(err)
	}

	// then each withdrawal names its boundary; later checks keep their last value
	for _, test := range []struct {
		name string
		got  map[string]int64
		want string
	}{
		{"healthy", healthy, "map[elasticsearch:1 gateway:1 registration:1 termination:1]"},
		{"writer withdrawn", writerWithdrawn, "map[elasticsearch:0 gateway:1 registration:1 termination:1]"},
		{"worker withdrawn", workerWithdrawn, "map[elasticsearch:1 gateway:1 registration:1 termination:0]"},
	} {
		if fmt.Sprint(test.got) != test.want {
			t.Errorf(
				"%s dependency readiness = %v, want %s",
				test.name,
				test.got,
				test.want,
			)
		}
	}
}

func TestRun_FailedGroupPreflightRefusesStartupBeforeAnyWorkerConnects(t *testing.T) {
	// given
	settings := testConfig(t)
	settings.Events = config.Events{
		Enabled:         true,
		Brokers:         []string{"kafka.example:9093"},
		Group:           "policy-search-service",
		RegisteredTopic: "policy-registered-service-test",
		TerminatedTopic: "policy-terminated-service-test",
		CAFile:          writeTestCA(t),
		Writer:          settings.Elasticsearch,
	}
	deps, _ := testDependencies(&fakeQuery{})
	projection := &fakeProjectionRuntime{}
	deps.newProjection = func(config.Elasticsearch, *kittelemetry.DependencyObserver) (projectionRuntime, error) {
		return projection, nil
	}
	workers := []*fakeEventWorker{{}, {}}
	created := 0
	deps.newWorker = func(policykafka.Settings, policykafka.ProjectPolicy, *slog.Logger) (eventWorker, error) {
		created++
		return workers[created-1], nil
	}
	refused := errors.New("preflight policy event workers: group is not inactive SENTINEL")
	deps.preflight = func(context.Context, policykafka.Settings, []string) error { return refused }
	var logs bytes.Buffer

	// when
	err := run(context.Background(), settings, slog.New(slog.NewTextHandler(&logs, nil)), deps)

	// then
	if !errors.Is(err, refused) {
		t.Fatalf("run error = %v, want the preflight refusal", err)
	}
	for _, worker := range workers {
		started, _ := worker.lifecycle()
		if worker.isConnected() || started {
			t.Fatalf("worker connected:%t started:%t after a failed preflight",
				worker.isConnected(), started)
		}
	}
	// The caller logs the returned failure once as "service failed".
	if output := logs.String(); strings.Contains(output, "level=ERROR") ||
		strings.Contains(output, "SENTINEL") {
		t.Fatalf("startup logs = %q, want no failure line before the caller's", output)
	}
	if !projection.closed {
		t.Error("projection client remained open")
	}
}

func TestRun_UsesStartupBudgetForInitialWorkerAssignment(t *testing.T) {
	// given
	settings := testConfig(t)
	settings.Events = config.Events{
		Enabled:         true,
		Brokers:         []string{"kafka.example:9093"},
		Group:           "policy-search-service",
		RegisteredTopic: "policy-registered-service-test",
		TerminatedTopic: "policy-terminated-service-test",
		CAFile:          writeTestCA(t),
		Writer:          settings.Elasticsearch,
	}
	settings.ProbeTimeout = 25 * time.Millisecond
	settings.StartupTimeout = time.Second
	deps, addresses := testDependencies(&fakeQuery{})
	deps.newProjection = func(config.Elasticsearch, *kittelemetry.DependencyObserver) (projectionRuntime, error) {
		return &fakeProjectionRuntime{}, nil
	}
	worker := &delayedAssignmentWorker{delay: 100 * time.Millisecond}
	deps.newWorker = func(policykafka.Settings, policykafka.ProjectPolicy, *slog.Logger) (eventWorker, error) {
		return worker, nil
	}
	deps.preflight = func(context.Context, policykafka.Settings, []string) error { return nil }
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	started := time.Now()
	go func() { result <- run(ctx, settings, discardLogger(), deps) }()
	_ = receiveString(t, addresses)
	_ = receiveString(t, addresses)
	healthAddress := receiveString(t, addresses)

	// when
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusOK)

	// then
	if elapsed := time.Since(started); elapsed < worker.delay {
		t.Fatalf(
			"service became ready after %s, before assignment delay %s",
			elapsed,
			worker.delay,
		)
	}
	cancel()
	if err := receiveError(t, result); err != nil {
		t.Fatal(err)
	}
}

func TestRun_EnabledWorkersRejectEmptyKafkaCAFile(t *testing.T) {
	// given
	settings := testConfig(t)
	emptyCA := t.TempDir() + "/ca.crt"
	if err := os.WriteFile(emptyCA, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	settings.Events = config.Events{
		Enabled:         true,
		Brokers:         []string{"kafka.example:9093"},
		Group:           "policy-search-service",
		RegisteredTopic: "policy-registered-service-test",
		TerminatedTopic: "policy-terminated-service-test",
		CAFile:          emptyCA,
		Writer:          settings.Elasticsearch,
	}
	deps, _ := testDependencies(&fakeQuery{})
	deps.newProjection = func(config.Elasticsearch, *kittelemetry.DependencyObserver) (projectionRuntime, error) {
		t.Fatal("empty Kafka CA constructed the writer client")
		return nil, nil
	}

	// when
	err := run(context.Background(), settings, discardLogger(), deps)

	// then
	if err == nil || !strings.Contains(err.Error(), "empty certificate") {
		t.Fatalf("run error = %v", err)
	}
}

func TestRun_PartialWorkerStartupPreservesFailureAndCleansResources(t *testing.T) {
	// given
	settings := testConfig(t)
	settings.Events = config.Events{
		Enabled:         true,
		Brokers:         []string{"kafka.example:9093"},
		Group:           "policy-search-service",
		RegisteredTopic: "policy-registered-service-test",
		TerminatedTopic: "policy-terminated-service-test",
		CAFile:          writeTestCA(t),
		Writer:          settings.Elasticsearch,
	}
	deps, _ := testDependencies(&fakeQuery{})
	projection := &fakeProjectionRuntime{}
	deps.newProjection = func(config.Elasticsearch, *kittelemetry.DependencyObserver) (projectionRuntime, error) {
		return projection, nil
	}
	first := &fakeEventWorker{}
	failure := errors.New("construct terminated worker")
	created := 0
	deps.newWorker = func(
		policykafka.Settings,
		policykafka.ProjectPolicy,
		*slog.Logger,
	) (eventWorker, error) {
		created++
		if created == 2 {
			return nil, failure
		}
		return first, nil
	}

	// when
	err := run(context.Background(), settings, discardLogger(), deps)

	// then
	if !errors.Is(err, failure) {
		t.Fatalf("run error = %v, want original worker failure", err)
	}
	_, stopped := first.lifecycle()
	if !stopped || !projection.closed {
		t.Fatalf(
			"partial cleanup = worker stopped:%t projection closed:%t",
			stopped,
			projection.closed,
		)
	}
}

func TestRun_PartialBindFailureClosesEarlierListeners(t *testing.T) {
	query := &fakeQuery{}
	settings := testConfig(t)
	deps, _ := testDependencies(query)
	bindFailure := errors.New("management bind failed")
	var listeners []net.Listener
	deps.listen = func(network, address string) (net.Listener, error) {
		if len(listeners) == 2 {
			return nil, bindFailure
		}
		listener, err := net.Listen(network, address)
		if err == nil {
			listeners = append(listeners, listener)
		}
		return listener, err
	}
	err := run(context.Background(), settings, discardLogger(), deps)
	if !errors.Is(err, bindFailure) {
		t.Fatalf("run error = %v", err)
	}
	for _, listener := range listeners {
		if _, err := listener.Accept(); !errors.Is(err, net.ErrClosed) {
			t.Errorf("listener remained open: %v", err)
		}
	}
}

func TestRun_ForcesStalledSearchWithinShutdownBudget(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	query := &fakeQuery{search: func(context.Context, string) ([]domain.Policy, error) {
		close(started)
		<-release
		return nil, nil
	}}
	settings := testConfig(t)
	settings.RequestTimeout = 50 * time.Millisecond
	settings.ShutdownTimeout = 200 * time.Millisecond
	settings.ExporterTimeout = 50 * time.Millisecond
	deps, addresses := testDependencies(query)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { result <- run(ctx, settings, discardLogger(), deps) }()
	_ = receiveString(t, addresses)
	httpAddress := receiveString(t, addresses)
	healthAddress := receiveString(t, addresses)
	waitForHTTPStatus(t, "http://"+healthAddress+"/readyz", http.StatusOK)
	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		response, err := http.Get("http://" + httpAddress + "/policies?q=stall")
		if err == nil {
			_ = response.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("stalled search did not start")
	}
	shutdownStarted := time.Now()
	cancel()
	err := receiveError(t, result)
	elapsed := time.Since(shutdownStarted)
	close(release)
	if elapsed > settings.ShutdownTimeout+150*time.Millisecond {
		t.Errorf("shutdown took %v, budget %v", elapsed, settings.ShutdownTimeout)
	}
	if err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Errorf("forced shutdown error = %v", err)
	}
	select {
	case <-requestDone:
	case <-time.After(time.Second):
		t.Error("HTTP request remained blocked after forced shutdown")
	}
}

type fakeQuery struct {
	mu        sync.Mutex
	policies  []domain.Policy
	queries   []string
	metadata  metadata.MD
	search    func(context.Context, string) ([]domain.Policy, error)
	searchErr error
	checkErr  error
	closed    bool
}

type fakeProjectionRuntime struct {
	mu       sync.Mutex
	checkErr error
	closed   bool
}

func (*fakeProjectionRuntime) ProjectPolicy(context.Context, application.PolicyEvent) error {
	return nil
}

func (projection *fakeProjectionRuntime) Check(context.Context) error {
	projection.mu.Lock()
	defer projection.mu.Unlock()
	return projection.checkErr
}

func (projection *fakeProjectionRuntime) setCheckError(err error) {
	projection.mu.Lock()
	projection.checkErr = err
	projection.mu.Unlock()
}

func (projection *fakeProjectionRuntime) CloseIdleConnections() {
	projection.mu.Lock()
	projection.closed = true
	projection.mu.Unlock()
}

type fakeEventWorker struct {
	mu        sync.Mutex
	connected bool
	started   bool
	stopped   bool
	checkErr  error
}

func (worker *fakeEventWorker) Connect() error {
	worker.mu.Lock()
	worker.connected = true
	worker.mu.Unlock()
	return nil
}

func (worker *fakeEventWorker) isConnected() bool {
	worker.mu.Lock()
	defer worker.mu.Unlock()
	return worker.connected
}

func (worker *fakeEventWorker) Check(context.Context) error {
	worker.mu.Lock()
	defer worker.mu.Unlock()
	return worker.checkErr
}

func (worker *fakeEventWorker) setCheckError(err error) {
	worker.mu.Lock()
	worker.checkErr = err
	worker.mu.Unlock()
}

func (worker *fakeEventWorker) Run(ctx context.Context) error {
	worker.mu.Lock()
	worker.started = true
	worker.mu.Unlock()
	<-ctx.Done()
	return nil
}

func (worker *fakeEventWorker) Shutdown(context.Context) error {
	worker.mu.Lock()
	worker.stopped = true
	worker.mu.Unlock()
	return nil
}

func (worker *fakeEventWorker) lifecycle() (bool, bool) {
	worker.mu.Lock()
	defer worker.mu.Unlock()
	return worker.started, worker.stopped
}

type delayedAssignmentWorker struct {
	delay    time.Duration
	assigned atomic.Bool
}

func (*delayedAssignmentWorker) Connect() error { return nil }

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

func writeTestCA(t *testing.T) string {
	t.Helper()
	path := t.TempDir() + "/ca.crt"
	if err := os.WriteFile(path, []byte("test CA"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (query *fakeQuery) SearchPolicies(ctx context.Context, value string) ([]domain.Policy, error) {
	query.mu.Lock()
	query.queries = append(query.queries, value)
	query.metadata, _ = metadata.FromIncomingContext(ctx)
	search := query.search
	policies, err := query.policies, query.searchErr
	query.mu.Unlock()
	if search != nil {
		return search(ctx, value)
	}
	return policies, err
}

func (query *fakeQuery) Check(context.Context) error {
	query.mu.Lock()
	defer query.mu.Unlock()
	return query.checkErr
}

func (query *fakeQuery) CloseIdleConnections() {
	query.mu.Lock()
	query.closed = true
	query.mu.Unlock()
}

func (query *fakeQuery) setCheckError(err error) {
	query.mu.Lock()
	query.checkErr = err
	query.mu.Unlock()
}

func (query *fakeQuery) lastQuery() string {
	query.mu.Lock()
	defer query.mu.Unlock()
	return query.queries[len(query.queries)-1]
}

func (query *fakeQuery) lastMetadata() metadata.MD {
	query.mu.Lock()
	defer query.mu.Unlock()
	return query.metadata.Copy()
}

func testDependencies(query queryRuntime) (dependencies, <-chan string) {
	deps := productionDependencies()
	addresses := make(chan string, 3)
	deps.listen = func(network, address string) (net.Listener, error) {
		listener, err := net.Listen(network, address)
		if err == nil {
			addresses <- listener.Addr().String()
		}
		return listener, err
	}
	deps.newQuery = func(config.Elasticsearch, *kittelemetry.DependencyObserver) (queryRuntime, error) {
		return query, nil
	}
	deps.preflight = func(context.Context, policykafka.Settings, []string) error { return nil }
	return deps, addresses
}

type workerMetricTelemetryProvider struct {
	meterProvider  *sdkmetric.MeterProvider
	tracerProvider trace.TracerProvider
}

func (provider *workerMetricTelemetryProvider) MeterProvider() metric.MeterProvider {
	return provider.meterProvider
}

func (provider *workerMetricTelemetryProvider) TracerProvider() trace.TracerProvider {
	return provider.tracerProvider
}

func (*workerMetricTelemetryProvider) HTTPPropagator() propagation.TextMapPropagator {
	return propagation.TraceContext{}
}

func (*workerMetricTelemetryProvider) GRPCPropagator() propagation.TextMapPropagator {
	return propagation.TraceContext{}
}

func (*workerMetricTelemetryProvider) Shutdown(context.Context) error { return nil }

// dependencyReadiness returns the latest readiness gauge value per dependency name.
func dependencyReadiness(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &metrics); err != nil {
		t.Fatal(err)
	}
	readiness := map[string]int64{}
	for _, scope := range metrics.ScopeMetrics {
		for _, recorded := range scope.Metrics {
			gauge, ok := recorded.Data.(metricdata.Gauge[int64])
			if recorded.Name != "insurance_hub.policy_search.dependency.ready" || !ok {
				continue
			}
			for _, point := range gauge.DataPoints {
				dependency, _ := point.Attributes.Value(
					"insurance_hub.policy_search.dependency",
				)
				readiness[dependency.AsString()] = point.Value
			}
		}
	}
	return readiness
}

func assertWorkerEnabledMetrics(
	t *testing.T,
	reader *sdkmetric.ManualReader,
	want map[string]int64,
) {
	t.Helper()
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &metrics); err != nil {
		t.Fatal(err)
	}
	got := make(map[string]int64, len(want))
	for _, scope := range metrics.ScopeMetrics {
		for _, measurement := range scope.Metrics {
			gauge, ok := measurement.Data.(metricdata.Gauge[int64])
			if !ok ||
				measurement.Name != "insurance_hub.policy_search.event.worker.enabled" {
				continue
			}
			for _, point := range gauge.DataPoints {
				eventType := ""
				for _, item := range point.Attributes.ToSlice() {
					if string(
						item.Key,
					) == "insurance_hub.policy_search.event.type" {
						eventType = item.Value.AsString()
					}
				}
				if _, expected := want[eventType]; !expected {
					t.Fatalf(
						"unexpected event-worker metric attributes = %v",
						point.Attributes,
					)
				}
				got[eventType] = point.Value
			}
		}
	}
	if len(got) != len(want) {
		t.Fatalf("event-worker enabled metrics = %v, want %v", got, want)
	}
	for eventType, expected := range want {
		if got[eventType] != expected {
			t.Errorf(
				"event-worker enabled metric %s = %d, want %d",
				eventType,
				got[eventType],
				expected,
			)
		}
	}
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	parse := func(name string) config.Address {
		address, err := kitconfig.ParseAddress(name, "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return address
	}
	return config.Config{
		Runtime: kitconfig.Runtime{
			RequestTimeout:  500 * time.Millisecond,
			ProbeTimeout:    100 * time.Millisecond,
			ShutdownTimeout: 2 * time.Second,
		},
		StartupTimeout: 5 * time.Second,
		GRPC:           kitconfig.GRPC{MaxReceiveBytes: 1048576, MaxSendBytes: 8388608},
		HTTPServer: kitconfig.HTTPServer{
			ReadHeaderTimeout: time.Second,
			ReadTimeout:       time.Second,
			WriteTimeout:      time.Second,
			IdleTimeout:       time.Second,
		},
		Telemetry:          config.Telemetry{ExporterTimeout: 200 * time.Millisecond},
		ServiceName:        "policy-search-service",
		HTTPAddress:        parse(kitconfig.EnvHTTPAddress),
		GRPCAddress:        parse(kitconfig.EnvGRPCAddress),
		HealthAddress:      parse(kitconfig.EnvHealthAddress),
		HTTPMaxHeaderBytes: kitconfig.DefaultHTTPMaxHeaderBytes,
		HTTPMaxBodyBytes:   kitconfig.DefaultHTTPMaxBodyBytes,
		Elasticsearch: config.Elasticsearch{
			URL:     "http://127.0.0.1:9200",
			Timeout: 5 * time.Second,
		},
	}
}

func waitForHTTPStatus(t *testing.T, target string, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		response, err := (&http.Client{Timeout: 200 * time.Millisecond}).Get(target)
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode == want {
				return
			}
		}
	}
	t.Fatalf("%s did not return %d", target, want)
}

func assertResponse(t *testing.T, response *http.Response, wantStatus int, wantBody string) {
	t.Helper()
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != wantStatus || strings.TrimSpace(string(body)) != wantBody {
		t.Fatalf(
			"response = (%d, %q), want (%d, %q)",
			response.StatusCode,
			body,
			wantStatus,
			wantBody,
		)
	}
}

func receiveString(t *testing.T, values <-chan string) string {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(time.Second):
		t.Fatal("listener address not reported")
		return ""
	}
}

func receiveError(t *testing.T, values <-chan error) error {
	t.Helper()
	select {
	case err := <-values:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("service did not stop")
		return nil
	}
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type statefulConnection struct {
	mu      sync.Mutex
	state   connectivity.State
	changed chan struct{}
}

func newStatefulConnection(state connectivity.State) *statefulConnection {
	return &statefulConnection{state: state, changed: make(chan struct{})}
}

func (*statefulConnection) Invoke(
	context.Context,
	string,
	any,
	any,
	...grpc.CallOption,
) error {
	return errors.New("unexpected RPC invocation")
}

func (*statefulConnection) NewStream(
	context.Context,
	*grpc.StreamDesc,
	string,
	...grpc.CallOption,
) (grpc.ClientStream, error) {
	return nil, errors.New("unexpected RPC stream")
}

func (*statefulConnection) Connect() {}

func (connection *statefulConnection) GetState() connectivity.State {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	return connection.state
}

func (connection *statefulConnection) WaitForStateChange(
	ctx context.Context,
	source connectivity.State,
) bool {
	connection.mu.Lock()
	if connection.state != source {
		connection.mu.Unlock()
		return true
	}
	changed := connection.changed
	connection.mu.Unlock()
	select {
	case <-changed:
		return true
	case <-ctx.Done():
		return false
	}
}

func (*statefulConnection) Close() error { return nil }

func (connection *statefulConnection) setState(state connectivity.State) {
	connection.mu.Lock()
	connection.state = state
	close(connection.changed)
	connection.changed = make(chan struct{})
	connection.mu.Unlock()
}
