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

	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/domain"
)

const validRegistration = `{"policy":{"number":"SYN-363","from":[2026,2,3],` +
	`"to":[2027,2,2],"policyHolder":"Synthetic Holder","productCode":"HSI",` +
	`"totalPremium":9007199254740993.1234567,"agentLogin":null}}`

func TestDecode_PreservesAcceptedRegistrationMapping(t *testing.T) {
	for _, test := range []struct {
		name    string
		key     string
		payload string
		premium string
	}{
		{"string identity and numeric premium", "SYN-363", validRegistration, "9007199254740993.1234567"},
		{
			"numeric identity and quoted premium",
			"363",
			`{"unknown":true,"policy":{"number":363,"from":[2026,2,3],` +
				`"to":[2027,2,2],"policyHolder":"Synthetic Holder","productCode":"HSI",` +
				`"totalPremium":"12.3400"}}`,
			"12.3400",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			// when
			got, err := decode([]byte(test.key), []byte(test.payload))
			// then
			if err != nil {
				t.Fatal(err)
			}
			if got.Number() != test.key || got.From().Parts() != [3]int{2026, 2, 3} ||
				got.To().Parts() != [3]int{2027, 2, 2} ||
				got.PolicyHolder() != "Synthetic Holder" || got.ProductCode() != "HSI" ||
				got.TotalPremium() != test.premium || got.AgentLogin() != nil {
				t.Fatalf("decoded registration = %+v", got)
			}
		})
	}
}

func TestDecode_RejectsInvalidRecords(t *testing.T) {
	tests := []struct {
		name    string
		key     []byte
		payload []byte
	}{
		{"missing key", nil, []byte(validRegistration)},
		{"mismatched key", []byte("OTHER"), []byte(validRegistration)},
		{"malformed envelope", []byte("SYN-363"), []byte(`{"policy":`)},
		{
			"invalid UTF-8 text",
			[]byte("SYN-363"),
			bytes.Replace(
				[]byte(validRegistration),
				[]byte("Synthetic Holder"),
				[]byte{'S', 0xff},
				1,
			),
		},
		{"missing policy", []byte("SYN-363"), []byte(`{}`)},
		{
			"missing holder",
			[]byte("SYN-363"),
			[]byte(`{"policy":{"number":"SYN-363","from":[2026,2,3],` +
				`"to":[2027,2,2],"productCode":"HSI","totalPremium":1}}`),
		},
		{
			"invalid date",
			[]byte("SYN-363"),
			[]byte(`{"policy":{"number":"SYN-363","from":[2026,2,30],` +
				`"to":[2027,2,2],"policyHolder":"holder","productCode":"HSI",` +
				`"totalPremium":1}}`),
		},
		{
			"fractional numeric identity",
			[]byte("363.1"),
			[]byte(`{"policy":{"number":363.1,"from":[2026,2,3],` +
				`"to":[2027,2,2],"policyHolder":"holder","productCode":"HSI",` +
				`"totalPremium":1}}`),
		},
		{
			"oversized record",
			[]byte("SYN-363"),
			bytes.Repeat([]byte("x"), maximumRecordBytes),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// when
			_, err := decode(test.key, test.payload)

			// then
			if err == nil {
				t.Fatal("invalid registration accepted")
			}
		})
	}
}

