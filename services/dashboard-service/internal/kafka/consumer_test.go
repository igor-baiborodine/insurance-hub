package kafka

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/igor-baiborodine/insurance-hub/services/dashboard-service/internal/application"
)

func TestWorker_RetriesFailedProjectionInPlaceUntilItSucceeds(t *testing.T) {
	// given
	consumer := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Offset: 0, Value: []byte(`{"policy":`)},
		{Offset: 1, Value: []byte(
			`{"policy":{"number":"SYN-001","from":[2026,1,1],"to":[2026,12,31],"policyHolder":"Synthetic Holder A","productCode":"HSI","totalPremium":123.456700,"agentLogin":null}}`,
		)},
		{Offset: 2, Value: []byte(`{"policy":{"number":"SYN-002"}}`)},
	}}}}
	projection := &fakeProjection{failures: 2, failure: errors.New("writer unavailable")}
	var logs bytes.Buffer
	worker := newWorker(consumer, projection, slog.New(slog.NewTextHandler(&logs, nil)))
	outcomes := recordOutcomes(worker)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForCommits(t, consumer, 3)
	cancel()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	numbers := []string{}
	for _, event := range projection.events() {
		numbers = append(numbers, event.Number)
	}
	if !slices.Equal(numbers, []string{"SYN-001", "SYN-001", "SYN-001", "SYN-002"}) {
		t.Fatalf("projected = %v, want SYN-001 retried in place before SYN-002", numbers)
	}
	if got := consumer.committedOffsets(); !slices.Equal(got, []int64{0, 1, 2}) {
		t.Fatalf("committed offsets = %v, want [0 1 2]", got)
	}
	want := []string{"malformed", "error", "error", "success", "success"}
	if got := outcomes(); !slices.Equal(got, want) {
		t.Fatalf("outcomes = %v, want %v", got, want)
	}
	if got := strings.Count(logs.String(), "policy event projection failed"); got != 2 {
		t.Fatalf("handling-failure errors = %d, want 2: %s", got, logs.String())
	}
	if bytes.Contains(logs.Bytes(), []byte("Synthetic Holder A")) ||
		bytes.Contains(logs.Bytes(), []byte("SYN-001")) {
		t.Fatalf("diagnostic exposed event payload: %s", logs.String())
	}
}

func TestWorker_DependencyDeadlineIsHandlingFailure(t *testing.T) {
	// given
	consumer := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Offset: 0, Value: []byte(`{"policy":{"number":"SYN-550-DEADLINE"}}`)},
	}}}}
	projection := &fakeProjection{
		failures: 1, failure: fmt.Errorf("project policy: %w", context.DeadlineExceeded),
	}
	var logs bytes.Buffer
	worker := newWorker(consumer, projection, slog.New(slog.NewTextHandler(&logs, nil)))
	outcomes := recordOutcomes(worker)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForCommits(t, consumer, 1)
	cancel()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	if got := outcomes(); !slices.Equal(got, []string{"error", "success"}) {
		t.Fatalf("outcomes = %v, want [error success]", got)
	}
	if strings.Count(logs.String(), "policy event projection failed") != 1 {
		t.Fatalf("logs = %q, want one fixed handling-failure error", logs.String())
	}
}

func TestWorker_SkipsARecordWhoseRetriesAreExhausted(t *testing.T) {
	// given
	consumer := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Offset: 0, Value: []byte(`{"policy":{"number":"SYN-EXHAUSTED"}}`)},
		{Offset: 1, Value: []byte(`{"policy":{"number":"SYN-NEXT"}}`)},
	}}}}
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	projected := []string{}
	var logs bytes.Buffer
	worker := newWorker(
		consumer,
		projectionFunc(func(_ context.Context, event application.PolicyEvent) error {
			mu.Lock()
			projected = append(projected, event.Number)
			mu.Unlock()
			if event.Number == "SYN-EXHAUSTED" {
				return errors.New("writer unavailable")
			}
			cancel()
			return nil
		}),
		slog.New(slog.NewTextHandler(&logs, nil)),
	)
	outcomes := recordOutcomes(worker)
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"SYN-EXHAUSTED",
		"SYN-EXHAUSTED",
		"SYN-EXHAUSTED",
		"SYN-EXHAUSTED",
		"SYN-NEXT",
	}
	if !slices.Equal(projected, want) {
		t.Fatalf(
			"projected = %v, want the first attempt and three retries, then the next record",
			projected,
		)
	}
	if got := consumer.committedOffsets(); !slices.Equal(got, []int64{0, 1}) {
		t.Fatalf("committed offsets = %v, want the skipped record and the next one", got)
	}
	wantOutcomes := []string{"error", "error", "error", "error", "exhausted", "success"}
	if got := outcomes(); !slices.Equal(got, wantOutcomes) {
		t.Fatalf("outcomes = %v, want %v", got, wantOutcomes)
	}
	if got := strings.Count(logs.String(), "policy event skipped after retries"); got != 1 {
		t.Fatalf("skip errors = %d, want 1: %s", got, logs.String())
	}
	if strings.Contains(logs.String(), "SYN-EXHAUSTED") {
		t.Fatalf("skip diagnostic exposed the policy number: %s", logs.String())
	}
}

