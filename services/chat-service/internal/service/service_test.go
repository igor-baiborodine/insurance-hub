package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gorilla "github.com/gorilla/websocket"
	kitconfig "github.com/igor-baiborodine/insurance-hub/libs/servicekit/config"
	"github.com/igor-baiborodine/insurance-hub/libs/servicekit/health"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/igor-baiborodine/insurance-hub/services/chat-service/internal/chat"
	"github.com/igor-baiborodine/insurance-hub/services/chat-service/internal/config"
	chatwebsocket "github.com/igor-baiborodine/insurance-hub/services/chat-service/internal/websocket"
)

func TestRun_ServesManagementAndExactChatWebSocket(t *testing.T) {
	// given
	settings := testConfig(t)
	deps := productionDependencies()
	addresses := make(chan string, 2)
	originalListen := deps.listen
	deps.listen = func(network, address string) (net.Listener, error) {
		listener, err := originalListen(network, address)
		if err == nil {
			addresses <- listener.Addr().String()
		}
		return listener, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	var registry *ConnectionRegistry
	deps.newRegistry = func() connectionLifecycle {
		registry = NewConnectionRegistry()
		return registry
	}

	var logs bytes.Buffer

	// when
	go func() { result <- run(ctx, settings, slog.New(slog.NewJSONHandler(&logs, nil)), deps) }()
	businessAddress := receiveString(t, addresses)
	managementAddress := receiveString(t, addresses)
	client := &http.Client{Timeout: time.Second}

	// then
	waitForResponse(t, client, "http://"+managementAddress+"/readyz", http.StatusOK, "ready\n")
	waitForResponse(t, client, "http://"+managementAddress+"/livez", http.StatusOK, "live\n")
	waitForResponse(
		t,
		client,
		"http://"+businessAddress+"/ws/chat/main",
		http.StatusNotFound,
		"404 page not found\n",
	)
	waitForStatus(
		t,
		client,
		"http://"+businessAddress+"/ws/chat/main/test",
		http.StatusBadRequest,
	)
	alice := dialWebSocket(t, businessAddress, "/ws/chat/main/alice")
	bob := dialWebSocket(t, businessAddress, "/ws/chat/Main/bob")
	assertWebSocketText(t, alice, "<p>[bob] Joined!</p>")
	if err := bob.WriteMessage(gorilla.TextMessage, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	assertWebSocketText(t, alice, "hello")
	cancel()
	assertWebSocketClose(t, alice, gorilla.CloseGoingAway)
	assertWebSocketClose(t, bob, gorilla.CloseGoingAway)
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("service did not stop")
	}
	registry.mutex.Lock()
	remaining := len(registry.connections)
	registry.mutex.Unlock()
	if remaining != 0 {
		t.Fatalf("registered connections after shutdown = %d", remaining)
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
	if len(startups) != 1 || startups[0]["http_address"] != businessAddress ||
		startups[0]["health_address"] != managementAddress {
		t.Errorf("startup records = %v", startups)
	}
}

func TestRun_ManagementAcquisitionFailureCleansUpBusinessListener(t *testing.T) {
	// given
	settings := testConfig(t)
	deps := productionDependencies()
	provider := &recordingProvider{}
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return provider, nil
	}
	listener := &recordingListener{}
	calls := 0
	listenErr := errors.New("management listen failed")
	deps.listen = func(string, string) (net.Listener, error) {
		calls++
		if calls == 1 {
			return listener, nil
		}
		return nil, listenErr
	}

	// when
	err := run(context.Background(), settings, discardLogger(), deps)

	// then
	if !errors.Is(err, listenErr) {
		t.Fatalf("run error = %v", err)
	}
	if listener.closed.Load() != 1 || provider.shutdowns.Load() != 1 {
		t.Errorf(
			"cleanup = listener %d, telemetry %d",
			listener.closed.Load(),
			provider.shutdowns.Load(),
		)
	}
}

func TestRun_TelemetryAcquisitionFailureStopsComposition(t *testing.T) {
	// given
	settings := testConfig(t)
	deps := productionDependencies()
	telemetryErr := errors.New("telemetry initialization failed")
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return nil, telemetryErr
	}
	deps.newHealth = func(time.Duration, health.Check) (*health.State, error) {
		t.Fatal("health acquired after telemetry failure")
		return nil, nil
	}

	// when
	err := run(context.Background(), settings, discardLogger(), deps)

	// then
	if !errors.Is(err, telemetryErr) {
		t.Fatalf("run error = %v", err)
	}
}