func TestWorker_HandlesOneRecordWithTraceAndSafeOutcome(t *testing.T) {
	// given
	ctx, cancel := context.WithCancel(context.Background())
	client := &fakeClient{polls: []pollResult{{records: []*kgo.Record{{
		Key: []byte("SYN-363"), Value: []byte(validRegistration),
		Headers: []kgo.RecordHeader{{
			Key: "traceparent",
			Value: []byte(
				"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
			),
		}},
	}}}}}
	generated := make(chan trace.SpanContext, 1)
	generator := &fakeGenerator{execute: func(
		operationCtx context.Context,
		_ domain.PolicyRegistration,
	) (application.GenerationResult, error) {
		generated <- trace.SpanContextFromContext(operationCtx)
		cancel()
		return application.GenerationResult{ObjectKey: "2026/02/SYN-363.pdf"}, nil
	}}
	finished := make(chan string, 1)
	worker := newWorker(client, generator.Execute, slog.Default())
	worker.propagator = propagation.TraceContext{}
	worker.observe = func(ctx context.Context, eventType string) (
		context.Context,
		func(context.Context, string, error),
	) {
		if eventType != "registered" {
			t.Fatalf("event type = %q", eventType)
		}
		return ctx, func(_ context.Context, outcome string, _ error) { finished <- outcome }
	}

	// when
	err := worker.Run(ctx)
	// then
	if err != nil {
		t.Fatal(err)
	}
	spanContext := <-generated
	if !spanContext.IsRemote() ||
		spanContext.TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("trace context = %v", spanContext)
	}
	if outcome := <-finished; outcome != "success" {
		t.Fatalf("outcome = %q", outcome)
	}
	if client.commitCount() != 1 {
		t.Fatalf("commits = %d, want the handled record", client.commitCount())
	}
	if client.pollLimit() != 1 || client.allowCount() == 0 {
		t.Fatalf(
			"poll limit = %d, rebalance releases = %d",
			client.pollLimit(),
			client.allowCount(),
		)
	}
}

func TestWorker_HandlerFailureDoesNotLatchReadiness(t *testing.T) {
	// given
	ctx, cancel := context.WithCancel(context.Background())
	client := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Key: []byte("SYN-363"), Value: []byte(validRegistration)},
	}}}}
	firstHandled := make(chan struct{})
	generator := &fakeGenerator{execute: func(
		context.Context,
		domain.PolicyRegistration,
	) (application.GenerationResult, error) {
		close(firstHandled)
		cancel()
		return application.GenerationResult{}, errors.New("private dependency failure")
	}}
	worker := newWorker(
		client,
		generator.Execute,
		slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	)
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	<-firstHandled
	runErr := <-done
	readinessCtx, cancelReadiness := context.WithTimeout(context.Background(), time.Second)
	defer cancelReadiness()
	readinessErr := worker.Check(readinessCtx)

	// then
	if readinessErr != nil {
		t.Fatalf("readiness error = %v", readinessErr)
	}
	if runErr != nil {
		t.Fatalf("worker run error = %v", runErr)
	}
}

func TestWorker_HandlerFailureStopsFetchedBatch(t *testing.T) {
	// given
	// A real poll is capped at one record; this defensive case preserves the established
	// Policy Search and Dashboard rule if a client ever returns a larger batch.
	ctx, cancel := context.WithCancel(context.Background())
	client := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Key: []byte("SYN-363"), Value: []byte(validRegistration)},
		{Key: []byte("SYN-363"), Value: []byte(validRegistration)},
	}}}}
	calls := 0
	worker := newWorker(client, GenerateDocument(func(
		context.Context,
		domain.PolicyRegistration,
	) (application.GenerationResult, error) {
		calls++
		cancel()
		return application.GenerationResult{}, errors.New("private dependency failure")
	}), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))

	// when
	err := worker.Run(ctx)
	// then
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || client.commitCount() != 0 {
		t.Fatalf(
			"failed fetched batch handler calls = %d, commits = %d, want 1 and 0",
			calls,
			client.commitCount(),
		)
	}
}

func TestWorker_RetriesFailedGenerationInPlaceUntilItSucceeds(t *testing.T) {
	// given
	client := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Key: []byte("SYN-363"), Value: []byte(validRegistration)},
	}}}}
	var logs bytes.Buffer
	worker := newWorker(
		client,
		failingGenerator(2, errors.New("private dependency failure")).Execute,
		slog.New(slog.NewTextHandler(&logs, nil)),
	)
	outcomes := recordOutcomes(worker)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForOutcomes(t, outcomes, 3)
	cancel()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	if got := outcomes(); !slices.Equal(got, []string{"error", "error", "success"}) {
		t.Fatalf("outcomes = %v, want [error error success]", got)
	}
	if client.commitCount() != 1 {
		t.Fatalf("commits = %d, want 1", client.commitCount())
	}
	if got := strings.Count(logs.String(), "policy document generation failed"); got != 2 {
		t.Fatalf("handling-failure errors = %d, want 2", got)
	}
	if strings.Contains(logs.String(), "private dependency failure") {
		t.Fatalf("logs expose the raw error: %s", logs.String())
	}
}