func TestWorker_GivesUpACommitWhoseRetriesAreExhausted(t *testing.T) {
	// given
	consumer := &fakeClient{
		polls: []pollResult{{records: []*kgo.Record{
			{Offset: 0, Value: []byte(`{"policy":{"number":"SYN-COMMIT"}}`)},
			{Offset: 1, Value: []byte(`{"policy":{"number":"SYN-NEXT"}}`)},
		}}},
		commitFailures: 4,
	}
	projection := &fakeProjection{}
	worker := newWorker(consumer, projection, slog.Default())
	outcomes := recordOutcomes(worker)
	failures := 0
	worker.commitFailure = func(context.Context, string) { failures++ }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForCommits(t, consumer, 1)
	cancel()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	numbers := []string{}
	for _, event := range projection.events() {
		numbers = append(numbers, event.Number)
	}
	if !slices.Equal(numbers, []string{"SYN-COMMIT", "SYN-NEXT"}) {
		t.Fatalf("projected = %v, want each record once", numbers)
	}
	if got := consumer.committedOffsets(); !slices.Equal(got, []int64{1}) {
		t.Fatalf(
			"committed offsets = %v, want only the next record; it covers the first",
			got,
		)
	}
	wantOutcomes := []string{"error", "error", "error", "error", "success"}
	if got := outcomes(); !slices.Equal(got, wantOutcomes) || failures != 4 {
		t.Fatalf(
			"outcomes = %v, commit failures = %d, want %v and 4",
			got,
			failures,
			wantOutcomes,
		)
	}
}

func TestWorker_RetriesFailedCommitWithoutReprojecting(t *testing.T) {
	// given
	consumer := &fakeClient{
		polls: []pollResult{{records: []*kgo.Record{
			{Offset: 0, Value: []byte(`{"policy":{"number":"SYN-003"}}`)},
		}}},
		commitFailures: 1,
	}
	projection := &fakeProjection{}
	worker := newWorker(consumer, projection, slog.Default())
	outcomes := recordOutcomes(worker)
	commitFailures := make(chan string, 2)
	worker.commitFailure = func(_ context.Context, eventType string) {
		commitFailures <- eventType
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForCommits(t, consumer, 1)
	cancel()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	if got := projection.events(); len(got) != 1 || got[0].Number != "SYN-003" {
		t.Fatalf("projected events = %+v, want one projection", got)
	}
	if got := outcomes(); !slices.Equal(got, []string{"error", "success"}) {
		t.Fatalf("outcomes = %v, want [error success]", got)
	}
	if len(commitFailures) != 1 || <-commitFailures != "registered" {
		t.Fatal("want one registered commit failure")
	}
}

func TestWorker_ShutdownDuringRetryWaitCommitsNothing(t *testing.T) {
	// given
	consumer := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Offset: 0, Value: []byte(`{"policy":{"number":"SYN-004"}}`)},
	}}}}
	projection := &fakeProjection{err: errors.New("writer unavailable")}
	worker := newWorker(consumer, projection, slog.Default())
	worker.retryInitial = time.Hour
	outcomes := recordOutcomes(worker)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForOutcomes(t, outcomes, 1)
	started := time.Now()
	cancel()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("shutdown took %s during a retry wait", elapsed)
	}
	if got := consumer.committedOffsets(); len(got) != 0 {
		t.Fatalf("committed offsets = %v, want none", got)
	}
	if got := outcomes(); !slices.Equal(got, []string{"error", "cancelled"}) {
		t.Fatalf("outcomes = %v, want [error cancelled]", got)
	}
}

