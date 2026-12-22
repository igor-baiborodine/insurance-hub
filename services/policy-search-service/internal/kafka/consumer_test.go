package kafka

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/application"
)

func TestWorker_HoldsFailedProjectionWithoutCommit(t *testing.T) {
	// given
	consumer := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Offset: 0, Value: []byte(`{"policy":`)},
		{
			Offset: 1,
			Value: []byte(
				`{"policy":{"number":"SYN-230-001","from":"2026-01-01","to":"2026-12-31","policyHolder":"Synthetic Holder A"}}`,
			),
		},
		{Offset: 2, Value: []byte(`{"policy":{"number":"must-not-run"}}`)},
	}}}}
	projection := &fakeProjection{err: errors.New("writer unavailable")}
	var logs bytes.Buffer
	worker := newWorker(
		consumer,
		projection,
		slog.New(slog.NewTextHandler(&logs, nil)),
	)

	// when
	err := worker.Run(context.Background())

	// then
	if !errors.Is(err, ErrPolicyEventHeld) {
		t.Fatalf("Run() error = %v, want %v", err, ErrPolicyEventHeld)
	}
	if got := projection.events(); len(got) != 1 || got[0].Number != "SYN-230-001" {
		t.Fatalf("projected events = %+v", got)
	}
	if got := consumer.committedOffsets(); !slices.Equal(got, []int64{0}) {
		t.Fatalf("committed offsets = %v, want only the skipped malformed record", got)
	}
	if consumer.allowCount() == 0 {
		t.Fatal("worker did not release a blocked rebalance")
	}
	if bytes.Contains(logs.Bytes(), []byte("Synthetic Holder A")) ||
		bytes.Contains(logs.Bytes(), []byte("SYN-230-001")) {
		t.Fatalf("diagnostic exposed event payload: %s", logs.String())
	}
}