func TestWorker_DependencyDeadlineIsHandlingFailure(t *testing.T) {
	// given
	client := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Key: []byte("SYN-363"), Value: []byte(validRegistration)},
	}}}}
	var logs bytes.Buffer
	worker := newWorker(client, failingGenerator(1, fmt.Errorf(
		"render policy document: %w",
		context.DeadlineExceeded,
	)).Execute, slog.New(slog.NewTextHandler(&logs, nil)))
	outcomes := recordOutcomes(worker)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForOutcomes(t, outcomes, 2)
	cancel()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	if got := outcomes(); !slices.Equal(got, []string{"error", "success"}) {
		t.Fatalf("outcomes = %v, want [error success]", got)
	}
	if strings.Count(logs.String(), "policy document generation failed") != 1 {
		t.Fatalf("logs = %q, want one fixed handling-failure error", logs.String())
	}
}

func TestWorker_SkipsARecordWhoseRetriesAreExhausted(t *testing.T) {
	// given
	client := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Key: []byte("SYN-363"), Value: []byte(validRegistration), Offset: 0},
		{Key: []byte("SYN-363"), Value: []byte(validRegistration), Offset: 1},
	}}}}
	var logs bytes.Buffer
	worker := newWorker(
		client,
		failingGenerator(4, errors.New("private dependency failure")).Execute,
		slog.New(slog.NewTextHandler(&logs, nil)),
	)
	outcomes := recordOutcomes(worker)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForOutcomes(t, outcomes, 6)
	cancel()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	want := []string{"error", "error", "error", "error", "exhausted", "success"}
	if got := outcomes(); !slices.Equal(got, want) {
		t.Fatalf("outcomes = %v, want %v", got, want)
	}
	if client.commitCount() != 2 || client.commits[0].Offset != 0 ||
		client.commits[1].Offset != 1 {
		t.Fatalf(
			"commits = %d, want the skipped record and the next one",
			client.commitCount(),
		)
	}
	if got := strings.Count(logs.String(), "policy event skipped after retries"); got != 1 {
		t.Fatalf("skip errors = %d, want 1", got)
	}
}

func TestWorker_GivesUpACommitWhoseRetriesAreExhausted(t *testing.T) {
	// given
	client := &fakeClient{
		polls: []pollResult{{records: []*kgo.Record{
			{Key: []byte("SYN-363"), Value: []byte(validRegistration), Offset: 0},
			{Key: []byte("SYN-363"), Value: []byte(validRegistration), Offset: 1},
		}}},
		commitFailures: 4,
	}
	worker := newWorker(client, failingGenerator(0, nil).Execute, slog.Default())
	outcomes := recordOutcomes(worker)
	failures := 0
	worker.commitFailure = func(context.Context, string) { failures++ }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForOutcomes(t, outcomes, 5)
	cancel()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	want := []string{"error", "error", "error", "error", "success"}
	if got := outcomes(); !slices.Equal(got, want) || failures != 4 ||
		client.commits[4].Offset != 1 {
		t.Fatalf("outcomes = %v, commit failures = %d, want %v and 4", got, failures, want)
	}
}