func TestWorker_LostAssignmentDropsTheRestOfTheBatch(t *testing.T) {
	// given
	consumer := &fakeClient{polls: []pollResult{
		{records: []*kgo.Record{
			{Offset: 0, Value: []byte(`{"policy":{"number":"SYN-LOST-1"}}`)},
			{Offset: 1, Value: []byte(`{"policy":{"number":"SYN-LOST-2"}}`)},
		}},
		{
			records: []*kgo.Record{
				{Offset: 5, Value: []byte(`{"policy":{"number":"SYN-NEXT"}}`)},
			},
		},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	projected := []string{}
	var worker *Worker
	worker = newWorker(
		consumer,
		projectionFunc(func(_ context.Context, event application.PolicyEvent) error {
			mu.Lock()
			projected = append(projected, event.Number)
			mu.Unlock()
			if event.Number == "SYN-LOST-1" {
				worker.assigned.Store(false)
				return errors.New("writer unavailable")
			}
			cancel()
			return nil
		}),
		slog.Default(),
	)
	// The released rebalance completes and the partition is assigned again.
	consumer.onAllow = func() { worker.assigned.Store(true) }
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(projected, []string{"SYN-LOST-1", "SYN-NEXT"}) {
		t.Fatalf("projected = %v, want the rest of the lost batch dropped", projected)
	}
	if got := consumer.committedOffsets(); !slices.Equal(got, []int64{5}) {
		t.Fatalf("committed offsets = %v, want only the next owner's record", got)
	}
}

func TestWorker_CheckStaysReadyWhileRetrying(t *testing.T) {
	// given
	consumer := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Offset: 0, Value: []byte(`{"policy":{"number":"SYN-005"}}`)},
	}}}}
	worker := newWorker(
		consumer,
		&fakeProjection{err: errors.New("writer unavailable")},
		slog.Default(),
	)
	outcomes := recordOutcomes(worker)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = worker.Run(ctx) }()
	waitForOutcomes(t, outcomes, 2)
	checkCtx, cancelCheck := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelCheck()

	// when
	err := worker.Check(checkCtx)
	// then
	if err != nil {
		t.Fatalf("readiness while retrying = %v, want ready", err)
	}
}

func TestRetryDelay_DoublesFromTheInitialDelayForThreeRetries(t *testing.T) {
	// when
	got := []time.Duration{}
	for retry := 1; retry <= maxRetries; retry++ {
		got = append(got, retryDelay(retryInitial, retry))
	}

	// then
	if want := []time.Duration{
		time.Second,
		2 * time.Second,
		4 * time.Second,
	}; !slices.Equal(
		got,
		want,
	) {
		t.Fatalf("retry delays = %v, want %v", got, want)
	}
}

func recordOutcomes(worker *Worker) func() []string {
	var mu sync.Mutex
	outcomes := []string{}
	worker.observe = func(ctx context.Context, _ string) (context.Context, func(context.Context, string, error)) {
		return ctx, func(_ context.Context, outcome string, _ error) {
			mu.Lock()
			outcomes = append(outcomes, outcome)
			mu.Unlock()
		}
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(outcomes)
	}
}

func waitForOutcomes(t *testing.T, outcomes func() []string, count int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(outcomes()) >= count {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("outcomes = %v, want at least %d", outcomes(), count)
}

func waitForRun(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not stop within 2s")
		return nil
	}
}

func waitForCommits(t *testing.T, client *fakeClient, count int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(client.committedOffsets()) >= count {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("commits = %v, want at least %d", client.committedOffsets(), count)
}

func TestWorker_SkipsAndCommitsPermanentlyMalformedEvents(t *testing.T) {
	for name, payload := range map[string]string{
		"invalid envelope": `{"policy":`,
		"missing policy":   `{}`,
		"null policy":      `{"policy":null}`,
		"missing number":   `{"policy":{"productCode":"HSI"}}`,
		"null number":      `{"policy":{"number":null}}`,
		"empty number":     `{"policy":{"number":""}}`,
	} {
		t.Run(name, func(t *testing.T) {
			// given
			consumer := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
				{Offset: 0, Value: []byte(payload)},
				{Offset: 1, Value: []byte(`{"policy":{"number":"SYN-002"}}`)},
			}}}}
			projection := &fakeProjection{}
			var logs bytes.Buffer
			worker := newWorker(
				consumer,
				projection,
				slog.New(slog.NewTextHandler(&logs, nil)),
			)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)

			// when
			go func() { done <- worker.Run(ctx) }()
			waitForAllows(t, consumer, 1)
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}

			// then
			if got := projection.events(); len(got) != 1 || got[0].Number != "SYN-002" {
				t.Fatalf("projected events = %+v", got)
			}
			if got := consumer.committedOffsets(); !slices.Equal(got, []int64{0, 1}) {
				t.Fatalf("committed offsets = %v, want [0 1]", got)
			}
			if got := strings.Count(
				logs.String(),
				"malformed policy event skipped",
			); got != 1 {
				t.Fatalf("malformed warnings = %d, want 1: %s", got, logs.String())
			}
		})
	}
}

