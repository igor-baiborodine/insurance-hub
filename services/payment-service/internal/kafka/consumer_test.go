package kafka

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/domain"
)

const topic = "policy-registered"

func TestNewWorker_DefersClientAndRejectsInvalidCA(t *testing.T) {
	// given
	settings := Settings{
		Brokers: []string{"kafka.example:9093"}, Topic: topic,
		ClientID: "payment-service", CACert: testCertificate(t),
	}

	// when
	worker, err := NewWorker(settings)
	empty, emptyErr := NewWorker(Settings{
		Brokers: settings.Brokers, Topic: topic, ClientID: settings.ClientID,
		CACert: []byte("  \n"),
	})
	invalid, invalidErr := NewWorker(Settings{
		Brokers: settings.Brokers, Topic: topic, ClientID: settings.ClientID,
		CACert: []byte("private"),
	})

	// then
	if err != nil || worker.preflight == nil {
		t.Fatalf("deferred worker = (%v, %v)", worker, err)
	}
	if empty != nil || emptyErr == nil || !strings.Contains(emptyErr.Error(), "empty CA") {
		t.Fatalf("empty CA result = (%v, %v)", empty, emptyErr)
	}
	if invalid != nil || invalidErr == nil ||
		!strings.Contains(invalidErr.Error(), "invalid CA") {
		t.Fatalf("invalid CA result = (%v, %v)", invalid, invalidErr)
	}
}

func TestReadTopicPartitions_RequestsMetadataWithoutAutoCreation(t *testing.T) {
	// given
	client := &recordingRequestClient{response: &kmsg.MetadataResponse{
		Topics: []kmsg.MetadataResponseTopic{{
			Topic: kmsg.StringPtr(topic),
			Partitions: []kmsg.MetadataResponseTopicPartition{
				{Partition: 0, Leader: 1}, {Partition: 1, Leader: 2},
			},
		}},
	}}

	// when
	got, err := readTopicPartitions(context.Background(), client, topic)

	// then
	if err != nil || !slices.Equal(got, []int32{0, 1}) {
		t.Fatalf("readTopicPartitions() = (%v, %v)", got, err)
	}
	if len(client.requests) != 1 {
		t.Fatalf("requests = %d, want exactly one", len(client.requests))
	}
	request, ok := client.requests[0].(*kmsg.MetadataRequest)
	if !ok {
		t.Fatalf("request = %T, want *kmsg.MetadataRequest", client.requests[0])
	}
	if request.AllowAutoTopicCreation {
		t.Error("metadata request allows topic auto-creation")
	}
	if len(request.Topics) != 1 || request.Topics[0].Topic == nil ||
		*request.Topics[0].Topic != topic {
		t.Errorf("requested topics = %+v, want only %s", request.Topics, topic)
	}
}

func TestReadTopicPartitions_ValidatesBrokerResponseShape(t *testing.T) {
	const unknownTopicOrPartition = 3
	tests := []struct {
		name      string
		client    *recordingRequestClient
		wantError string
	}{
		{
			"missing topic",
			metadataClient(kmsg.MetadataResponseTopic{
				Topic: kmsg.StringPtr(topic), ErrorCode: unknownTopicOrPartition,
			}),
			"topic unavailable",
		},
		{
			"internal topic",
			metadataClient(kmsg.MetadataResponseTopic{
				Topic:      kmsg.StringPtr(topic),
				IsInternal: true,
				Partitions: []kmsg.MetadataResponseTopicPartition{
					{Partition: 0, Leader: 1},
				},
			}),
			"topic unavailable",
		},
		{
			"topic without partitions",
			metadataClient(kmsg.MetadataResponseTopic{Topic: kmsg.StringPtr(topic)}),
			"topic unavailable",
		},
		{
			"unavailable topic partition",
			metadataClient(kmsg.MetadataResponseTopic{
				Topic: kmsg.StringPtr(topic),
				Partitions: []kmsg.MetadataResponseTopicPartition{
					{Partition: 0, Leader: -1},
				},
			}),
			"partition unavailable",
		},
		{
			"duplicate topic partition",
			metadataClient(kmsg.MetadataResponseTopic{
				Topic: kmsg.StringPtr(topic),
				Partitions: []kmsg.MetadataResponseTopicPartition{
					{Partition: 0, Leader: 1}, {Partition: 0, Leader: 1},
				},
			}),
			"duplicate partition",
		},
		{
			"broker failure",
			&recordingRequestClient{
				err: errors.New("dial tcp kafka-0.data.svc:9093: refused"),
			},
			"topic unavailable",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// when
			_, err := readTopicPartitions(context.Background(), test.client, topic)

			// then
			if err == nil || !strings.Contains(err.Error(), test.wantError) ||
				strings.Contains(err.Error(), "kafka-0") {
				t.Fatalf(
					"readTopicPartitions() error = %v, want %q",
					err,
					test.wantError,
				)
			}
		})
	}
}

func TestWorker_PreflightChecksTopicOnlyOnce(t *testing.T) {
	// given
	calls := 0
	worker := &Worker{preflight: func(context.Context) error {
		calls++
		return nil
	}}

	// when
	first := worker.Preflight(context.Background())
	second := worker.Preflight(context.Background())

	// then
	if first != nil || second != nil || calls != 1 {
		t.Fatalf("Preflight() = (%v, %v), calls = %d", first, second, calls)
	}
}