func TestRun_ObserverAcquisitionFailureCleansUpTelemetry(t *testing.T) {
	// given
	settings := testConfig(t)
	deps := productionDependencies()
	provider := &recordingProvider{}
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return provider, nil
	}
	observerErr := errors.New("observer initialization failed")
	deps.newObserver = func(
		*slog.Logger,
		metric.MeterProvider,
		trace.TracerProvider,
	) (telemetryObserver, error) {
		return nil, observerErr
	}
	deps.newHealth = func(time.Duration, health.Check) (*health.State, error) {
		t.Fatal("health acquired after observer failure")
		return nil, nil
	}

	// when
	err := run(context.Background(), settings, discardLogger(), deps)

	// then
	if !errors.Is(err, observerErr) || provider.shutdowns.Load() != 1 {
		t.Fatalf("run error = %v, telemetry shutdowns = %d", err, provider.shutdowns.Load())
	}
}

func TestRun_HealthAcquisitionFailureCleansUpTelemetry(t *testing.T) {
	// given
	settings := testConfig(t)
	deps := productionDependencies()
	provider := &recordingProvider{}
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return provider, nil
	}
	healthErr := errors.New("health initialization failed")
	deps.newHealth = func(time.Duration, health.Check) (*health.State, error) {
		return nil, healthErr
	}
	deps.listen = func(string, string) (net.Listener, error) {
		t.Fatal("listener acquired after health failure")
		return nil, nil
	}

	// when
	err := run(context.Background(), settings, discardLogger(), deps)

	// then
	if !errors.Is(err, healthErr) || provider.shutdowns.Load() != 1 {
		t.Fatalf("run error = %v, telemetry shutdowns = %d", err, provider.shutdowns.Load())
	}
}

func TestRun_BusinessAcquisitionFailureCleansUpTelemetry(t *testing.T) {
	// given
	settings := testConfig(t)
	deps := productionDependencies()
	provider := &recordingProvider{}
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return provider, nil
	}
	listenErr := errors.New("business listen failed")
	deps.listen = func(string, string) (net.Listener, error) { return nil, listenErr }

	// when
	err := run(context.Background(), settings, discardLogger(), deps)

	// then
	if !errors.Is(err, listenErr) || provider.shutdowns.Load() != 1 {
		t.Fatalf("run error = %v, telemetry shutdowns = %d", err, provider.shutdowns.Load())
	}
}

func TestRun_ChatCompositionFailureCleansUpTelemetry(t *testing.T) {
	// given
	settings := testConfig(t)
	settings.WebSocket.OutboundQueueSize = 0
	deps := productionDependencies()
	provider := &recordingProvider{}
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return provider, nil
	}
	deps.listen = func(string, string) (net.Listener, error) {
		t.Fatal("listener acquired after Chat composition failure")
		return nil, nil
	}

	// when
	err := run(context.Background(), settings, discardLogger(), deps)

	// then
	if err == nil || !strings.Contains(err.Error(), "initialize Chat hub") ||
		provider.shutdowns.Load() != 1 {
		t.Fatalf("run error = %v, telemetry shutdowns = %d", err, provider.shutdowns.Load())
	}
}

func TestRun_ServeAndCleanupErrorsArePreservedAndReadinessIsWithdrawn(t *testing.T) {
	// given
	settings := testConfig(t)
	deps := productionDependencies()
	serveErr := errors.New("serve failed")
	cleanupErr := errors.New("telemetry cleanup failed")
	provider := &recordingProvider{err: cleanupErr}
	deps.newTelemetry = func(context.Context, string, config.Telemetry) (telemetryProvider, error) {
		return provider, nil
	}
	var state *health.State
	deps.newHealth = func(timeout time.Duration, check health.Check) (*health.State, error) {
		created, err := health.NewState(timeout, check)
		state = created
		return created, err
	}
	deps.listen = func(string, string) (net.Listener, error) { return &acceptingListener{}, nil }
	business := newFakeServer(serveErr)
	management := newFakeServer(nil)
	deps.newBusiness = func(http.Handler, config.Config) ownedServer { return business }
	deps.newManagement = func(*health.State) ownedServer { return management }

	// when
	err := run(context.Background(), settings, discardLogger(), deps)

	// then
	if !errors.Is(err, serveErr) || !errors.Is(err, cleanupErr) {
		t.Fatalf("run error = %v", err)
	}
	if state == nil || state.Ready() {
		t.Errorf("readiness not withdrawn: %v", state)
	}
	if business.shutdowns.Load() != 1 || management.shutdowns.Load() != 1 ||
		provider.shutdowns.Load() != 1 {
		t.Errorf(
			"shutdown counts = (%d, %d, %d)",
			business.shutdowns.Load(),
			management.shutdowns.Load(),
			provider.shutdowns.Load(),
		)
	}
}