func TestWorker_DataLossLogsFixedWarningAndKeepsRunning(t *testing.T) {
	// given
	ctx, cancel := context.WithCancel(context.Background())
	sentinel := "SENTINEL-550"
	consumer := &fakeClient{polls: []pollResult{
		{errors: []error{&kgo.ErrDataLoss{
			Topic: sentinel, Partition: 0, ConsumedTo: 1042, ResetTo: 7,
		}}},
		{records: []*kgo.Record{{Offset: 7, Value: []byte(
			`{"policy":{"number":"SYN-004","from":[2026,1,1],"to":[2026,12,31],"policyHolder":"Synthetic Holder D","productCode":"HSI","totalPremium":10.5,"agentLogin":null}}`,
		)}}},
	}}
	projected := 0
	var output bytes.Buffer
	worker := newWorker(
		consumer,
		projectionFunc(func(context.Context, application.PolicyEvent) error {
			projected++
			cancel()
			return nil
		}),
		slog.New(slog.NewTextHandler(&output, nil)),
	)

	// when
	err := worker.Run(ctx)
	// then
	if err != nil {
		t.Fatal(err)
	}
	if got := consumer.committedOffsets(); projected != 1 || !slices.Equal(got, []int64{7}) {
		t.Fatalf(
			"after data loss = projected:%d commits:%v, want the next record handled",
			projected,
			got,
		)
	}
	logs := output.String()
	if strings.Count(logs, "kafka data loss detected") != 1 ||
		strings.Contains(logs, "policy event fetch failed") {
		t.Fatalf("data loss logs = %q, want one fixed warning", logs)
	}
	for _, private := range []string{sentinel, "1042", "SYN-004"} {
		if strings.Contains(logs, private) {
			t.Fatalf("data loss warning exposes %q", private)
		}
	}
}

func TestWorker_FetchErrorLogsFixedErrorAndKeepsRunning(t *testing.T) {
	// given
	ctx, cancel := context.WithCancel(context.Background())
	sentinel := "SENTINEL-550-FETCH"
	consumer := &fakeClient{polls: []pollResult{
		{errors: []error{errors.New(sentinel)}},
		{records: []*kgo.Record{{Offset: 3, Value: []byte(
			`{"policy":{"number":"SYN-550-FETCH","policyHolder":"Synthetic Holder F"}}`,
		)}}},
	}}
	projected := 0
	var output bytes.Buffer
	worker := newWorker(
		consumer,
		projectionFunc(func(context.Context, application.PolicyEvent) error {
			projected++
			cancel()
			return nil
		}),
		slog.New(slog.NewTextHandler(&output, nil)),
	)

	// when
	err := worker.Run(ctx)
	// then
	if err != nil {
		t.Fatal(err)
	}
	if got := consumer.committedOffsets(); projected != 1 || !slices.Equal(got, []int64{3}) {
		t.Fatalf(
			"after fetch error = projected:%d commits:%v, want the next record handled",
			projected,
			got,
		)
	}
	logs := output.String()
	if strings.Count(logs, "policy event fetch failed") != 1 ||
		strings.Contains(logs, "kafka data loss detected") {
		t.Fatalf("fetch error logs = %q, want one fixed error", logs)
	}
	for _, private := range []string{sentinel, "SYN-550-FETCH"} {
		if strings.Contains(logs, private) {
			t.Fatalf("fetch error log exposes %q", private)
		}
	}
}

func TestWorker_CheckFailsWhenBrokerUnreachable(t *testing.T) {
	// given
	sentinel := "SENTINEL-550-PING"
	var output bytes.Buffer
	worker := newWorker(
		&fakeClient{pingErr: errors.New(sentinel)},
		&fakeProjection{},
		slog.New(slog.NewTextHandler(&output, nil)),
	)

	// when
	err := worker.Check(context.Background())

	// then
	if err == nil || !strings.Contains(err.Error(), "Kafka unavailable") {
		t.Fatalf("readiness error = %v", err)
	}
	logs := output.String()
	failures := strings.Count(logs, "policy event worker readiness failed")
	reasons := strings.Count(logs, "reason=kafka_unavailable")
	if failures != 1 || reasons != 1 || strings.Contains(logs, sentinel) {
		t.Fatalf("readiness logs = %q, want one fixed kafka_unavailable reason", logs)
	}
}