func TestWorker_RetriesFailedCommitWithoutRegenerating(t *testing.T) {
	// given
	client := &fakeClient{
		polls: []pollResult{{records: []*kgo.Record{
			{Key: []byte("SYN-363"), Value: []byte(validRegistration)},
		}}},
		commitFailures: 1,
	}
	generations := 0
	worker := newWorker(client, GenerateDocument(func(
		context.Context,
		domain.PolicyRegistration,
	) (application.GenerationResult, error) {
		generations++
		return application.GenerationResult{ObjectKey: "2026/02/SYN-363.pdf"}, nil
	}), slog.Default())
	outcomes := recordOutcomes(worker)
	commitFailures := 0
	worker.commitFailure = func(_ context.Context, eventType string) {
		if eventType != "registered" {
			t.Errorf("commit failure event type = %q", eventType)
		}
		commitFailures++
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForOutcomes(t, outcomes, 2)
	cancel()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	if generations != 1 || client.commitCount() != 2 || commitFailures != 1 {
		t.Fatalf(
			"commit retry = generations:%d commit attempts:%d failures:%d",
			generations,
			client.commitCount(),
			commitFailures,
		)
	}
	if got := outcomes(); !slices.Equal(got, []string{"error", "success"}) {
		t.Fatalf("outcomes = %v, want [error success]", got)
	}
}

func TestWorker_ShutdownDuringRetryWaitCommitsNothing(t *testing.T) {
	// given
	client := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Key: []byte("SYN-363"), Value: []byte(validRegistration)},
	}}}}
	worker := newWorker(
		client,
		failingGenerator(-1, errors.New("private dependency failure")).Execute,
		slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	)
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
	if client.commitCount() != 0 {
		t.Fatalf("commits = %d, want none", client.commitCount())
	}
	if got := outcomes(); !slices.Equal(got, []string{"error", "cancelled"}) {
		t.Fatalf("outcomes = %v, want [error cancelled]", got)
	}
}