func TestBusinessHandler_DrainRejectsNewWork(t *testing.T) {
	// given
	delegated := false
	handler := newBusinessHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		delegated = true
	}))
	request, err := http.NewRequest(
		http.MethodGet,
		"http://chat.invalid/ws/chat/main/test",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	recorder := &responseRecorder{header: make(http.Header)}

	// when
	handler.beginDrain()
	handler.ServeHTTP(recorder, request)

	// then
	if recorder.status != http.StatusServiceUnavailable ||
		recorder.body.String() != "service unavailable\n" || delegated {
		t.Errorf("response = (%d, %q)", recorder.status, recorder.body.String())
	}
}

func TestSupervise_PublishesReadinessAfterBothServersStart(t *testing.T) {
	// given
	state, err := health.NewState(time.Second, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	business := newControlledServer()
	management := newControlledServer()
	t.Cleanup(business.releaseServe)
	t.Cleanup(management.releaseServe)
	result := make(chan error, 1)
	go func() {
		result <- supervise(
			ctx,
			discardLogger(),
			state,
			business,
			&acceptingListener{},
			management,
			&acceptingListener{},
		)
	}()

	// when
	business.startServe()
	waitForSignal(t, business.accepted, "business server did not start")
	readyAfterBusiness := state.Ready()
	management.startServe()
	waitForSignal(t, management.accepted, "management server did not start")
	waitForReady(t, state)
	cancel()

	// then
	if readyAfterBusiness {
		t.Error("readiness published before management server started")
	}
	select {
	case superviseErr := <-result:
		if superviseErr != nil {
			t.Fatal(superviseErr)
		}
	case <-time.After(time.Second):
		t.Fatal("supervise did not stop after cancellation")
	}
}

func TestShutdown_OrdersDrainServersAndTelemetry(t *testing.T) {
	// given
	settings := testConfig(t)
	state, err := health.NewState(time.Second, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	state.SetReady(true)
	handler := newBusinessHandler(http.NotFoundHandler())
	calls := make([]string, 0, 6)
	hub := &orderedHub{calls: &calls}
	registry := &orderedRegistry{calls: &calls, state: state}
	business := &orderedServer{name: "business", calls: &calls}
	management := &orderedServer{name: "management", calls: &calls}
	provider := &orderedProvider{calls: &calls}
	observer := &orderedTelemetryObserver{calls: &calls}

	// when
	err = shutdown(
		settings, state, handler, hub, registry, business, management, provider, observer,
	)
	// then
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"registry begin",
		"hub begin",
		"business shutdown",
		"registry drain",
		"management shutdown",
		"telemetry shutdown",
		"observer close",
	}
	if !slices.Equal(calls, want) {
		t.Errorf("shutdown calls = %v, want %v", calls, want)
	}
	if state.Ready() {
		t.Error("readiness remained published during shutdown")
	}
	if !handler.draining.Load() {
		t.Error("business handler still accepted upgrades during shutdown")
	}
}

func TestShutdown_RecordsServiceCleanupFailureBeforeTelemetryStops(t *testing.T) {
	// given
	settings := testConfig(t)
	state, err := health.NewState(time.Second, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	shutdownErr := errors.New("business shutdown failed")
	business := newFakeServer(nil)
	business.shutdownErr = shutdownErr
	provider := &recordingProvider{}
	observer := &recordingTelemetryObserver{}

	// when
	err = shutdown(
		settings,
		state,
		newBusinessHandler(http.NotFoundHandler()),
		&orderedHub{calls: &[]string{}},
		&orderedRegistry{calls: &[]string{}},
		business,
		newFakeServer(nil),
		provider,
		observer,
	)

	// then
	if !errors.Is(err, shutdownErr) || observer.shutdownFailures.Load() != 1 {
		t.Fatalf(
			"shutdown result = error %v, observed failures %d",
			err,
			observer.shutdownFailures.Load(),
		)
	}
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	httpAddress, err := kitconfig.ParseAddress(kitconfig.EnvHTTPAddress, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	healthAddress, err := kitconfig.ParseAddress(kitconfig.EnvHealthAddress, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return config.Config{
		HTTPServer:         kitconfig.DefaultHTTPServer(),
		ServiceName:        config.DefaultServiceName,
		HTTPAddress:        httpAddress,
		HealthAddress:      healthAddress,
		HTTPMaxHeaderBytes: kitconfig.DefaultHTTPMaxHeaderBytes,
		ProbeTimeout:       100 * time.Millisecond,
		ShutdownTimeout:    time.Second,
		WebSocket: config.WebSocketSettings{
			MaxConnections:    8,
			MaxMessageBytes:   32 * 1024,
			OutboundQueueSize: 8,
			WriteTimeout:      100 * time.Millisecond,
			PingInterval:      time.Second,
			PongTimeout:       2 * time.Second,
			CloseTimeout:      100 * time.Millisecond,
		},
		Telemetry: config.Telemetry{
			Identity: config.DevelopmentIdentity(
				config.DefaultServiceName,
			).Identity,
			ExporterTimeout: 100 * time.Millisecond,
		},
	}
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func receiveString(t *testing.T, values <-chan string) string {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(time.Second):
		t.Fatal("listener was not created")
		return ""
	}
}

func waitForResponse(t *testing.T, client *http.Client, url string, status int, body string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get(url)
		if err == nil {
			actual, readErr := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if readErr == nil && response.StatusCode == status &&
				string(actual) == body {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s did not return (%d, %q)", url, status, body)
}

func waitForStatus(t *testing.T, client *http.Client, url string, status int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get(url)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == status {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s did not return status %d", url, status)
}

func dialWebSocket(t *testing.T, address, path string) *gorilla.Conn {
	t.Helper()
	connection, _, err := gorilla.DefaultDialer.Dial("ws://"+address+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	return connection
}

func assertWebSocketText(t *testing.T, connection *gorilla.Conn, want string) {
	t.Helper()
	if err := connection.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	messageType, payload, err := connection.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if messageType != gorilla.TextMessage || string(payload) != want {
		t.Fatalf("WebSocket message = (%d, %q), want text %q", messageType, payload, want)
	}
}

func assertWebSocketClose(t *testing.T, connection *gorilla.Conn, want int) {
	t.Helper()
	if err := connection.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	_, _, err := connection.ReadMessage()
	var closeErr *gorilla.CloseError
	if !errors.As(err, &closeErr) || closeErr.Code != want {
		t.Fatalf("WebSocket close = %v, want code %d", err, want)
	}
}

func waitForSignal(t *testing.T, signal <-chan struct{}, failure string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(time.Second):
		t.Fatal(failure)
	}
}

func waitForReady(t *testing.T, state *health.State) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if state.Ready() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("readiness was not published")
}

type recordingProvider struct {
	shutdowns atomic.Int32
	err       error
}

func (*recordingProvider) MeterProvider() metric.MeterProvider {
	return metricnoop.NewMeterProvider()
}

func (*recordingProvider) TracerProvider() trace.TracerProvider {
	return tracenoop.NewTracerProvider()
}

func (provider *recordingProvider) Shutdown(context.Context) error {
	provider.shutdowns.Add(1)
	return provider.err
}

type recordingListener struct{ closed atomic.Int32 }

func (*recordingListener) Accept() (net.Conn, error) { return nil, errors.New("not serving") }
func (*recordingListener) Addr() net.Addr            { return testAddress("recording") }
func (listener *recordingListener) Close() error {
	listener.closed.Add(1)
	return nil
}

type acceptingListener struct{}

func (*acceptingListener) Accept() (net.Conn, error) { return nil, nil }
func (*acceptingListener) Close() error              { return nil }
func (*acceptingListener) Addr() net.Addr            { return testAddress("accepting") }

type testAddress string

func (address testAddress) Network() string { return "test" }
func (address testAddress) String() string  { return string(address) }

type fakeServer struct {
	serveErr    error
	shutdownErr error
	release     chan struct{}
	once        sync.Once
	shutdowns   atomic.Int32
}

type controlledServer struct {
	start    chan struct{}
	accepted chan struct{}
	release  chan struct{}
	startOne sync.Once
	stopOne  sync.Once
}

func newControlledServer() *controlledServer {
	return &controlledServer{
		start:    make(chan struct{}),
		accepted: make(chan struct{}),
		release:  make(chan struct{}),
	}
}

func (server *controlledServer) startServe() { server.startOne.Do(func() { close(server.start) }) }
func (server *controlledServer) releaseServe() {
	server.stopOne.Do(func() { close(server.release) })
}

func (server *controlledServer) Serve(listener net.Listener) error {
	<-server.start
	_, _ = listener.Accept()
	close(server.accepted)
	<-server.release
	return http.ErrServerClosed
}
func (*controlledServer) Shutdown(context.Context) error { return nil }
func (*controlledServer) Close() error                   { return nil }

type orderedRegistry struct {
	calls *[]string
	state *health.State
}

func (*orderedRegistry) Register(TrackedConnection) error { return nil }
func (*orderedRegistry) Unregister(TrackedConnection)     {}

func (registry *orderedRegistry) BeginDrain() {
	if registry.state != nil && registry.state.Ready() {
		*registry.calls = append(*registry.calls, "ready during drain")
	}
	*registry.calls = append(*registry.calls, "registry begin")
}

func (registry *orderedRegistry) Drain(context.Context) error {
	*registry.calls = append(*registry.calls, "registry drain")
	return nil
}

type orderedHub struct{ calls *[]string }

func (hub *orderedHub) BeginDrain() { *hub.calls = append(*hub.calls, "hub begin") }

type orderedServer struct {
	name  string
	calls *[]string
}

func (*orderedServer) Serve(net.Listener) error { return nil }
func (server *orderedServer) Shutdown(context.Context) error {
	*server.calls = append(*server.calls, server.name+" shutdown")
	return nil
}
func (*orderedServer) Close() error { return nil }

type orderedProvider struct{ calls *[]string }

func (*orderedProvider) MeterProvider() metric.MeterProvider {
	return metricnoop.NewMeterProvider()
}

func (*orderedProvider) TracerProvider() trace.TracerProvider {
	return tracenoop.NewTracerProvider()
}

func (provider *orderedProvider) Shutdown(context.Context) error {
	*provider.calls = append(*provider.calls, "telemetry shutdown")
	return nil
}

type orderedTelemetryObserver struct{ calls *[]string }

func (*orderedTelemetryObserver) ObserveBroadcast(chat.BroadcastEvent, chat.DeliveryOutcome) {}
func (*orderedTelemetryObserver) ObserveHandshake(
	context.Context,
	time.Time,
	chatwebsocket.HandshakeOutcome,
) {
}
func (*orderedTelemetryObserver) ConnectionOpened()                          {}
func (*orderedTelemetryObserver) ConnectionClosed(chatwebsocket.CloseReason) {}
func (*orderedTelemetryObserver) RecordShutdownFailure(context.Context)      {}
func (observer *orderedTelemetryObserver) Close() error {
	*observer.calls = append(*observer.calls, "observer close")
	return nil
}

type recordingTelemetryObserver struct{ shutdownFailures atomic.Int32 }

func (*recordingTelemetryObserver) ObserveBroadcast(chat.BroadcastEvent, chat.DeliveryOutcome) {}
func (*recordingTelemetryObserver) ObserveHandshake(
	context.Context,
	time.Time,
	chatwebsocket.HandshakeOutcome,
) {
}
func (*recordingTelemetryObserver) ConnectionOpened() {}
func (*recordingTelemetryObserver) ConnectionClosed(chatwebsocket.CloseReason) {
}

func (observer *recordingTelemetryObserver) RecordShutdownFailure(context.Context) {
	observer.shutdownFailures.Add(1)
}
func (*recordingTelemetryObserver) Close() error { return nil }

func newFakeServer(serveErr error) *fakeServer {
	return &fakeServer{serveErr: serveErr, release: make(chan struct{})}
}

func (server *fakeServer) Serve(listener net.Listener) error {
	_, _ = listener.Accept()
	if server.serveErr != nil {
		return server.serveErr
	}
	<-server.release
	return http.ErrServerClosed
}

func (server *fakeServer) Shutdown(context.Context) error {
	server.shutdowns.Add(1)
	server.once.Do(func() { close(server.release) })
	return server.shutdownErr
}

func (server *fakeServer) Close() error {
	server.once.Do(func() { close(server.release) })
	return nil
}

type responseRecorder struct {
	header http.Header
	body   strings.Builder
	status int
}

func (recorder *responseRecorder) Header() http.Header { return recorder.header }
func (recorder *responseRecorder) Write(value []byte) (int, error) {
	return recorder.body.Write(value)
}
func (recorder *responseRecorder) WriteHeader(status int) { recorder.status = status }