func TestWorker_ShutdownClosesWithoutCommit(t *testing.T) {
	// given
	consumer := &fakeClient{}
	worker := newWorker(consumer, &fakeProjection{}, slog.Default())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	// when
	err := worker.Shutdown(ctx)
	// then
	if err != nil {
		t.Fatal(err)
	}
	consumer.mu.Lock()
	defer consumer.mu.Unlock()
	if len(consumer.commits) != 0 || !consumer.closed || consumer.allowed == 0 {
		t.Fatalf(
			"shutdown state = commits:%d allowed:%d closed:%t",
			len(consumer.commits),
			consumer.allowed,
			consumer.closed,
		)
	}
}

func TestWorker_ShutdownBoundsClose(t *testing.T) {
	// given
	release := make(chan struct{})
	consumer := &fakeClient{closeRelease: release}
	worker := newWorker(consumer, &fakeProjection{}, slog.Default())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	// when
	err := worker.Shutdown(ctx)
	close(release)

	// then
	if !errors.Is(err, context.DeadlineExceeded) || consumer.allowCount() == 0 {
		t.Fatalf(
			"bounded shutdown error = %v, rebalance releases = %d",
			err,
			consumer.allowCount(),
		)
	}
}

func TestWorker_ExtractsTraceContextAndRecordsBoundedOutcome(t *testing.T) {
	// given
	consumer := &fakeClient{polls: []pollResult{{records: []*kgo.Record{{
		Headers: []kgo.RecordHeader{
			{
				Key: "traceparent",
				Value: []byte(
					"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
				),
			},
		},
		Value: []byte(`{"policy":{"number":"SYN-TRACE","policyHolder":"Synthetic"}}`),
	}}}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	projected := make(chan trace.SpanContext, 1)
	finished := make(chan string, 1)
	worker := newWorker(
		consumer,
		projectionFunc(func(ctx context.Context, _ application.PolicyEvent) error {
			projected <- trace.SpanContextFromContext(ctx)
			cancel()
			return nil
		}),
		slog.Default(),
	)
	worker.propagator = propagation.TraceContext{}
	worker.observe = func(ctx context.Context, eventType string) (context.Context, func(context.Context, string, error)) {
		if eventType != "registered" {
			t.Fatalf("event type = %q", eventType)
		}
		return ctx, func(_ context.Context, outcome string, _ error) { finished <- outcome }
	}

	// when
	if err := worker.Run(ctx); err != nil {
		t.Fatal(err)
	}

	// then
	spanContext := <-projected
	if !spanContext.IsRemote() ||
		spanContext.TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("extracted span context = %v", spanContext)
	}
	if outcome := <-finished; outcome != "success" {
		t.Fatalf("outcome = %q", outcome)
	}
}

func TestNewWorker_RejectsEmptyCACertificate(t *testing.T) {
	// given
	settings := Settings{
		Brokers:   []string{"kafka.example:9093"},
		Group:     "dashboard-service",
		Topic:     "policy-registered",
		ClientID:  "policy-registered-dashboard-listener",
		EventType: "registered",
		CACert:    []byte(" \n\t"),
	}

	// when
	worker, err := NewWorker(settings, &fakeProjection{}, slog.Default())

	// then
	if worker != nil || err == nil || !strings.Contains(err.Error(), "empty CA certificate") {
		t.Fatalf("NewWorker() = (%v, %v)", worker, err)
	}
}

func TestNewWorker_DefersGroupConsumerUntilPreflight(t *testing.T) {
	// given
	server := httptest.NewTLSServer(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
	)
	certificate := pem.EncodeToMemory(&pem.Block{
		Type: "CERTIFICATE", Bytes: server.Certificate().Raw,
	})
	server.Close()
	settings := Settings{
		Brokers:   []string{"kafka.example:9093"},
		Group:     "dashboard-service",
		Topic:     "policy-registered",
		ClientID:  "policy-registered-dashboard-listener",
		CACert:    certificate,
		EventType: "registered",
	}

	// when
	worker, err := NewWorker(settings, &fakeProjection{}, slog.Default())
	// then
	if err != nil {
		t.Fatal(err)
	}
	if worker.client != nil || worker.preflight == nil {
		t.Fatalf(
			"worker before preflight = client:%v preflight:%t",
			worker.client,
			worker.preflight != nil,
		)
	}
	if worker.retryInitial != time.Second || maxRetries != 3 {
		t.Fatalf("retry = %s x%d, want 1s x3", worker.retryInitial, maxRetries)
	}
}

func TestWorker_CheckRequiresStableAssignment(t *testing.T) {
	// given
	worker := newWorker(&fakeClient{}, &fakeProjection{}, slog.Default())
	worker.assigned.Store(false)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	started := time.Now()
	go func() {
		time.Sleep(20 * time.Millisecond)
		worker.assigned.Store(true)
		time.Sleep(50 * time.Millisecond)
		worker.assigned.Store(false)
		time.Sleep(20 * time.Millisecond)
		worker.assigned.Store(true)
	}()

	// when
	err := worker.Check(ctx)
	// then
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed < 300*time.Millisecond {
		t.Fatalf("readiness returned after unstable assignment in %s", elapsed)
	}
}

func TestVerifyStartable_RequiresTopicAndInactiveGroupOnly(t *testing.T) {
	// given
	tests := []struct {
		name         string
		client       startRequestClient
		wantError    string
		wantRequests []string
	}{
		{
			name:         "inactive group without committed progress",
			client:       startRequestClient{},
			wantRequests: []string{"metadata", "describe-groups"},
		},
		{
			name:         "group not created yet",
			client:       startRequestClient{missingGroup: true},
			wantRequests: []string{"metadata", "describe-groups"},
		},
		{
			name: "group describe failure",
			client: startRequestClient{
				groupError: kerr.GroupAuthorizationFailed.Code,
			},
			wantError:    "group is not inactive",
			wantRequests: []string{"metadata", "describe-groups"},
		},
		{
			name:   "coordinator becomes available",
			client: startRequestClient{unavailable: 2},
			wantRequests: []string{
				"metadata", "describe-groups", "describe-groups", "describe-groups",
			},
		},
		{
			name:         "active member",
			client:       startRequestClient{active: true},
			wantError:    "group is not inactive",
			wantRequests: []string{"metadata", "describe-groups"},
		},
		{
			name:         "missing topic",
			client:       startRequestClient{missingTopic: true},
			wantError:    "topic unavailable",
			wantRequests: []string{"metadata"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// given
			client := test.client

			// when
			err := verifyStartable(
				context.Background(),
				&client,
				"policy-registered",
				"dashboard-service",
			)

			// then
			if test.wantError == "" && err != nil {
				t.Fatal(err)
			}
			if test.wantError != "" &&
				(err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf(
					"verifyStartable() error = %v, want %q",
					err,
					test.wantError,
				)
			}
			if !slices.Equal(client.requests, test.wantRequests) {
				t.Fatalf(
					"verifyStartable() requests = %v, want %v",
					client.requests,
					test.wantRequests,
				)
			}
		})
	}
}

func TestVerifyStartable_StopsRetryingAtDeadline(t *testing.T) {
	// given
	client := startRequestClient{unavailable: 1000}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()

	// when
	err := verifyStartable(ctx, &client, "policy-registered", "dashboard-service")

	// then
	if err == nil || !strings.Contains(err.Error(), "group coordinator unavailable") {
		t.Fatalf("verifyStartable() error = %v, want coordinator unavailable", err)
	}
}

func TestResetLogger_ReportsOnlyOffsetResetsWithFixedWarning(t *testing.T) {
	// given
	var output bytes.Buffer
	adapter := resetLogger{logger: slog.New(slog.NewJSONHandler(&output, nil))}
	sentinel := "SENTINEL-550"

	// when
	adapter.Log(
		kgo.LogLevelInfo,
		"received OFFSET_OUT_OF_RANGE on the first fetch, resetting to the configured "+
			"ConsumeResetOffset",
		"topic", sentinel, "partition", int32(0), "prior_offset", int64(9000000000042),
	)
	adapter.Log(
		kgo.LogLevelWarn,
		"received OFFSET_OUT_OF_RANGE while consuming; either you were consuming too slowly",
		"topic",
		sentinel,
		"err",
		errors.New(sentinel),
	)
	adapter.Log(kgo.LogLevelError, "fetch failed", "topic", sentinel, "err", sentinel)
	adapter.Log(kgo.LogLevelInfo, "assigning partitions", "group", sentinel)

	// then
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("reset warnings = %d, want 2: %s", len(lines), output.String())
	}
	for _, line := range lines {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if len(record) != 3 || record["level"] != "WARN" ||
			record["msg"] != "kafka offset reset to earliest" {
			t.Fatalf("reset warning = %s, want only the fixed warning", line)
		}
	}
	if strings.Contains(output.String(), sentinel) ||
		strings.Contains(output.String(), "9000000000042") {
		t.Fatalf("reset warning leaked franz-go values: %s", output.String())
	}
	if level := adapter.Level(); level != kgo.LogLevelInfo {
		t.Fatalf("Level() = %v, want info", level)
	}
}