func TestWorker_LostAssignmentDropsTheRestOfTheBatch(t *testing.T) {
	// given
	client := &fakeClient{polls: []pollResult{
		{records: []*kgo.Record{
			{Key: []byte("SYN-363"), Value: []byte(validRegistration), Offset: 0},
			{Key: []byte("SYN-363"), Value: []byte(validRegistration), Offset: 1},
		}},
		{
			records: []*kgo.Record{
				{
					Key:    []byte("SYN-363"),
					Value:  []byte(validRegistration),
					Offset: 5,
				},
			},
		},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	var worker *Worker
	worker = newWorker(client, GenerateDocument(func(
		context.Context,
		domain.PolicyRegistration,
	) (application.GenerationResult, error) {
		calls++
		if calls == 1 {
			worker.assigned.Store(false)
			return application.GenerationResult{}, errors.New(
				"private dependency failure",
			)
		}
		cancel()
		return application.GenerationResult{ObjectKey: "2026/02/SYN-363.pdf"}, nil
	}), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	// The released rebalance completes and the partition is assigned again.
	client.onAllow = func() { worker.assigned.Store(true) }
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()

	// then
	if err := waitForRun(t, done); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || client.commitCount() != 1 || client.commits[0].Offset != 5 {
		t.Fatalf(
			"lost batch = generations:%d commits:%d, want only the next owner's record",
			calls,
			client.commitCount(),
		)
	}
}

func TestWorker_CheckStaysReadyWhileRetrying(t *testing.T) {
	// given
	client := &fakeClient{polls: []pollResult{{records: []*kgo.Record{
		{Key: []byte("SYN-363"), Value: []byte(validRegistration)},
	}}}}
	worker := newWorker(
		client,
		failingGenerator(-1, errors.New("private dependency failure")).Execute,
		slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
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

func failingGenerator(count int, err error) *fakeGenerator {
	var mu sync.Mutex
	calls := 0
	return &fakeGenerator{execute: func(
		context.Context,
		domain.PolicyRegistration,
	) (application.GenerationResult, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if count < 0 || calls <= count {
			return application.GenerationResult{}, err
		}
		return application.GenerationResult{ObjectKey: "2026/02/SYN-363.pdf"}, nil
	}}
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

func TestWorker_FetchErrorLogsFixedErrorAndKeepsRunning(t *testing.T) {
	// given
	ctx, cancel := context.WithCancel(context.Background())
	sentinel := "SENTINEL-550-FETCH"
	client := &fakeClient{polls: []pollResult{
		{errors: []error{errors.New(sentinel)}},
		{
			records: []*kgo.Record{
				{Key: []byte("SYN-363"), Value: []byte(validRegistration)},
			},
		},
	}}
	generated := 0
	generator := &fakeGenerator{execute: func(
		context.Context,
		domain.PolicyRegistration,
	) (application.GenerationResult, error) {
		generated++
		cancel()
		return application.GenerationResult{ObjectKey: "2026/02/SYN-363.pdf"}, nil
	}}
	var output bytes.Buffer
	worker := newWorker(client, generator.Execute, slog.New(slog.NewTextHandler(&output, nil)))

	// when
	err := worker.Run(ctx)
	// then
	if err != nil {
		t.Fatal(err)
	}
	if generated != 1 || client.commitCount() != 1 {
		t.Fatalf(
			"after fetch error = generated:%d commits:%d, want the next record handled",
			generated,
			client.commitCount(),
		)
	}
	logs := output.String()
	if strings.Count(logs, "policy event fetch failed") != 1 ||
		strings.Contains(logs, "kafka data loss detected") {
		t.Fatalf("fetch error logs = %q, want one fixed error", logs)
	}
	for _, private := range []string{sentinel, "SYN-363"} {
		if strings.Contains(logs, private) {
			t.Fatalf("fetch error log exposes %q", private)
		}
	}
}

func TestWorker_DataLossLogsFixedWarningAndKeepsRunning(t *testing.T) {
	// given
	ctx, cancel := context.WithCancel(context.Background())
	sentinel := "SENTINEL-550"
	client := &fakeClient{polls: []pollResult{
		{errors: []error{&kgo.ErrDataLoss{
			Topic: sentinel, Partition: 0, ConsumedTo: 1042, ResetTo: 7,
		}}},
		{
			records: []*kgo.Record{
				{Key: []byte("SYN-363"), Value: []byte(validRegistration)},
			},
		},
	}}
	generated := 0
	generator := &fakeGenerator{execute: func(
		context.Context,
		domain.PolicyRegistration,
	) (application.GenerationResult, error) {
		generated++
		cancel()
		return application.GenerationResult{ObjectKey: "2026/02/SYN-363.pdf"}, nil
	}}
	var output bytes.Buffer
	worker := newWorker(client, generator.Execute, slog.New(slog.NewTextHandler(&output, nil)))

	// when
	err := worker.Run(ctx)
	// then
	if err != nil {
		t.Fatal(err)
	}
	if generated != 1 || client.commitCount() != 1 {
		t.Fatalf(
			"after data loss = generated:%d commits:%d, want the next record handled",
			generated,
			client.commitCount(),
		)
	}
	logs := output.String()
	if strings.Count(logs, "kafka data loss detected") != 1 ||
		strings.Contains(logs, "policy event fetch failed") {
		t.Fatalf("data loss logs = %q, want one fixed warning", logs)
	}
	for _, private := range []string{sentinel, "1042", "SYN-363"} {
		if strings.Contains(logs, private) {
			t.Fatalf("data loss warning exposes %q", private)
		}
	}
}

func TestWorker_CheckRequiresReachableKafkaAndStableAssignment(t *testing.T) {
	t.Run("Kafka unavailable", func(t *testing.T) {
		// given
		client := &fakeClient{pingErr: errors.New("private broker failure")}
		var output bytes.Buffer
		worker := newWorker(
			client,
			(&fakeGenerator{}).Execute,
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
		if failures != 1 || reasons != 1 ||
			strings.Contains(logs, "private broker failure") {
			t.Fatalf(
				"readiness logs = %q, want one fixed kafka_unavailable reason",
				logs,
			)
		}
	})

	t.Run("stable assignment", func(t *testing.T) {
		// given
		worker := newWorker(&fakeClient{}, (&fakeGenerator{}).Execute, slog.Default())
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
	})

	t.Run("assignment unavailable", func(t *testing.T) {
		// given
		worker := newWorker(
			&fakeClient{},
			(&fakeGenerator{}).Execute,
			slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		)
		worker.assigned.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		// when
		err := worker.Check(ctx)

		// then
		if err == nil || !strings.Contains(err.Error(), "group assignment unavailable") {
			t.Fatalf("readiness error = %v", err)
		}
	})
}

func TestKafkaHeaderCarrier_UpdatesAndListsFixedHeaders(t *testing.T) {
	carrier := kafkaHeaderCarrier{{Key: "traceparent", Value: []byte("before")}}
	carrier.Set("traceparent", "after")
	carrier.Set("missing", "ignored")
	if got := carrier.Get("traceparent"); got != "after" {
		t.Fatalf("traceparent = %q", got)
	}
	if keys := carrier.Keys(); len(keys) != 1 || keys[0] != "traceparent" {
		t.Fatalf("keys = %v", keys)
	}
}

func TestWorker_InvalidRecordIsConsumedWithoutCallingGenerator(t *testing.T) {
	// given
	ctx, cancel := context.WithCancel(context.Background())
	client := &fakeClient{polls: []pollResult{{records: []*kgo.Record{{
		Key: []byte("OTHER"), Value: []byte(validRegistration),
	}}}}}
	generator := &fakeGenerator{execute: func(
		context.Context,
		domain.PolicyRegistration,
	) (application.GenerationResult, error) {
		t.Fatal("invalid registration reached generation")
		return application.GenerationResult{}, nil
	}}
	var output bytes.Buffer
	worker := newWorker(client, generator.Execute, slog.New(slog.NewTextHandler(&output, nil)))
	worker.observe = func(ctx context.Context, _ string) (
		context.Context,
		func(context.Context, string, error),
	) {
		return ctx, func(_ context.Context, outcome string, _ error) {
			if outcome != "malformed" {
				t.Errorf("outcome = %q", outcome)
			}
			cancel()
		}
	}

	// when
	err := worker.Run(ctx)
	// then
	if err != nil {
		t.Fatalf("invalid record handling = %v", err)
	}
	if client.commitCount() != 1 {
		t.Fatalf("commits = %d, want the skipped malformed record", client.commitCount())
	}
	logs := output.String()
	if strings.Count(logs, `msg="malformed policy event skipped"`) != 1 ||
		!strings.Contains(logs, "level=WARN") || strings.Contains(logs, "OTHER") {
		t.Fatalf("malformed skip logs = %q, want one fixed warning without the key", logs)
	}
}

func TestWorker_ShutdownReleasesAndClosesWithoutCommit(t *testing.T) {
	// given
	client := &fakeClient{}
	worker := newWorker(client, (&fakeGenerator{}).Execute, slog.Default())
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	// when
	err := worker.Shutdown(ctx)

	// then
	if err != nil || client.commitCount() != 0 || !client.closedState() ||
		client.allowCount() == 0 {
		t.Fatalf(
			"shutdown = commits:%d closed:%t allowed:%d err:%v",
			client.commitCount(),
			client.closedState(),
			client.allowCount(),
			err,
		)
	}
}

func TestWorker_ShutdownIsBoundedByDeadline(t *testing.T) {
	// given
	release := make(chan struct{})
	client := &fakeClient{closeRelease: release}
	worker := newWorker(client, (&fakeGenerator{}).Execute, slog.Default())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	// when
	err := worker.Shutdown(ctx)
	close(release)

	// then
	if !errors.Is(err, context.DeadlineExceeded) || client.allowCount() == 0 ||
		client.commitCount() != 0 {
		t.Fatalf(
			"bounded shutdown error = %v, rebalance releases = %d, commits = %d",
			err,
			client.allowCount(),
			client.commitCount(),
		)
	}
}

func TestNewWorker_DefersConsumerAndRejectsInvalidCA(t *testing.T) {
	// given
	server := httptest.NewTLSServer(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
	)
	certificate := pem.EncodeToMemory(
		&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw},
	)
	server.Close()
	settings := Settings{
		Brokers: []string{"kafka.example:9093"}, Group: "document-service",
		Topic: "policy-registered", ClientID: "policy-registered-document-listener",
		CACert: certificate, EventType: "registered",
	}

	// when
	worker, err := NewWorker(settings, (&fakeGenerator{}).Execute, slog.Default())
	invalid, invalidErr := NewWorker(
		Settings{
			Brokers:   settings.Brokers,
			Group:     settings.Group,
			Topic:     settings.Topic,
			ClientID:  settings.ClientID,
			EventType: settings.EventType,
			CACert:    []byte("private"),
		},
		(&fakeGenerator{}).Execute,
		slog.Default(),
	)

	// then
	if err != nil || worker.client != nil || worker.preflight == nil {
		t.Fatalf("deferred worker = (%v, %v)", worker, err)
	}
	if worker.retryInitial != time.Second || maxRetries != 3 {
		t.Fatalf("retry = %s x%d, want 1s x3", worker.retryInitial, maxRetries)
	}
	if invalid != nil || invalidErr == nil ||
		!strings.Contains(invalidErr.Error(), "invalid CA") {
		t.Fatalf("invalid CA result = (%v, %v)", invalid, invalidErr)
	}
}

func TestVerifyStartable_RequiresTopicAndInactiveGroupOnly(t *testing.T) {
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
				"document-service",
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
	err := verifyStartable(ctx, &client, "policy-registered", "document-service")

	// then
	if err == nil || !strings.Contains(err.Error(), "group coordinator unavailable") {
		t.Fatalf("verifyStartable() error = %v, want coordinator unavailable", err)
	}
}

func TestResetLogger_ReportsOnlyOffsetResetsWithFixedWarning(t *testing.T) {
	// given
	var output bytes.Buffer
	// Dropping the timestamp keeps its digits out of the leak check.
	handler := slog.NewJSONHandler(&output, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			if attr.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return attr
		},
	})
	adapter := resetLogger{logger: slog.New(handler)}
	sentinel := "SENTINEL-550"

	// when
	adapter.Log(
		kgo.LogLevelInfo,
		"received OFFSET_OUT_OF_RANGE on the first fetch, resetting to the configured "+
			"ConsumeResetOffset",
		"topic", sentinel, "partition", int32(0), "prior_offset", int64(42),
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
		if len(record) != 2 || record["level"] != "WARN" ||
			record["msg"] != "kafka offset reset to earliest" {
			t.Fatalf("reset warning = %s, want only the fixed warning", line)
		}
	}
	if strings.Contains(output.String(), sentinel) || strings.Contains(output.String(), "42") {
		t.Fatalf("reset warning leaked franz-go values: %s", output.String())
	}
	if level := adapter.Level(); level != kgo.LogLevelInfo {
		t.Fatalf("Level() = %v, want info", level)
	}
}

func TestWorker_PreflightConstructsConsumerOnlyAfterGuard(t *testing.T) {
	// given
	consumer := &fakeClient{}
	calls := 0
	worker := &Worker{preflight: func(context.Context) (consumerClient, error) {
		calls++
		return consumer, nil
	}}
	// when
	err := worker.Preflight(context.Background())
	repeatedErr := worker.Preflight(context.Background())

	// then
	if err != nil {
		t.Fatal(err)
	}
	if worker.client != consumer || calls != 1 {
		t.Fatalf("preflight client = %v, calls = %d", worker.client, calls)
	}
	if repeatedErr != nil || calls != 1 {
		t.Fatalf("repeated preflight = %v, calls = %d", repeatedErr, calls)
	}
}

func TestWorker_PreflightFailsClosedWithoutUsableConsumer(t *testing.T) {
	// given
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
			// when
			err := test.worker.Preflight(context.Background())

			// then
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("Preflight() error = %v, want %q", err, test.wantError)
			}
		})
	}
}