func TestWorker_SkipsAndCommitsPermanentlyMalformedEvents(t *testing.T) {
	for name, payload := range map[string]string{
		"invalid envelope": `{"policy":`,
		"missing policy":   `{}`,
		"null policy":      `{"policy":null}`,
		"missing number":   `{"policy":{"from":"2026-01-01","policyHolder":"SYN-230-BAD"}}`,
		"null number":      `{"policy":{"number":null,"policyHolder":"SYN-230-BAD"}}`,
		"empty number":     `{"policy":{"number":"","policyHolder":"SYN-230-BAD"}}`,
		"invalid date":     `{"policy":{"number":"SYN-230-BAD","from":"06/30/2026"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			// given
			consumer := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
				{Offset: 0, Value: []byte(payload)},
				{Offset: 1, Value: []byte(`{"policy":{"number":"SYN-230-002"}}`)},
			}}}}
			projection := &fakeProjection{}
			var logs bytes.Buffer
			worker := newWorker(
				consumer,
				projection,
				slog.New(slog.NewTextHandler(&logs, nil)),
			)
			outcomes := make(chan string, 2)
			worker.observe = func(ctx context.Context, _ string) (context.Context, func(context.Context, string, error)) {
				return ctx, func(_ context.Context, outcome string, _ error) { outcomes <- outcome }
			}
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
			if got := projection.events(); len(got) != 1 ||
				got[0].Number != "SYN-230-002" {
				t.Fatalf("projected events = %+v", got)
			}
			if got := consumer.committedOffsets(); !slices.Equal(got, []int64{0, 1}) {
				t.Fatalf("committed offsets = %v, want [0 1]", got)
			}
			if first, second := <-outcomes, <-outcomes; first != "malformed" ||
				second != "success" {
				t.Fatalf("outcomes = %q, %q", first, second)
			}
			if strings.Count(logs.String(), "malformed policy event skipped") != 1 ||
				strings.Contains(logs.String(), "SYN-230-BAD") {
				t.Fatalf(
					"malformed logs = %q, want one fixed warning",
					logs.String(),
				)
			}
		})
	}
}

func TestWorker_CommitFailureStopsWithUncertainCommit(t *testing.T) {
	// given
	consumer := &fakeClient{
		polls: []pollResult{{records: []*kgo.Record{
			{Offset: 0, Value: []byte(`{"policy":{"number":"SYN-230-003"}}`)},
			{Offset: 1, Value: []byte(`{"policy":{"number":"must-not-run"}}`)},
		}}},
		commitErr: errors.New("synthetic commit failure"),
	}
	projection := &fakeProjection{}
	var logs bytes.Buffer
	worker := newWorker(consumer, projection, slog.New(slog.NewTextHandler(&logs, nil)))
	commitFailures := make(chan string, 1)
	worker.commitFailure = func(_ context.Context, eventType string) {
		commitFailures <- eventType
	}

	// when
	err := worker.Run(context.Background())

	// then
	if !errors.Is(err, ErrPolicyEventCommitUncertain) {
		t.Fatalf("Run() error = %v, want %v", err, ErrPolicyEventCommitUncertain)
	}
	if got := projection.events(); len(got) != 1 || got[0].Number != "SYN-230-003" {
		t.Fatalf("projected events = %+v", got)
	}
	select {
	case eventType := <-commitFailures:
		if eventType != "registered" {
			t.Fatalf("commit failure event type = %q", eventType)
		}
	default:
		t.Fatal("commit failure was not recorded")
	}
	if strings.Contains(logs.String(), "synthetic commit failure") {
		t.Fatalf("commit failure logs = %q", logs.String())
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
		{records: []*kgo.Record{
			{Offset: 7, Value: []byte(`{"policy":{"number":"SYN-230-004"}}`)},
		}},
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
	for _, private := range []string{sentinel, "1042", "SYN-230-004"} {
		if strings.Contains(logs, private) {
			t.Fatalf("data loss warning exposes %q", private)
		}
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
		Value: []byte(`{"policy":{"number":"SYN-230-TRACE","policyHolder":"Synthetic"}}`),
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
		Brokers: []string{"kafka.example:9093"}, Group: "policy-search-service",
		Topic: "policy-registered", ClientID: "policy-registered-listener",
		EventType: "registered", CACert: []byte(" \n\t"),
	}

	// when
	worker, err := NewWorker(settings, &fakeProjection{}, slog.Default())

	// then
	if worker != nil || err == nil || !strings.Contains(err.Error(), "empty CA certificate") {
		t.Fatalf("NewWorker() = (%v, %v)", worker, err)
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

func TestDecode_PreservesOptionalDatesAndRejectsInvalidDate(t *testing.T) {
	// given / when
	got, err := decode(
		[]byte(
			`{"policy":{"number":"P1","from":null,"to":"2026-06-30","policyHolder":"Holder"}}`,
		),
	)

	// then
	if err != nil || got.From != nil || got.To == nil || got.To.String() != "2026-06-30" {
		t.Fatalf("decoded event = %+v, error = %v", got, err)
	}
	for _, value := range []string{`"06/30/2026"`, `[2026,1]`, `[0,1,1]`, `[2026,13,1]`, `{}`} {
		if _, err := decode(
			[]byte(`{"policy":{"number":"P1","from":` + value + `}}`),
		); err == nil {
			t.Fatalf("invalid date %s accepted", value)
		}
	}
}

type fakeClient struct {
	mu        sync.Mutex
	polls     []pollResult
	allowed   int
	commits   []*kgo.Record
	commitErr error
	closed    bool
}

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

func (*fakeClient) Ping(context.Context) error { return nil }
func (client *fakeClient) AllowRebalance() {
	client.mu.Lock()
	client.allowed++
	client.mu.Unlock()
}

func (client *fakeClient) CommitRecords(_ context.Context, records ...*kgo.Record) error {
	client.mu.Lock()
	client.commits = append(client.commits, records...)
	client.mu.Unlock()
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
	projection.projected = append(projection.projected, event)
	projection.mu.Unlock()
	return projection.err
}

func (projection *fakeProjection) events() []application.PolicyEvent {
	projection.mu.Lock()
	defer projection.mu.Unlock()
	return append([]application.PolicyEvent(nil), projection.projected...)
}