func TestWorker_PreflightConstructsConsumerOnlyAfterGuard(t *testing.T) {
	consumer := &fakeClient{}
	calls := 0
	worker := &Worker{preflight: func(context.Context) (consumerClient, error) {
		calls++
		return consumer, nil
	}}
	if worker.client != nil {
		t.Fatal("group consumer existed before preflight")
	}
	if err := worker.Preflight(context.Background()); err != nil {
		t.Fatal(err)
	}
	if worker.client != consumer || calls != 1 {
		t.Fatalf("preflight client = %v, calls = %d", worker.client, calls)
	}
	if err := worker.Preflight(context.Background()); err != nil || calls != 1 {
		t.Fatalf("repeated preflight = %v, calls = %d", err, calls)
	}
}

func TestWorker_PreflightFailsClosedWithoutUsableConsumer(t *testing.T) {
	guardFailure := errors.New("guard failed")
	tests := []struct {
		name      string
		worker    *Worker
		wantError string
	}{
		{name: "nil worker", wantError: "worker is required"},
		{
			name: "guard failure",
			worker: &Worker{preflight: func(context.Context) (consumerClient, error) {
				return nil, guardFailure
			}},
			wantError: guardFailure.Error(),
		},
		{
			name: "missing consumer",
			worker: &Worker{preflight: func(context.Context) (consumerClient, error) {
				return nil, nil
			}},
			wantError: "consumer is required",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.worker.Preflight(context.Background())
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("Preflight() error = %v, want %q", err, test.wantError)
			}
		})
	}
}