func TestWorker_PreflightFailsClosed(t *testing.T) {
	// given
	guardFailure := errors.New("guard failed")
	tests := []struct {
		name      string
		worker    *Worker
		wantError string
	}{
		{name: "nil worker", wantError: "worker is required"},
		{
			name: "topic check failure",
			worker: &Worker{
				preflight: func(context.Context) error { return guardFailure },
			},
			wantError: guardFailure.Error(),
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

func TestWorker_PreflightUnreachableBrokerFailsWithinDeadline(t *testing.T) {
	// given
	worker, err := NewWorker(Settings{
		Brokers: []string{"127.0.0.1:1"}, Topic: topic,
		ClientID: "payment-service", CACert: testCertificate(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	const deadline = 300 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	started := time.Now()

	// when
	err = worker.Preflight(ctx)

	// then
	if err == nil || err.Error() != "preflight Payment registration worker: topic unavailable" {
		t.Fatalf("Preflight() error = %v, want the safe topic failure", err)
	}
	if elapsed := time.Since(started); elapsed > deadline+time.Second {
		t.Errorf("Preflight() took %v, want within %v", elapsed, deadline)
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
			err := verifyStartable(t.Context(), &client, topic, "payment-qualification")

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
	ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
	defer cancel()

	// when
	err := verifyStartable(ctx, &client, topic, "payment-qualification")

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

func TestRegistrationWorker_PreflightConstructsConsumerOnlyAfterGuard(t *testing.T) {
	// given
	consumer := &fakeConsumer{}
	inspector := &startRequestClient{}
	factory := &fakeClientFactory{inspector: inspector, consumer: consumer}
	worker, err := newRegistrationWorker(
		registrationSettings(t),
		(&fakeRegistrationOperation{}).RegisterPolicy,
		discardLogger,
		factory,
	)
	if err != nil {
		t.Fatal(err)
	}
	if worker.client != nil || factory.consumerCalls != 0 {
		t.Fatal("group consumer existed before preflight")
	}

	// when
	err = worker.Preflight(t.Context())
	// then
	if err != nil {
		t.Fatal(err)
	}
	if worker.client != consumer || factory.consumerCalls != 1 || !inspector.closed {
		t.Fatalf(
			"preflight state = client:%v consumer calls:%d inspector closed:%t",
			worker.client,
			factory.consumerCalls,
			inspector.closed,
		)
	}
}

func TestNewRegistrationWorker_RequiresFixedTopicRegistrationsAndLogger(t *testing.T) {
	// given
	settings := registrationSettings(t)
	settings.Topic = "other-topic"

	// when
	wrongTopic, wrongTopicErr := NewRegistrationWorker(
		settings,
		(&fakeRegistrationOperation{}).RegisterPolicy,
		discardLogger,
	)
	missingRegistrations, missingRegistrationsErr := NewRegistrationWorker(
		registrationSettings(t),
		nil,
		discardLogger,
	)
	missingLogger, missingLoggerErr := newRegistrationWorker(
		registrationSettings(t),
		(&fakeRegistrationOperation{}).RegisterPolicy,
		nil,
		&fakeClientFactory{},
	)

	// then
	if wrongTopic != nil || wrongTopicErr == nil || missingRegistrations != nil ||
		missingRegistrationsErr == nil || missingLogger != nil || missingLoggerErr == nil {
		t.Fatalf(
			"invalid constructors = wrong topic:(%v, %v) missing registrations:(%v, %v) "+
				"missing logger:(%v, %v)",
			wrongTopic,
			wrongTopicErr,
			missingRegistrations,
			missingRegistrationsErr,
			missingLogger,
			missingLoggerErr,
		)
	}
}

func TestRegistrationWorker_PreflightNeverConstructsConsumerWhenGuardFails(t *testing.T) {
	tests := []struct {
		name      string
		inspector *startRequestClient
		wantError string
	}{
		{
			name:      "active group",
			inspector: &startRequestClient{active: true},
			wantError: "group is not inactive",
		},
		{
			name: "group describe failure",
			inspector: &startRequestClient{
				groupError: kerr.GroupAuthorizationFailed.Code,
			},
			wantError: "group is not inactive",
		},
		{
			name:      "missing topic",
			inspector: &startRequestClient{missingTopic: true},
			wantError: "topic unavailable",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			factory := &fakeClientFactory{
				inspector: test.inspector, consumer: &fakeConsumer{},
			}
			worker, err := newRegistrationWorker(
				registrationSettings(t),
				(&fakeRegistrationOperation{}).RegisterPolicy,
				discardLogger,
				factory,
			)
			if err != nil {
				t.Fatal(err)
			}

			// when
			err = worker.Preflight(t.Context())

			// then
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("Preflight() error = %v, want %q", err, test.wantError)
			}
			if factory.consumerCalls != 0 || !test.inspector.closed ||
				worker.client != nil {
				t.Fatalf(
					"rejected preflight = consumer calls:%d inspector closed:%t client:%v",
					factory.consumerCalls,
					test.inspector.closed,
					worker.client,
				)
			}
		})
	}
}

func TestRegistrationWorker_PreflightFailsClosedWithoutUsableClients(t *testing.T) {
	tests := []struct {
		name      string
		factory   *fakeClientFactory
		wantError string
	}{
		{
			name: "inspector construction failure",
			factory: &fakeClientFactory{
				inspectorErr: errors.New("synthetic inspector failure"),
			},
			wantError: "create Kafka inspector",
		},
		{
			name:      "missing inspector",
			factory:   &fakeClientFactory{},
			wantError: "Kafka inspector is required",
		},
		{
			name: "consumer construction failure",
			factory: &fakeClientFactory{
				inspector:   &startRequestClient{},
				consumerErr: errors.New("synthetic consumer failure"),
			},
			wantError: "create Kafka consumer",
		},
		{
			name: "missing consumer",
			factory: &fakeClientFactory{
				inspector: &startRequestClient{},
			},
			wantError: "consumer is required",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			worker, err := newRegistrationWorker(
				registrationSettings(t),
				(&fakeRegistrationOperation{}).RegisterPolicy,
				discardLogger,
				test.factory,
			)
			if err != nil {
				t.Fatal(err)
			}

			// when
			err = worker.Preflight(t.Context())

			// then
			if err == nil || !strings.Contains(err.Error(), test.wantError) ||
				worker.client != nil {
				t.Fatalf(
					"Preflight() = error:%v client:%v, want %q without client",
					err,
					worker.client,
					test.wantError,
				)
			}
		})
	}
}

func TestRegistrationWorker_RunFailsClosed(t *testing.T) {
	t.Run("preflight required", func(t *testing.T) {
		var missing *RegistrationWorker
		if err := missing.Run(t.Context()); err == nil ||
			!strings.Contains(err.Error(), "preflight is required") {
			t.Fatalf("Run() error = %v, want preflight failure", err)
		}
	})
	t.Run("unexpected topic held", func(t *testing.T) {
		consumer := &fakeConsumer{polls: []pollResult{{records: []*kgo.Record{{
			Topic: "other-topic", Partition: 0, Offset: 4,
		}}}}}
		registrations := &fakeRegistrationOperation{}
		worker := &RegistrationWorker{
			client:         consumer,
			registerPolicy: registrations.RegisterPolicy,
			topic:          topic,
		}
		if err := worker.Run(t.Context()); !errors.Is(err, ErrRegistrationHeld) ||
			registrations.callCount() != 0 || consumer.commitCount() != 0 {
			t.Fatalf(
				"Run() = %v, registration calls = %d, commits = %d",
				err,
				registrations.callCount(),
				consumer.commitCount(),
			)
		}
	})
	t.Run("cancelled before poll", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		worker := &RegistrationWorker{client: &fakeConsumer{}}
		if err := worker.Run(ctx); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("cancelled while polling", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		consumer := &fakeConsumer{
			polls: []pollResult{{}}, pollHook: cancel,
		}
		worker := &RegistrationWorker{client: consumer}
		if err := worker.Run(ctx); err != nil || consumer.allowCount() != 1 {
			t.Fatalf(
				"Run() = %v, rebalance releases = %d",
				err,
				consumer.allowCount(),
			)
		}
	})
}

func TestRegistrationWorker_DataLossLogsFixedWarningAndKeepsRunning(t *testing.T) {
	// given
	ctx, cancel := context.WithCancel(context.Background())
	sentinel := "SENTINEL-550"
	record := registrationRecord(t, 7)
	consumer := &fakeConsumer{
		polls: []pollResult{
			{errors: []error{&kgo.ErrDataLoss{
				Topic: sentinel, Partition: 0, ConsumedTo: 1042, ResetTo: 7,
			}}},
			{records: []*kgo.Record{record}},
		},
		commitHook: cancel,
	}
	registrations := &fakeRegistrationOperation{}
	var output bytes.Buffer
	worker := &RegistrationWorker{
		client: consumer, registerPolicy: registrations.RegisterPolicy, topic: topic,
		logger: slog.New(slog.NewTextHandler(&output, nil)),
	}

	// when
	err := worker.Run(ctx)
	// then
	if err != nil {
		t.Fatal(err)
	}
	if registrations.callCount() != 1 || consumer.commitCount() != 1 ||
		consumer.committedRecord(0) != record {
		t.Fatalf(
			"after data loss = handled:%d commits:%d, want the next record handled",
			registrations.callCount(),
			consumer.commitCount(),
		)
	}
	logs := output.String()
	if strings.Count(logs, "kafka data loss detected") != 1 {
		t.Fatalf("data loss logs = %q, want one fixed warning", logs)
	}
	for _, private := range []string{sentinel, "1042", string(record.Key)} {
		if strings.Contains(logs, private) {
			t.Fatalf("data loss warning exposes %q", private)
		}
	}
}

func TestRegistrationWorker_FetchErrorLogsFixedErrorAndKeepsRunning(t *testing.T) {
	// given
	ctx, cancel := context.WithCancel(context.Background())
	sentinel := "SENTINEL-FETCH"
	record := registrationRecord(t, 7)
	consumer := &fakeConsumer{
		polls: []pollResult{
			{errors: []error{errors.New("synthetic fetch failure " + sentinel)}},
			{records: []*kgo.Record{record}},
		},
		commitHook: cancel,
	}
	registrations := &fakeRegistrationOperation{}
	var output bytes.Buffer
	worker := &RegistrationWorker{
		client: consumer, registerPolicy: registrations.RegisterPolicy, topic: topic,
		logger: slog.New(slog.NewTextHandler(&output, nil)),
	}
	worker.state.Store(workerReady)

	// when
	err := worker.Run(ctx)
	// then
	if err != nil {
		t.Fatalf("Run() error = %v, want the worker to keep running", err)
	}
	if registrations.callCount() != 1 || consumer.commitCount() != 1 ||
		consumer.committedRecord(0) != record {
		t.Fatalf(
			"after fetch error = handled:%d commits:%d, want the next record handled",
			registrations.callCount(),
			consumer.commitCount(),
		)
	}
	logs := output.String()
	if strings.Count(logs, "policy event fetch failed") != 1 ||
		strings.Contains(logs, sentinel) {
		t.Fatalf("fetch error logs = %q, want one fixed error without the raw error", logs)
	}
	if state := worker.state.Load(); state == workerFailed {
		t.Fatal("fetch error marked the worker failed")
	}
}

func TestRegistrationWorker_ContinuesProducerTraceFromRecordHeaders(t *testing.T) {
	// given
	ctx, cancel := context.WithCancel(context.Background())
	record := registrationRecord(t, 3)
	record.Headers = []kgo.RecordHeader{{
		Key:   "traceparent",
		Value: []byte("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"),
	}}
	consumer := &fakeConsumer{
		polls:      []pollResult{{records: []*kgo.Record{record}}},
		commitHook: cancel,
	}
	worker := &RegistrationWorker{
		client:         consumer,
		registerPolicy: (&fakeRegistrationOperation{}).RegisterPolicy,
		topic:          topic,
		propagator:     propagation.TraceContext{},
	}
	var observed trace.SpanContext
	worker.observe = func(ctx context.Context) (
		context.Context,
		func(context.Context, string, error),
	) {
		observed = trace.SpanContextFromContext(ctx)
		return ctx, func(context.Context, string, error) {}
	}

	// when
	err := worker.Run(ctx)
	// then
	if err != nil {
		t.Fatal(err)
	}
	if !observed.IsRemote() ||
		observed.TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("observed span context = %v, want the producer's remote trace", observed)
	}
}

func TestRegistrationWorker_SkipsAndCommitsPermanentlyMalformedRegistrations(t *testing.T) {
	_, validValue := policyRegistrationFixture(t)
	sentinel := "SENTINEL-PAYLOAD"
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{
			name:  "invalid JSON",
			key:   sentinel,
			value: `{"policy":{"number":"` + sentinel + `"`,
		},
		{name: "missing policy", key: sentinel, value: `{"other":"` + sentinel + `"}`},
		{
			name:  "null policy",
			key:   sentinel,
			value: `{"policy":null,"other":"` + sentinel + `"}`,
		},
		{
			name: "missing number", key: "",
			value: `{"policy":{"from":[2026,1,1],"totalPremium":120.00,"note":"` +
				sentinel + `"}}`,
		},
		{name: "key mismatch", key: sentinel, value: string(validValue)},
		{
			name: "invalid date", key: sentinel,
			value: string(registrationValue(sentinel, "2026,2,30", "120.00")),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// given
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			malformed := &kgo.Record{
				Topic:  topic,
				Offset: 0,
				Key:    []byte(test.key),
				Value:  []byte(test.value),
			}
			valid := registrationRecord(t, 1)
			consumer := &fakeConsumer{
				polls: []pollResult{{records: []*kgo.Record{malformed, valid}}},
			}
			consumer.commitHook = func() {
				if consumer.commitCount() == 2 {
					cancel()
				}
			}
			operation := &fakeRegistrationOperation{}
			var output bytes.Buffer
			worker := &RegistrationWorker{
				client:         consumer,
				registerPolicy: operation.RegisterPolicy,
				topic:          topic,
				logger:         slog.New(slog.NewTextHandler(&output, nil)),
			}
			var outcomes []string
			worker.observe = func(ctx context.Context) (
				context.Context,
				func(context.Context, string, error),
			) {
				return ctx, func(_ context.Context, got string, _ error) {
					outcomes = append(outcomes, got)
				}
			}

			// when
			err := worker.Run(ctx)
			// then
			if err != nil {
				t.Fatal(err)
			}
			if consumer.commitCount() != 2 ||
				consumer.committedRecord(0) != malformed ||
				consumer.committedRecord(1) != valid ||
				operation.callCount() != 1 {
				t.Fatalf(
					"malformed skip = commits:%d registrations:%d, want both committed",
					consumer.commitCount(),
					operation.callCount(),
				)
			}
			if !slices.Equal(outcomes, []string{"malformed", "success"}) {
				t.Fatalf("outcomes = %v, want malformed then success", outcomes)
			}
			logs := output.String()
			if strings.Count(logs, "malformed policy event skipped") != 1 ||
				strings.Contains(logs, sentinel) {
				t.Fatalf("malformed logs = %q, want one fixed warning", logs)
			}
		})
	}
}

func TestRegistrationWorker_CommitsHandledRecordBeforeContinuing(t *testing.T) {
	// given
	ctx, cancel := context.WithCancel(context.Background())
	record := registrationRecord(t, 7)
	consumer := &fakeConsumer{
		polls:      []pollResult{{records: []*kgo.Record{record}}},
		commitHook: cancel,
	}
	registrations := &fakeRegistrationOperation{}
	worker := &RegistrationWorker{
		client: consumer, registerPolicy: registrations.RegisterPolicy, topic: topic,
		assigned: assignment(true),
	}
	worker.state.Store(workerReady)
	var outcome string
	worker.observe = func(ctx context.Context) (
		context.Context,
		func(context.Context, string, error),
	) {
		return ctx, func(_ context.Context, got string, _ error) { outcome = got }
	}
	if err := worker.Check(t.Context()); err != nil {
		t.Fatal(err)
	}

	// when
	err := worker.Run(ctx)
	// then
	if err != nil {
		t.Fatal(err)
	}
	if registrations.callCount() != 1 || consumer.commitCount() != 1 {
		t.Fatalf(
			"handled = %d, commits = %d, want one of each",
			registrations.callCount(),
			consumer.commitCount(),
		)
	}
	if committed := consumer.committedRecord(0); committed != record {
		t.Fatalf("committed record = %v, want offset 7 record", committed)
	}
	if consumer.allowCount() == 0 {
		t.Fatal("worker did not release the blocked rebalance after commit")
	}
	if outcome != "success" {
		t.Fatalf("registration outcome = %q, want success", outcome)
	}
}

func TestRegistrationWorker_CheckRequiresStableAssignment(t *testing.T) {
	// given
	worker := &RegistrationWorker{
		client: &fakeConsumer{}, logger: discardLogger, assigned: assignment(false),
	}
	worker.state.Store(workerReady)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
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

func TestRegistrationWorker_CheckFailsWithoutAssignmentAtDeadline(t *testing.T) {
	// given
	worker := &RegistrationWorker{
		client: &fakeConsumer{}, logger: discardLogger, assigned: assignment(false),
	}
	worker.state.Store(workerReady)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	// when
	err := worker.Check(ctx)
	// then
	if err == nil || !strings.Contains(err.Error(), "group assignment unavailable") {
		t.Fatalf("Check() error = %v, want group assignment unavailable", err)
	}
}

func TestRegistrationWorker_CheckFailsWhenBrokerUnreachable(t *testing.T) {
	// given
	var output bytes.Buffer
	worker := &RegistrationWorker{
		client: &fakeConsumer{
			pingErr: errors.New("synthetic broker failure SENTINEL-PING"),
		},
		logger:   slog.New(slog.NewTextHandler(&output, nil)),
		assigned: assignment(true),
	}
	worker.state.Store(workerRunning)

	// when
	err := worker.Check(t.Context())
	// then
	if err == nil || !strings.Contains(err.Error(), "Kafka unavailable") {
		t.Fatalf("Check() error = %v, want Kafka unavailable", err)
	}
	logs := output.String()
	if strings.Count(logs, "reason=kafka_unavailable") != 1 ||
		strings.Contains(logs, "SENTINEL-PING") {
		t.Fatalf("readiness logs = %q, want one fixed kafka_unavailable reason", logs)
	}
}

func TestRegistrationWorker_RetriesFailedRegistrationInPlaceUntilItSucceeds(t *testing.T) {
	// given
	consumer := &fakeConsumer{
		polls: []pollResult{{records: []*kgo.Record{registrationRecord(t, 4)}}},
	}
	registrations := &fakeRegistrationOperation{
		failures: 2, failure: errors.New("synthetic storage failure"),
	}
	worker := retryingWorker(consumer, registrations)
	outcomes := recordPaymentOutcomes(worker)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForPaymentOutcomes(t, outcomes, 3)
	cancel()

	// then
	if err := waitForPaymentRun(t, done); err != nil {
		t.Fatal(err)
	}
	if registrations.callCount() != 3 || consumer.commitCount() != 1 {
		t.Fatalf(
			"retried delivery = registration calls:%d commits:%d",
			registrations.callCount(),
			consumer.commitCount(),
		)
	}
	if got := outcomes(); !slices.Equal(got, []string{"error", "error", "success"}) {
		t.Fatalf("outcomes = %v, want [error error success]", got)
	}
}

func TestRegistrationWorker_SkipsARegistrationWhoseRetriesAreExhausted(t *testing.T) {
	// given
	consumer := &fakeConsumer{polls: []pollResult{{records: []*kgo.Record{
		registrationRecord(t, 4), registrationRecord(t, 5),
	}}}}
	registrations := &fakeRegistrationOperation{
		failures: 4, failure: errors.New("synthetic storage failure"),
	}
	worker := retryingWorker(consumer, registrations)
	var logs bytes.Buffer
	worker.logger = slog.New(slog.NewTextHandler(&logs, nil))
	outcomes := recordPaymentOutcomes(worker)
	ctx, cancel := context.WithCancel(t.Context())
	consumer.commitHook = func() {
		if consumer.commitCount() == 2 {
			cancel()
		}
	}
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()

	// then
	if err := waitForPaymentRun(t, done); err != nil {
		t.Fatal(err)
	}
	if registrations.callCount() != 5 || consumer.commitCount() != 2 ||
		consumer.committedRecord(0).Offset != 4 || consumer.committedRecord(1).Offset != 5 {
		t.Fatalf(
			"exhausted delivery = registration calls:%d commits:%d",
			registrations.callCount(),
			consumer.commitCount(),
		)
	}
	want := []string{"error", "error", "error", "error", "exhausted", "success"}
	if got := outcomes(); !slices.Equal(got, want) {
		t.Fatalf("outcomes = %v, want %v", got, want)
	}
	if got := strings.Count(logs.String(), "policy event skipped after retries"); got != 1 {
		t.Fatalf("skip errors = %d, want 1: %s", got, logs.String())
	}
	if got := strings.Count(logs.String(), "policy account registration failed"); got != 4 {
		t.Fatalf("handling-failure errors = %d, want 4", got)
	}
	if strings.Contains(logs.String(), "synthetic storage failure") {
		t.Fatalf("logs expose the raw error: %s", logs.String())
	}
}

func TestRegistrationWorker_GivesUpACommitWhoseRetriesAreExhausted(t *testing.T) {
	// given
	consumer := &fakeConsumer{
		polls: []pollResult{{records: []*kgo.Record{
			registrationRecord(t, 4), registrationRecord(t, 5),
		}}},
		commitFailures: 4,
	}
	registrations := &fakeRegistrationOperation{}
	worker := retryingWorker(consumer, registrations)
	outcomes := recordPaymentOutcomes(worker)
	failures := 0
	worker.commitFailure = func(context.Context) { failures++ }
	ctx, cancel := context.WithCancel(t.Context())
	consumer.commitHook = func() {
		if consumer.commitCount() == 5 {
			cancel()
		}
	}
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()

	// then
	if err := waitForPaymentRun(t, done); err != nil {
		t.Fatal(err)
	}
	if registrations.callCount() != 2 || consumer.committedRecord(4).Offset != 5 ||
		failures != 4 {
		t.Fatalf(
			"commit give-up = registration calls:%d commit attempts:%d failures:%d",
			registrations.callCount(),
			consumer.commitCount(),
			failures,
		)
	}
	want := []string{"error", "error", "error", "error", "success"}
	if got := outcomes(); !slices.Equal(got, want) {
		t.Fatalf("outcomes = %v, want %v", got, want)
	}
}

func TestRegistrationWorker_ShutdownDuringRetryWaitCommitsNothing(t *testing.T) {
	// given
	consumer := &fakeConsumer{
		polls: []pollResult{{records: []*kgo.Record{registrationRecord(t, 4)}}},
	}
	registrations := &fakeRegistrationOperation{err: errors.New("synthetic storage failure")}
	worker := retryingWorker(consumer, registrations)
	worker.retryInitial = time.Hour
	outcomes := recordPaymentOutcomes(worker)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForPaymentOutcomes(t, outcomes, 1)
	started := time.Now()
	cancel()
	err := waitForPaymentRun(t, done)
	shutdownCtx, cancelShutdown := context.WithTimeout(t.Context(), time.Second)
	defer cancelShutdown()
	shutdownErr := worker.Shutdown(shutdownCtx)

	// then
	if err != nil || shutdownErr != nil {
		t.Fatalf("Run() = %v, Shutdown() = %v", err, shutdownErr)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("shutdown took %s during a retry wait", elapsed)
	}
	if consumer.commitCount() != 0 || !consumer.isClosed() {
		t.Fatalf(
			"retry shutdown = commits:%d closed:%t",
			consumer.commitCount(),
			consumer.isClosed(),
		)
	}
	if got := outcomes(); !slices.Equal(got, []string{"error", "cancelled"}) {
		t.Fatalf("outcomes = %v, want [error cancelled]", got)
	}
}

func TestRegistrationWorker_LostAssignmentDropsTheRestOfTheBatch(t *testing.T) {
	// given
	consumer := &fakeConsumer{polls: []pollResult{
		{records: []*kgo.Record{registrationRecord(t, 4), registrationRecord(t, 5)}},
		{records: []*kgo.Record{registrationRecord(t, 9)}},
	}}
	registrations := &fakeRegistrationOperation{
		failures: 1, failure: errors.New("synthetic storage failure"),
	}
	worker := retryingWorker(consumer, registrations)
	registrations.hook = func() {
		if registrations.callCount() == 1 {
			worker.assigned.Store(false)
		}
	}
	// The released rebalance completes and the partition is assigned again.
	consumer.onAllow = func() { worker.assigned.Store(true) }
	ctx, cancel := context.WithCancel(t.Context())
	consumer.commitHook = cancel
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()

	// then
	if err := waitForPaymentRun(t, done); err != nil {
		t.Fatal(err)
	}
	if registrations.callCount() != 2 || consumer.commitCount() != 1 ||
		consumer.committedRecord(0).Offset != 9 {
		t.Fatalf(
			"lost batch = registration calls:%d commits:%d, want only the next owner's record",
			registrations.callCount(),
			consumer.commitCount(),
		)
	}
}

func TestRegistrationWorker_CheckStaysReadyWhileRetrying(t *testing.T) {
	// given
	consumer := &fakeConsumer{
		polls: []pollResult{{records: []*kgo.Record{registrationRecord(t, 4)}}},
	}
	worker := retryingWorker(
		consumer,
		&fakeRegistrationOperation{err: errors.New("synthetic storage failure")},
	)
	outcomes := recordPaymentOutcomes(worker)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = worker.Run(ctx) }()
	waitForPaymentOutcomes(t, outcomes, 2)
	checkCtx, cancelCheck := context.WithTimeout(t.Context(), 2*time.Second)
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

func TestNewRegistrationWorker_UsesTheSpecifiedRetryBackoff(t *testing.T) {
	// when
	worker, err := NewRegistrationWorker(
		registrationSettings(t),
		(&fakeRegistrationOperation{}).RegisterPolicy,
		slog.Default(),
	)
	// then
	if err != nil {
		t.Fatal(err)
	}
	if worker.retryInitial != time.Second || maxRetries != 3 {
		t.Fatalf("retry = %s x%d, want 1s x3", worker.retryInitial, maxRetries)
	}
}

func retryingWorker(
	consumer *fakeConsumer,
	registrations *fakeRegistrationOperation,
) *RegistrationWorker {
	assigned := &atomic.Bool{}
	assigned.Store(true)
	worker := &RegistrationWorker{
		client: consumer, registerPolicy: registrations.RegisterPolicy, topic: topic,
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)), assigned: assigned,
		retryInitial: time.Millisecond,
	}
	worker.state.Store(workerReady)
	return worker
}

func recordPaymentOutcomes(worker *RegistrationWorker) func() []string {
	var mu sync.Mutex
	outcomes := []string{}
	worker.observe = func(ctx context.Context) (context.Context, func(context.Context, string, error)) {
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

func waitForPaymentOutcomes(t *testing.T, outcomes func() []string, count int) {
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

func waitForPaymentRun(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not stop within 2s")
		return nil
	}
}

func TestRegistrationWorker_ShutdownIsBoundedWithoutFinalCommit(t *testing.T) {
	// given
	release := make(chan struct{})
	closed := make(chan struct{})
	consumer := &fakeConsumer{closeRelease: release, closeDone: closed}
	worker := &RegistrationWorker{client: consumer}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	// when
	err := worker.Shutdown(ctx)
	close(release)
	<-closed

	// then
	if !errors.Is(err, context.DeadlineExceeded) || consumer.commitCount() != 0 ||
		consumer.allowCount() == 0 {
		t.Fatalf(
			"Shutdown() = %v, commits = %d, rebalance releases = %d",
			err,
			consumer.commitCount(),
			consumer.allowCount(),
		)
	}
}

func TestRegistrationWorker_RetriesFailedCommitWithoutRegisteringAgain(t *testing.T) {
	// given
	consumer := &fakeConsumer{
		polls:          []pollResult{{records: []*kgo.Record{registrationRecord(t, 4)}}},
		commitFailures: 1,
	}
	registrations := &fakeRegistrationOperation{}
	worker := retryingWorker(consumer, registrations)
	outcomes := recordPaymentOutcomes(worker)
	commitFailures := 0
	worker.commitFailure = func(context.Context) { commitFailures++ }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	// when
	go func() { done <- worker.Run(ctx) }()
	waitForPaymentOutcomes(t, outcomes, 2)
	cancel()

	// then
	if err := waitForPaymentRun(t, done); err != nil {
		t.Fatal(err)
	}
	if registrations.callCount() != 1 || consumer.commitCount() != 2 {
		t.Fatalf(
			"commit retry = registration calls:%d commit attempts:%d",
			registrations.callCount(),
			consumer.commitCount(),
		)
	}
	if got := outcomes(); !slices.Equal(got, []string{"error", "success"}) ||
		commitFailures != 1 {
		t.Fatalf("commit telemetry = outcomes:%v failures:%d", got, commitFailures)
	}
}

func assignment(assigned bool) *atomic.Bool {
	flag := &atomic.Bool{}
	flag.Store(assigned)
	return flag
}

type startRequestClient struct {
	active       bool
	missingGroup bool
	groupError   int16
	unavailable  int
	missingTopic bool
	requests     []string
	closed       bool
}

func (client *startRequestClient) Request(
	_ context.Context,
	request kmsg.Request,
) (kmsg.Response, error) {
	switch typed := request.(type) {
	case *kmsg.MetadataRequest:
		client.requests = append(client.requests, "metadata")
		if client.missingTopic {
			return &kmsg.MetadataResponse{Topics: []kmsg.MetadataResponseTopic{
				{
					Topic: kmsg.StringPtr(
						topic,
					),
					ErrorCode: kerr.UnknownTopicOrPartition.Code,
				},
			}}, nil
		}
		return &kmsg.MetadataResponse{Topics: []kmsg.MetadataResponseTopic{{
			Topic: kmsg.StringPtr(topic),
			Partitions: []kmsg.MetadataResponseTopicPartition{{
				Partition: 0, Leader: 1,
			}},
		}}}, nil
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
			members = append(members, kmsg.DescribeGroupsResponseGroupMember{
				MemberID: "active",
			})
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

func (client *startRequestClient) Close() { client.closed = true }

type fakeClientFactory struct {
	inspector     requestClient
	consumer      consumerClient
	inspectorErr  error
	consumerErr   error
	consumerCalls int
}

func (factory *fakeClientFactory) newInspector(...kgo.Opt) (requestClient, error) {
	return factory.inspector, factory.inspectorErr
}

func (factory *fakeClientFactory) newConsumer(...kgo.Opt) (consumerClient, error) {
	factory.consumerCalls++
	return factory.consumer, factory.consumerErr
}

type fakeConsumer struct {
	mu           sync.Mutex
	polls        []pollResult
	pollHook     func()
	commits      []*kgo.Record
	commitErr    error
	commitHook   func()
	pingErr      error
	allowed      int
	closed       bool
	closeRelease <-chan struct{}
	closeDone    chan<- struct{}
	// commitFailures fails that many commit attempts before commitErr applies.
	commitFailures int
	// onAllow runs on each released rebalance, for example to complete a reassignment.
	onAllow func()
}

func (client *fakeConsumer) Poll(ctx context.Context, _ int) pollResult {
	client.mu.Lock()
	if len(client.polls) > 0 {
		result := client.polls[0]
		client.polls = client.polls[1:]
		hook := client.pollHook
		client.mu.Unlock()
		if hook != nil {
			hook()
		}
		return result
	}
	client.mu.Unlock()
	<-ctx.Done()
	return pollResult{errors: []error{ctx.Err()}}
}

func (client *fakeConsumer) Ping(context.Context) error { return client.pingErr }

func (client *fakeConsumer) CommitRecords(
	_ context.Context,
	records ...*kgo.Record,
) error {
	client.mu.Lock()
	client.commits = append(client.commits, records...)
	hook := client.commitHook
	err := client.commitErr
	if client.commitFailures > 0 {
		client.commitFailures--
		err = errors.New("synthetic commit failure")
	}
	client.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}

func (client *fakeConsumer) AllowRebalance() {
	client.mu.Lock()
	client.allowed++
	onAllow := client.onAllow
	client.mu.Unlock()
	if onAllow != nil {
		onAllow()
	}
}

func (client *fakeConsumer) CloseAllowingRebalance() {
	if client.closeRelease != nil {
		<-client.closeRelease
	}
	client.mu.Lock()
	client.closed = true
	client.mu.Unlock()
	if client.closeDone != nil {
		close(client.closeDone)
	}
}

func (client *fakeConsumer) allowCount() int {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.allowed
}

func (client *fakeConsumer) commitCount() int {
	client.mu.Lock()
	defer client.mu.Unlock()
	return len(client.commits)
}

func (client *fakeConsumer) committedRecord(index int) *kgo.Record {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.commits[index]
}

func (client *fakeConsumer) isClosed() bool {
	client.mu.Lock()
	defer client.mu.Unlock()
	return client.closed
}

type fakeRegistrationOperation struct {
	mu            sync.Mutex
	registrations []application.PolicyRegistration
	err           error
	// failures fails that many registrations with failure before err applies.
	failures int
	failure  error
	hook     func()
}

func (operation *fakeRegistrationOperation) RegisterPolicy(
	_ context.Context,
	registration application.PolicyRegistration,
) error {
	operation.mu.Lock()
	operation.registrations = append(operation.registrations, registration)
	err := operation.err
	if operation.failures > 0 {
		operation.failures--
		err = operation.failure
	}
	hook := operation.hook
	operation.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}

func (operation *fakeRegistrationOperation) callCount() int {
	operation.mu.Lock()
	defer operation.mu.Unlock()
	return len(operation.registrations)
}

func registrationRecord(t *testing.T, offset int64) *kgo.Record {
	t.Helper()
	key, value := policyRegistrationFixture(t)
	return &kgo.Record{Topic: topic, Offset: offset, Key: key, Value: value}
}

func registrationSettings(t *testing.T) RegistrationSettings {
	t.Helper()
	return RegistrationSettings{
		Settings: Settings{
			Brokers: []string{"kafka.example:9093"},
			Topic:   topic, ClientID: "payment-registration-consumer",
			CACert: testCertificate(t),
		},
		Group: "payment-qualification",
	}
}

var discardLogger = slog.New(slog.DiscardHandler)

type recordingRequestClient struct {
	requests []kmsg.Request
	response kmsg.Response
	err      error
}

func (client *recordingRequestClient) Request(
	_ context.Context,
	request kmsg.Request,
) (kmsg.Response, error) {
	client.requests = append(client.requests, request)
	return client.response, client.err
}

func (*recordingRequestClient) Close() {}

func metadataClient(item kmsg.MetadataResponseTopic) *recordingRequestClient {
	return &recordingRequestClient{
		response: &kmsg.MetadataResponse{Topics: []kmsg.MetadataResponseTopic{item}},
	}
}

func testCertificate(t *testing.T) []byte {
	t.Helper()
	server := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
}

func TestDecodeRegistration_ReadsPolicyProducerFixture(t *testing.T) {
	// given
	key, value := policyRegistrationFixture(t)

	// when
	got, err := decodeRegistration(key, value)
	// then
	if err != nil {
		t.Fatal(err)
	}
	wantDate := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	if got.PolicyNumber != "SYN-442-001" || got.Premium != "120.00" ||
		!got.CoverageStart.Equal(wantDate) {
		t.Fatalf("registration = %+v, want producer fixture facts", got)
	}
}

func TestDecodeRegistration_RejectsInvalidContract(t *testing.T) {
	// given
	fixtureKey, fixtureValue := policyRegistrationFixture(t)
	tests := []struct {
		name      string
		key       []byte
		value     []byte
		wantError error
	}{
		{
			name:      "mismatched key",
			key:       []byte("different-policy"),
			value:     fixtureValue,
			wantError: errPolicyKeyMismatch,
		},
		{
			name: "malformed JSON", key: fixtureKey, value: []byte(`{"policy":`),
			wantError: errMalformedRegistration,
		},
		{
			name: "missing policy", key: fixtureKey, value: []byte(`{}`),
			wantError: errMalformedRegistration,
		},
		{
			name: "null policy", key: fixtureKey, value: []byte(`{"policy":null}`),
			wantError: errMalformedRegistration,
		},
		{
			name: "empty policy number",
			key:  nil,
			value: []byte(
				`{"policy":{"number":"","from":[2026,1,1],"totalPremium":120.00}}`,
			),
			wantError: errMissingPolicyNumber,
		},
		{
			name: "absent policy number", key: nil,
			value:     []byte(`{"policy":{"from":[2026,1,1],"totalPremium":120.00}}`),
			wantError: errMissingPolicyNumber,
		},
		{
			name: "impossible coverage date", key: fixtureKey,
			value:     registrationValue("SYN-442-001", "2026,2,30", "120.00"),
			wantError: domain.ErrInvalidCoverageStart,
		},
		{
			name: "premium requires rounding", key: fixtureKey,
			value:     registrationValue("SYN-442-001", "2026,1,1", "120.001"),
			wantError: domain.ErrInvalidPremium,
		},
		{
			name: "premium exceeds precision", key: fixtureKey,
			value: registrationValue(
				"SYN-442-001", "2026,1,1", "100000000000000000.00",
			),
			wantError: domain.ErrInvalidPremium,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// when
			_, err := decodeRegistration(test.key, test.value)

			// then
			if !errors.Is(err, test.wantError) {
				t.Fatalf(
					"decodeRegistration() error = %v, want %v",
					err,
					test.wantError,
				)
			}
			if strings.Contains(err.Error(), "SYN-442-001") ||
				strings.Contains(err.Error(), "120") {
				t.Fatalf("safe error exposed registration contents: %v", err)
			}
		})
	}
}

func policyRegistrationFixture(t *testing.T) ([]byte, []byte) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "events", "oracle.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Events map[string]struct {
			Key   string          `json:"key"`
			Value json.RawMessage `json:"value"`
		} `json:"events"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	registration, ok := fixture.Events["registration"]
	if !ok {
		t.Fatal("registration oracle has no registration event")
	}
	return []byte(registration.Key), registration.Value
}

func registrationValue(number, date, premium string) []byte {
	return []byte(`{"policy":{"number":"` + number + `","from":[` + date +
		`],"totalPremium":` + premium + `}}`)
}