func TestReadTopicPartitions_ValidatesBrokerResponseShape(t *testing.T) {
	topic := "policy-registered"
	t.Run("duplicate topic partition", func(t *testing.T) {
		// given
		client := staticRequestClient{response: &kmsg.MetadataResponse{
			Topics: []kmsg.MetadataResponseTopic{{
				Topic: &topic,
				Partitions: []kmsg.MetadataResponseTopicPartition{
					{Partition: 0, Leader: 1}, {Partition: 0, Leader: 1},
				},
			}},
		}}
		// when
		_, err := readTopicPartitions(context.Background(), client, topic)

		// then
		if err == nil ||
			!strings.Contains(err.Error(), "duplicate partition") {
			t.Fatalf("readTopicPartitions() error = %v", err)
		}
	})
	t.Run("unavailable topic partition", func(t *testing.T) {
		// given
		client := staticRequestClient{response: &kmsg.MetadataResponse{
			Topics: []kmsg.MetadataResponseTopic{
				{
					Topic: &topic,
					Partitions: []kmsg.MetadataResponseTopicPartition{
						{Partition: 0, Leader: -1},
					},
				},
			},
		}}
		// when
		_, err := readTopicPartitions(context.Background(), client, topic)

		// then
		if err == nil ||
			!strings.Contains(err.Error(), "partition unavailable") {
			t.Fatalf("readTopicPartitions() error = %v", err)
		}
	})
}