func TestReadTopicPartitions_ValidatesBrokerResponseShape(t *testing.T) {
	topic := "policy-registered"
	t.Run("duplicate topic partition", func(t *testing.T) {
		client := staticRequestClient{response: &kmsg.MetadataResponse{
			Topics: []kmsg.MetadataResponseTopic{{
				Topic: &topic,
				Partitions: []kmsg.MetadataResponseTopicPartition{
					{Partition: 0, Leader: 1},
					{Partition: 0, Leader: 1},
				},
			}},
		}}
		if _, err := readTopicPartitions(context.Background(), client, topic); err == nil ||
			!strings.Contains(err.Error(), "duplicate partition") {
			t.Fatalf("readTopicPartitions() error = %v", err)
		}
	})
	t.Run("unavailable topic partition", func(t *testing.T) {
		client := staticRequestClient{response: &kmsg.MetadataResponse{
			Topics: []kmsg.MetadataResponseTopic{{
				Topic: &topic,
				Partitions: []kmsg.MetadataResponseTopicPartition{{
					Partition: 0, Leader: -1,
				}},
			}},
		}}
		if _, err := readTopicPartitions(context.Background(), client, topic); err == nil ||
			!strings.Contains(err.Error(), "partition unavailable") {
			t.Fatalf("readTopicPartitions() error = %v", err)
		}
	})
}

func TestDecode_PreservesSevenReceivedValues(t *testing.T) {
	// given / when
	got, err := decode(
		[]byte(
			`{"policy":{"number":29001,"from":null,"to":[2026,6,30],"policyHolder":"","productCode":"HSI","totalPremium":"9007199254740993.1234567","agentLogin":null,"ignored":"value"}}`,
		),
	)

	// then
	if err != nil || got.Number != "29001" || got.From != nil || got.To == nil ||
		got.To.String() != "2026-06-30" || got.PolicyHolder == nil ||
		*got.PolicyHolder != "" || got.ProductCode == nil || *got.ProductCode != "HSI" ||
		got.TotalPremium == nil || got.TotalPremium.String() != "9007199254740993.1234567" ||
		got.AgentLogin != nil {
		t.Fatalf("decoded event = %+v, error = %v", got, err)
	}
	for name, payload := range map[string]string{
		"string date":     `{"policy":{"number":"P1","from":"2026-01-01"}}`,
		"invalid date":    `{"policy":{"number":"P1","from":[2026,2,30]}}`,
		"short date":      `{"policy":{"number":"P1","from":[2026,1]}}`,
		"invalid premium": `{"policy":{"number":"P1","totalPremium":1e400}}`,
		"object number":   `{"policy":{"number":{}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decode([]byte(payload)); err == nil {
				t.Fatalf("invalid payload accepted: %s", payload)
			}
		})
	}
}

type fakeClient struct {
	mu           sync.Mutex
	polls        []pollResult
	allowed      int
	commits      []*kgo.Record
	closed       bool
	commitErr    error
	pingErr      error
	closeRelease <-chan struct{}
	// commitFailures fails that many commits before they succeed.
	commitFailures int
	// onAllow runs on each released rebalance, for example to complete a reassignment.
	onAllow func()
}

type startRequestClient struct {
	active       bool
	missingGroup bool
	groupError   int16
	unavailable  int
	missingTopic bool
	requests     []string
}

type staticRequestClient struct {
	response kmsg.Response
	err      error
}

func (client staticRequestClient) Request(context.Context, kmsg.Request) (kmsg.Response, error) {
	return client.response, client.err
}

func (staticRequestClient) Close() {}

func (client *startRequestClient) Request(
	_ context.Context,
	request kmsg.Request,
) (kmsg.Response, error) {
	topic := "policy-registered"
	switch typed := request.(type) {
	case *kmsg.MetadataRequest:
		client.requests = append(client.requests, "metadata")
		if client.missingTopic {
			return &kmsg.MetadataResponse{Topics: []kmsg.MetadataResponseTopic{{
				Topic: &topic, ErrorCode: 3,
			}}}, nil
		}
		return &kmsg.MetadataResponse{Topics: []kmsg.MetadataResponseTopic{
			{
				Topic: &topic,
				Partitions: []kmsg.MetadataResponseTopicPartition{
					{Partition: 0, Leader: 1},
				},
			},
		}}, nil
	case *kmsg.DescribeGroupsRequest:
		client.requests = append(client.requests, "describe-groups")
		if client.unavailable > 0 {
			client.unavailable--
			return &kmsg.DescribeGroupsResponse{
				Groups: []kmsg.DescribeGroupsResponseGroup{
					{
						Group:     typed.Groups[0],
						ErrorCode: kerr.CoordinatorNotAvailable.Code,
					},
				},
			}, nil
		}
		members := []kmsg.DescribeGroupsResponseGroupMember(nil)
		if client.active {
			members = append(
				members,
				kmsg.DescribeGroupsResponseGroupMember{MemberID: "active"},
			)
		}
		errorCode := client.groupError
		if client.missingGroup {
			errorCode = kerr.GroupIDNotFound.Code
		}
		return &kmsg.DescribeGroupsResponse{Groups: []kmsg.DescribeGroupsResponseGroup{
			{
				Group:     typed.Groups[0],
				ErrorCode: errorCode,
				State:     "Empty",
				Members:   members,
			},
		}}, nil
	default:
		return nil, errors.New("unexpected request")
	}
}

func (*startRequestClient) Close() {}

func (client *fakeClient) Poll(ctx context.Context, _ int) pollResult {
	client.mu.Lock()
	if len(client.polls) > 0 {
		result := client.polls[0]
		client.polls = client.polls[1:]
		client.mu.Unlock()
		return result
	}
	client.mu.Unlock()
	<-ctx.Done()
	return pollResult{errors: []error{ctx.Err()}}
}

func (client *fakeClient) Ping(context.Context) error { return client.pingErr }
func (client *fakeClient) AllowRebalance() {
	client.mu.Lock()
	client.allowed++
	onAllow := client.onAllow
	client.mu.Unlock()
	if onAllow != nil {
		onAllow()
	}
}

func (client *fakeClient) CommitRecords(_ context.Context, records ...*kgo.Record) error {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.commitFailures > 0 {
		client.commitFailures--
		return errors.New("synthetic commit failure")
	}
	client.commits = append(client.commits, records...)
	return client.commitErr
}

func (client *fakeClient) committedOffsets() []int64 {
	client.mu.Lock()
	defer client.mu.Unlock()
	offsets := make([]int64, 0, len(client.commits))
	for _, record := range client.commits {
		offsets = append(offsets, record.Offset)
	}
	return offsets
}

func (client *fakeClient) CloseAllowingRebalance() {
	if client.closeRelease != nil {
		<-client.closeRelease
	}
	client.mu.Lock()
	client.closed = true
	client.mu.Unlock()
}

func (client *fakeClient) allowCount() int {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.allowed
}

func waitForAllows(t *testing.T, client *fakeClient, count int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if client.allowCount() >= count {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("rebalance releases = %d, want %d", client.allowCount(), count)
}

type fakeProjection struct {
	mu        sync.Mutex
	projected []application.PolicyEvent
	err       error
	// failures fails that many projections with failure before err applies.
	failures int
	failure  error
}

type projectionFunc func(context.Context, application.PolicyEvent) error

func (function projectionFunc) ProjectPolicy(
	ctx context.Context,
	event application.PolicyEvent,
) error {
	return function(ctx, event)
}

func (projection *fakeProjection) ProjectPolicy(
	_ context.Context,
	event application.PolicyEvent,
) error {
	projection.mu.Lock()
	defer projection.mu.Unlock()
	projection.projected = append(projection.projected, event)
	if projection.failures > 0 {
		projection.failures--
		return projection.failure
	}
	return projection.err
}

func (projection *fakeProjection) events() []application.PolicyEvent {
	projection.mu.Lock()
	defer projection.mu.Unlock()
	return append([]application.PolicyEvent(nil), projection.projected...)
}