type fakeGenerator struct {
	execute func(context.Context, domain.PolicyRegistration) (application.GenerationResult, error)
}

type startRequestClient struct {
	active       bool
	missingGroup bool
	groupError   int16
	unavailable  int
	missingTopic bool
	requests     []string
}

func (client *startRequestClient) Request(
	_ context.Context,
	request kmsg.Request,
) (kmsg.Response, error) {
	topic := "policy-registered"
	switch typed := request.(type) {
	case *kmsg.MetadataRequest:
		client.requests = append(client.requests, "metadata")
		if client.missingTopic {
			return &kmsg.MetadataResponse{Topics: []kmsg.MetadataResponseTopic{
				{Topic: &topic, ErrorCode: kerr.UnknownTopicOrPartition.Code},
			}}, nil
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

type staticRequestClient struct {
	response kmsg.Response
	err      error
}

func (client staticRequestClient) Request(context.Context, kmsg.Request) (kmsg.Response, error) {
	return client.response, client.err
}

func (staticRequestClient) Close() {}

func (generator *fakeGenerator) Execute(
	ctx context.Context,
	registration domain.PolicyRegistration,
) (application.GenerationResult, error) {
	if generator.execute == nil {
		return application.GenerationResult{}, nil
	}
	return generator.execute(ctx, registration)
}

type fakeClient struct {
	mu             sync.Mutex
	polls          []pollResult
	pollCount      int
	secondPollGate <-chan struct{}
	limit          int
	allowed        int
	commits        []*kgo.Record
	closed         bool
	pingErr        error
	commitErr      error
	closeRelease   <-chan struct{}
	// commitFailures fails that many commit attempts before commitErr applies.
	commitFailures int
	// onAllow runs on each released rebalance, for example to complete a reassignment.
	onAllow func()
}

func (client *fakeClient) Poll(ctx context.Context, limit int) pollResult {
	client.mu.Lock()
	client.limit = limit
	client.pollCount++
	pollCount := client.pollCount
	gate := client.secondPollGate
	if len(client.polls) > 0 {
		result := client.polls[0]
		client.polls = client.polls[1:]
		client.mu.Unlock()
		if pollCount == 2 && gate != nil {
			select {
			case <-gate:
			case <-ctx.Done():
				return pollResult{errors: []error{ctx.Err()}}
			}
		}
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
	client.commits = append(client.commits, records...)
	if client.commitFailures > 0 {
		client.commitFailures--
		return errors.New("synthetic commit failure")
	}
	return client.commitErr
}

func (client *fakeClient) CloseAllowingRebalance() {
	if client.closeRelease != nil {
		<-client.closeRelease
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	client.closed = true
}

func (client *fakeClient) pollLimit() int {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.limit
}

func (client *fakeClient) allowCount() int {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.allowed
}

func (client *fakeClient) commitCount() int {
	client.mu.Lock()
	defer client.mu.Unlock()
	return len(client.commits)
}

func (client *fakeClient) closedState() bool {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.closed
}
