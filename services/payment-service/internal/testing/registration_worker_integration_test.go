//go:build integration

package testing_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/config"
	paymentkafka "github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/kafka"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/postgres"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/telemetry"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/testing/kafkafixture"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/testing/postgresfixture"
)

const (
	kafkaTopic = "policy-registered"
	kafkaGroup = "payment-service-qualification"
)

type compatibilityEvent struct {
	Topic string          `json:"topic"`
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

type registrationOracle struct {
	SchemaVersion int    `json:"schemaVersion"`
	Ownership     string `json:"ownership"`
	Resources     struct {
		RegisteredTopic string `json:"registeredTopic"`
		ConsumerGroup   string `json:"consumerGroup"`
	} `json:"resources"`
	Events struct {
		Registration compatibilityEvent `json:"registration"`
	} `json:"events"`
}

type kafkaFixture struct {
	*kafkafixture.Fixture
	client *kgo.Client
	logs   bytes.Buffer
}

func TestRun_PaymentRegistrationWorker(t *testing.T) {
	// given
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	kafka := newKafkaFixture(t, ctx)
	registration := loadRegistrationOracle(t)

	database := postgresfixture.New(t, ctx)
	database.Call(t, ctx, "migrate", "version=1")
	pool, err := postgres.OpenPool(ctx, writerSettings(t, database))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store, err := postgres.NewStore(pool, postgres.StoreSettings{
		AcquireTimeout: 5 * time.Second, QueryTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	registrations, err := application.NewRegisterPolicy(store, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics bytes.Buffer
	observer, err := telemetry.NewEventObserver(
		slog.New(slog.NewTextHandler(&diagnostics, nil)),
		metricnoop.NewMeterProvider(),
		tracenoop.NewTracerProvider(),
		true,
	)
	if err != nil {
		t.Fatal(err)
	}

	// when
	// The disposable broker has no group or committed progress before the first start.
	produce(t, ctx, kafka.client, registration)
	worker := qualificationWorker(t, kafka, registrations.Execute, observer)
	runWorkerUntilOffset(t, ctx, worker, kafka.client, 1)

	// then
	first := readRegistration(t, ctx, database, registration.Key)
	if first.premium != "120.00" || first.coverageStart != "2026-01-01" ||
		first.amount != "120.00" || first.entries != 1 {
		t.Fatalf("first durable registration = %+v", first)
	}
	assertPrivateReads(t, ctx, store, first.accountNumber)

	t.Run(
		"database failure is retried in place and recovers without a restart",
		func(t *testing.T) {
			// given
			rollback := changedPolicyNumber(registration, "SYN-442-ROLLBACK")
			database.Exec(
				t,
				ctx,
				"REVOKE INSERT ON public.accounting_entry FROM go_payment_writer",
			)
			produce(t, ctx, kafka.client, rollback)
			recorder := &recordingOperation{next: registrations.Execute}
			worker := qualificationWorker(t, kafka, recorder.RegisterPolicy, observer)
			if err := worker.Preflight(ctx); err != nil {
				t.Fatal(err)
			}
			runCtx, cancelRun := context.WithCancel(ctx)
			result := make(chan error, 1)
			go func() { result <- worker.Run(runCtx) }()

			// when
			waitForAttempts(t, ctx, recorder, 2)
			committed := readOffset(t, ctx, kafka.client)
			failedCounts := readRegistrationCounts(t, ctx, database, rollback.Key)
			database.Exec(
				t,
				ctx,
				"GRANT INSERT ON public.accounting_entry TO go_payment_writer",
			)
			waitForOffset(t, ctx, kafka.client, 2)
			cancelRun()
			runErr := receiveWorkerResult(t, ctx, result)
			shutdownWorker(t, worker)

			// then
			if runErr != nil {
				t.Fatalf("recovered worker error = %v, want nil", runErr)
			}
			if committed != 1 || failedCounts != [2]int{0, 0} {
				t.Fatalf(
					"while failing = committed:%d counts:%v, want 1 and none",
					committed,
					failedCounts,
				)
			}
			assertRegistrationCounts(t, ctx, database, rollback.Key, 1, 1)
		},
	)

	t.Run(
		"restart after database commit preserves identity before acknowledgement",
		func(t *testing.T) {
			// given
			interrupted := changedPolicyNumber(registration, "SYN-442-INTERRUPTED")
			produce(t, ctx, kafka.client, interrupted)
			operation := &cancelAfterSuccess{next: registrations.Execute}
			worker := qualificationWorker(t, kafka, operation.RegisterPolicy, observer)
			runCtx, cancelRun := context.WithCancel(ctx)
			operation.cancel = cancelRun
			if err := worker.Preflight(runCtx); err != nil {
				t.Fatal(err)
			}

			// when
			runErr := worker.Run(runCtx)
			shutdownWorker(t, worker)

			// then
			if runErr != nil {
				t.Fatalf("interrupted worker error = %v", runErr)
			}
			assertOffset(t, ctx, kafka.client, 2)
			durable := readRegistration(t, ctx, database, interrupted.Key)
			restarted := qualificationWorker(t, kafka, registrations.Execute, observer)
			runWorkerUntilOffset(t, ctx, restarted, kafka.client, 3)
			if replayed := readRegistration(
				t,
				ctx,
				database,
				interrupted.Key,
			); replayed != durable {
				t.Fatal("unacknowledged replay changed account identity or debit")
			}

			produce(t, ctx, kafka.client, interrupted)
			identical := qualificationWorker(t, kafka, registrations.Execute, observer)
			runWorkerUntilOffset(t, ctx, identical, kafka.client, 4)
			if replayed := readRegistration(
				t,
				ctx,
				database,
				interrupted.Key,
			); replayed != durable {
				t.Fatal("same registration at another offset changed durable state")
			}
		},
	)

	t.Run("held record survives rebalance shutdown and restart", func(t *testing.T) {
		// given
		held := changedPremium(registration, "121.00")
		later := changedPolicyNumber(registration, "SYN-442-LATER")
		produce(t, ctx, kafka.client, held, later)
		started := make(chan struct{})
		release := make(chan struct{})
		operation := &blockingFailure{
			next: registrations.Execute, started: started, release: release,
		}
		worker := qualificationWorker(t, kafka, operation.RegisterPolicy, observer)
		if err := worker.Preflight(ctx); err != nil {
			t.Fatal(err)
		}
		runCtx, cancelRun := context.WithCancel(ctx)
		runResult := make(chan error, 1)
		go func() { runResult <- worker.Run(runCtx) }()
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("held registration did not reach storage comparison")
		}
		rebalance := groupConsumer(t, kafka)
		rebalanceCtx, cancelRebalance := context.WithCancel(ctx)
		rebalancedRecords := make(chan []*kgo.Record, 1)
		rebalanceResult := make(chan struct{})
		go func() {
			for rebalanceCtx.Err() == nil {
				fetches := rebalance.PollFetches(rebalanceCtx)
				if records := fetches.Records(); len(records) > 0 {
					rebalancedRecords <- records
					break
				}
			}
			close(rebalanceResult)
		}()

		// when: the conflicting registration keeps failing, so the worker retries it in place and
		// holds the partition until it shuts down.
		close(release)
		waitForBlockedAttempts(t, ctx, operation, 2)
		cancelRun()
		runErr := receiveWorkerResult(t, ctx, runResult)
		shutdownWorker(t, worker)
		var reassigned []*kgo.Record
		select {
		case reassigned = <-rebalancedRecords:
		case <-ctx.Done():
			t.Fatal("held partition was not reassigned after worker shutdown")
		}
		cancelRebalance()
		rebalance.CloseAllowingRebalance()
		<-rebalanceResult
		waitForInactiveGroup(t, ctx, kafka.client)

		// then
		if runErr != nil {
			t.Fatalf("retrying worker error after shutdown = %v, want nil", runErr)
		}
		if reassigned[0].Offset != 4 {
			t.Fatalf("reassigned first offset = %d, want 4", reassigned[0].Offset)
		}
		assertOffset(t, ctx, kafka.client, 4)
		assertRegistrationCounts(t, ctx, database, later.Key, 0, 0)
		recorder := &recordingOperation{next: registrations.Execute}
		restarted := qualificationWorker(t, kafka, recorder.RegisterPolicy, observer)
		if err := runWorkerUntil(t, ctx, restarted, func() bool {
			return len(recorder.premiums()) >= 2
		}); err != nil {
			t.Fatalf("restarted retrying worker error = %v", err)
		}
		assertOffset(t, ctx, kafka.client, 4)
		// Only the held record at the committed offset is handled, and retried: the restart
		// resumes from committed progress and replays none of offsets 0-3.
		for _, premium := range recorder.premiums() {
			if premium != "121.00" {
				t.Fatalf(
					"restarted worker handled premiums %v, want only the held record",
					recorder.premiums(),
				)
			}
		}
	})

	t.Run("out-of-range progress replays from the earliest offset", func(t *testing.T) {
		// given
		durable := readRegistration(t, ctx, database, registration.Key)
		interrupted := readRegistration(t, ctx, database, "SYN-442-INTERRUPTED")
		waitForInactiveGroup(t, ctx, kafka.client)
		commitOffset(t, ctx, kafka.client, 1006)
		kafka.logs.Reset()
		worker := qualificationWorker(t, kafka, registrations.Execute, observer)

		// when: the replay stops at the conflicting registration at offset 4, which is retried
		runErr := runWorkerUntil(t, ctx, worker, func() bool {
			return readOffset(t, ctx, kafka.client) == 4
		})

		// then
		if runErr != nil {
			t.Fatalf("replayed worker error = %v, want nil after shutdown", runErr)
		}
		assertOffset(t, ctx, kafka.client, 4)
		if replayed := readRegistration(
			t,
			ctx,
			database,
			registration.Key,
		); replayed != durable {
			t.Fatal("earliest replay changed account identity or debit")
		}
		if replayed := readRegistration(
			t,
			ctx,
			database,
			"SYN-442-INTERRUPTED",
		); replayed != interrupted {
			t.Fatal("earliest replay changed account identity or debit")
		}
		assertRegistrationCounts(t, ctx, database, "SYN-442-ROLLBACK", 1, 1)
		logs := kafka.logs.String()
		// The conflicting registration may log fixed handling failures before shutdown.
		failures := strings.Count(logs, "policy account registration failed")
		if strings.Count(logs, "kafka offset reset to earliest") != 1 ||
			strings.Count(strings.TrimSpace(logs), "\n") != failures {
			t.Fatalf("reset logs = %q, want one fixed warning and fixed failures", logs)
		}
		for _, private := range []string{kafkaTopic, kafkaGroup, registration.Key, "1006"} {
			if strings.Contains(logs, private) {
				t.Fatalf("reset warning exposes %q", private)
			}
		}
	})

	t.Run("progress below the log start resumes from the earliest offset", func(t *testing.T) {
		// given
		// Offsets 0-5 hold the registrations produced above. Deleting them moves the log start to
		// 6, so a commit at 0 is below the log start.
		waitForInactiveGroup(t, ctx, kafka.client)
		deleteRecordsBefore(t, ctx, kafka.client, 6)
		belowStart := changedPolicyNumber(registration, "SYN-550-BELOW-START")
		produce(t, ctx, kafka.client, belowStart)
		commitOffset(t, ctx, kafka.client, 0)
		kafka.logs.Reset()
		worker := qualificationWorker(t, kafka, registrations.Execute, observer)

		// when
		runWorkerUntilOffset(t, ctx, worker, kafka.client, 7)

		// then
		assertRegistrationCounts(t, ctx, database, belowStart.Key, 1, 1)
		logs := kafka.logs.String()
		// The conflicting registration may log fixed handling failures before shutdown.
		failures := strings.Count(logs, "policy account registration failed")
		if strings.Count(logs, "kafka offset reset to earliest") != 1 ||
			strings.Count(strings.TrimSpace(logs), "\n") != failures {
			t.Fatalf("reset logs = %q, want one fixed warning and fixed failures", logs)
		}
		for _, private := range []string{kafkaTopic, kafkaGroup, belowStart.Key} {
			if strings.Contains(logs, private) {
				t.Fatalf("reset warning exposes %q", private)
			}
		}
	})

	for _, private := range []string{
		registration.Key,
		"SYN-550-BELOW-START",
		"SYN-442-ROLLBACK",
		"SYN-442-INTERRUPTED",
		"SYN-442-LATER",
		"120.00",
		"121.00",
	} {
		if strings.Contains(diagnostics.String(), private) {
			t.Fatalf("registration diagnostics expose private value %q", private)
		}
	}
}

func writerSettings(t *testing.T, fixture *postgresfixture.Fixture) config.Database {
	t.Helper()
	t.Setenv("PAYMENT_DATABASE_URL", fixture.WriterURL("payment"))
	t.Setenv("MINIO_ENDPOINT", "http://minio.example:9000")
	t.Setenv("MINIO_ACCESS_KEY", "access")
	t.Setenv("MINIO_SECRET_KEY", "secret")
	t.Setenv("KAFKA_BROKERS", "kafka.example:9093")
	t.Setenv("KAFKA_CA_FILE", "/etc/payment-service/kafka/ca.crt")
	settings, err := config.Load()
	if err != nil {
		t.Fatal("load disposable writer settings:", err)
	}
	return settings.Database
}

type cancelAfterSuccess struct {
	next   paymentkafka.RegisterPolicy
	cancel context.CancelFunc
}

func (operation *cancelAfterSuccess) RegisterPolicy(
	ctx context.Context,
	registration application.PolicyRegistration,
) error {
	if err := operation.next(ctx, registration); err != nil {
		return err
	}
	operation.cancel()
	return nil
}

// recordingOperation records the premium of each registration it passes on, which tells the
// held registration apart from the original one with the same policy number.
type recordingOperation struct {
	next    paymentkafka.RegisterPolicy
	mu      sync.Mutex
	handled []string
}

func (operation *recordingOperation) RegisterPolicy(
	ctx context.Context,
	registration application.PolicyRegistration,
) error {
	operation.mu.Lock()
	operation.handled = append(operation.handled, registration.Premium)
	operation.mu.Unlock()
	return operation.next(ctx, registration)
}

func (operation *recordingOperation) premiums() []string {
	operation.mu.Lock()
	defer operation.mu.Unlock()
	return slices.Clone(operation.handled)
}

type blockingFailure struct {
	next     paymentkafka.RegisterPolicy
	started  chan<- struct{}
	release  <-chan struct{}
	once     sync.Once
	mu       sync.Mutex
	failures int
}

func (operation *blockingFailure) RegisterPolicy(
	ctx context.Context,
	registration application.PolicyRegistration,
) error {
	err := operation.next(ctx, registration)
	if err == nil {
		return nil
	}
	operation.once.Do(func() { close(operation.started) })
	select {
	case <-operation.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	operation.mu.Lock()
	operation.failures++
	operation.mu.Unlock()
	return err
}

func (operation *blockingFailure) failed() int {
	operation.mu.Lock()
	defer operation.mu.Unlock()
	return operation.failures
}

func waitForBlockedAttempts(
	t *testing.T,
	ctx context.Context,
	operation *blockingFailure,
	count int,
) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for operation.failed() < count {
		if time.Now().After(deadline) || ctx.Err() != nil {
			t.Fatalf("failed attempts = %d, want %d", operation.failed(), count)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func qualificationWorker(
	t *testing.T,
	kafka *kafkaFixture,
	registerPolicy paymentkafka.RegisterPolicy,
	observer *telemetry.EventObserver,
) *paymentkafka.RegistrationWorker {
	t.Helper()
	worker, err := paymentkafka.NewRegistrationWorker(
		paymentkafka.RegistrationSettings{
			Settings: paymentkafka.Settings{
				Brokers:  []string{kafka.Address},
				Topic:    kafkaTopic,
				ClientID: "payment-registration-qualification",
				CACert:   kafka.CACert,
			},
			Group: kafkaGroup, Observe: observer.Start,
			CommitFailure: observer.RecordCommitFailure,
		},
		registerPolicy,
		slog.New(slog.NewTextHandler(&kafka.logs, nil)),
	)
	if err != nil {
		t.Fatal(err)
	}
	return worker
}

// runWorkerUntil runs the worker until the condition holds, then shuts it down and returns Run's
// result.
func runWorkerUntil(
	t *testing.T,
	ctx context.Context,
	worker *paymentkafka.RegistrationWorker,
	condition func() bool,
) error {
	t.Helper()
	if err := worker.Preflight(ctx); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() { result <- worker.Run(runCtx) }()
	deadline := time.Now().Add(20 * time.Second)
	for !condition() {
		if time.Now().After(deadline) || ctx.Err() != nil {
			cancel()
			t.Fatal("worker did not reach the expected state")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	err := receiveWorkerResult(t, ctx, result)
	shutdownWorker(t, worker)
	return err
}

func waitForAttempts(t *testing.T, ctx context.Context, recorder *recordingOperation, count int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for len(recorder.premiums()) < count {
		if time.Now().After(deadline) || ctx.Err() != nil {
			t.Fatalf(
				"registration attempts = %d, want %d",
				len(recorder.premiums()),
				count,
			)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func runWorkerUntilOffset(
	t *testing.T,
	ctx context.Context,
	worker *paymentkafka.RegistrationWorker,
	inspector *kgo.Client,
	want int64,
) {
	t.Helper()
	if err := worker.Preflight(ctx); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() { result <- worker.Run(runCtx) }()
	waitForOffset(t, ctx, inspector, want)
	cancel()
	if err := receiveWorkerResult(t, ctx, result); err != nil {
		t.Fatal(err)
	}
	shutdownWorker(t, worker)
}

func shutdownWorker(t *testing.T, worker *paymentkafka.RegistrationWorker) {
	t.Helper()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := worker.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}
}

func receiveWorkerResult(t *testing.T, ctx context.Context, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		t.Fatal("registration worker did not stop")
		return nil
	}
}

func groupConsumer(t *testing.T, fixture *kafkaFixture) *kgo.Client {
	t.Helper()
	options := kafkaOptions(t, fixture)
	options = append(options,
		kgo.ConsumerGroup(kafkaGroup),
		kgo.ConsumeTopics(kafkaTopic),
		kgo.DisableAutoCommit(),
		kgo.ConsumeResetOffset(kgo.NoResetOffset()),
	)
	client, err := kgo.NewClient(options...)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func newKafkaFixture(t *testing.T, ctx context.Context) *kafkaFixture {
	t.Helper()
	fixture := &kafkaFixture{Fixture: kafkafixture.New(t, ctx)}
	client, err := kgo.NewClient(kafkaOptions(t, fixture)...)
	if err != nil {
		t.Fatal(err)
	}
	fixture.client = client
	t.Cleanup(client.Close)
	return fixture
}

func kafkaOptions(t *testing.T, fixture *kafkaFixture) []kgo.Opt {
	t.Helper()
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(fixture.CACert) {
		t.Fatal("append disposable Kafka CA")
	}
	return []kgo.Opt{
		kgo.SeedBrokers(fixture.Address),
		kgo.DialTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}),
	}
}

func commitOffset(t *testing.T, ctx context.Context, client *kgo.Client, offset int64) {
	t.Helper()
	// The default leader epoch (-1) makes the broker report OFFSET_OUT_OF_RANGE instead of a
	// truncation, so the client takes its configured reset.
	partition := kmsg.NewOffsetCommitRequestTopicPartition()
	partition.Offset = offset
	request := kmsg.NewPtrOffsetCommitRequest()
	request.Group = kafkaGroup
	request.Topics = []kmsg.OffsetCommitRequestTopic{
		{
			Topic:      kafkaTopic,
			Partitions: []kmsg.OffsetCommitRequestTopicPartition{partition},
		},
	}
	response, err := client.Request(ctx, request)
	committed, ok := response.(*kmsg.OffsetCommitResponse)
	if err != nil || !ok || len(committed.Topics) != 1 ||
		len(committed.Topics[0].Partitions) != 1 ||
		committed.Topics[0].Partitions[0].ErrorCode != 0 {
		t.Fatalf("commit disposable group progress: %v", err)
	}
}

func deleteRecordsBefore(t *testing.T, ctx context.Context, client *kgo.Client, offset int64) {
	t.Helper()
	partition := kmsg.NewDeleteRecordsRequestTopicPartition()
	partition.Offset = offset
	request := kmsg.NewPtrDeleteRecordsRequest()
	request.Topics = []kmsg.DeleteRecordsRequestTopic{
		{
			Topic:      kafkaTopic,
			Partitions: []kmsg.DeleteRecordsRequestTopicPartition{partition},
		},
	}
	request.TimeoutMillis = 10000
	response, err := client.Request(ctx, request)
	deleted, ok := response.(*kmsg.DeleteRecordsResponse)
	if err != nil || !ok || len(deleted.Topics) != 1 ||
		len(deleted.Topics[0].Partitions) != 1 ||
		deleted.Topics[0].Partitions[0].ErrorCode != 0 ||
		deleted.Topics[0].Partitions[0].LowWatermark != offset {
		t.Fatalf("delete disposable records before offset %d: %v", offset, err)
	}
}

func produce(t *testing.T, ctx context.Context, client *kgo.Client, events ...compatibilityEvent) {
	t.Helper()
	records := make([]*kgo.Record, 0, len(events))
	for _, event := range events {
		records = append(records, &kgo.Record{
			Topic: event.Topic, Key: []byte(event.Key), Value: event.Value,
		})
	}
	if err := client.ProduceSync(ctx, records...).FirstErr(); err != nil {
		t.Fatal(err)
	}
}

func loadRegistrationOracle(t *testing.T) compatibilityEvent {
	t.Helper()
	payload, err := os.ReadFile("../../testdata/events/oracle.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture registrationOracle
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	registration := fixture.Events.Registration
	if fixture.SchemaVersion != 1 || fixture.Ownership != "payment-disposable" ||
		fixture.Resources.RegisteredTopic != kafkaTopic ||
		fixture.Resources.ConsumerGroup != "payment-service" ||
		registration.Topic != kafkaTopic || registration.Key != "SYN-442-001" ||
		!bytes.Contains(registration.Value, []byte(`"totalPremium": 120.00`)) {
		t.Fatal(
			"registration oracle differs from the accepted registration contract",
		)
	}
	return registration
}

func changedPolicyNumber(source compatibilityEvent, number string) compatibilityEvent {
	return compatibilityEvent{
		Topic: source.Topic, Key: number,
		Value: bytes.ReplaceAll(source.Value, []byte(source.Key), []byte(number)),
	}
}

func changedPremium(source compatibilityEvent, premium string) compatibilityEvent {
	return compatibilityEvent{
		Topic: source.Topic, Key: source.Key,
		Value: bytes.Replace(source.Value, []byte("120.00"), []byte(premium), 1),
	}
}

func waitForOffset(t *testing.T, ctx context.Context, client *kgo.Client, want int64) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if offset := readOffset(t, ctx, client); offset == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("consumer progress did not reach %d", want)
}

func assertOffset(t *testing.T, ctx context.Context, client *kgo.Client, want int64) {
	t.Helper()
	if got := readOffset(t, ctx, client); got != want {
		t.Fatalf("committed offset = %d, want %d", got, want)
	}
}

func readOffset(t *testing.T, ctx context.Context, client *kgo.Client) int64 {
	t.Helper()
	request := kmsg.NewPtrOffsetFetchRequest()
	request.Group = kafkaGroup
	request.Topics = []kmsg.OffsetFetchRequestTopic{{Topic: kafkaTopic, Partitions: []int32{0}}}
	request.Groups = []kmsg.OffsetFetchRequestGroup{
		{
			Group: kafkaGroup,
			Topics: []kmsg.OffsetFetchRequestGroupTopic{
				{Topic: kafkaTopic, Partitions: []int32{0}},
			},
		},
	}
	request.RequireStable = true
	response, err := client.Request(ctx, request)
	fetched, ok := response.(*kmsg.OffsetFetchResponse)
	if err != nil || !ok {
		t.Fatalf("read committed progress: %v", err)
	}
	if len(fetched.Groups) == 1 && len(fetched.Groups[0].Topics) == 1 &&
		len(fetched.Groups[0].Topics[0].Partitions) == 1 {
		return fetched.Groups[0].Topics[0].Partitions[0].Offset
	}
	if len(fetched.Topics) == 1 && len(fetched.Topics[0].Partitions) == 1 {
		return fetched.Topics[0].Partitions[0].Offset
	}
	t.Fatal("committed progress response is incomplete")
	return -1
}

func waitForInactiveGroup(t *testing.T, ctx context.Context, client *kgo.Client) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if groupMembers(t, ctx, client) == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("consumer group remained active")
}

func groupMembers(t *testing.T, ctx context.Context, client *kgo.Client) int {
	t.Helper()
	request := kmsg.NewPtrDescribeGroupsRequest()
	request.Groups = []string{kafkaGroup}
	response, err := client.Request(ctx, request)
	described, ok := response.(*kmsg.DescribeGroupsResponse)
	if err != nil || !ok || len(described.Groups) != 1 || described.Groups[0].ErrorCode != 0 {
		t.Fatalf("describe disposable group: %v", err)
	}
	return len(described.Groups[0].Members)
}

type durableRegistration struct {
	accountNumber string
	premium       string
	coverageStart string
	amount        string
	entries       int
}

func readRegistration(
	t *testing.T,
	ctx context.Context,
	fixture *postgresfixture.Fixture,
	policyNumber string,
) durableRegistration {
	t.Helper()
	var result durableRegistration
	err := fixture.Admin.QueryRow(ctx, `
SELECT a.policy_account_number, a.registered_premium::text,
    a.registered_cover_from::text, min(e.amount)::text, count(e.id)::integer
FROM public.policy_account AS a
JOIN public.accounting_entry AS e ON e.policy_account_id = a.id
WHERE a.policy_number = $1
GROUP BY a.id, a.policy_account_number, a.registered_premium, a.registered_cover_from`,
		policyNumber,
	).Scan(
		&result.accountNumber,
		&result.premium,
		&result.coverageStart,
		&result.amount,
		&result.entries,
	)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func readRegistrationCounts(
	t *testing.T,
	ctx context.Context,
	fixture *postgresfixture.Fixture,
	policyNumber string,
) [2]int {
	t.Helper()
	var accounts, entries int
	err := fixture.Admin.QueryRow(ctx, `
SELECT count(DISTINCT a.id)::integer, count(e.id)::integer
FROM public.policy_account AS a
LEFT JOIN public.accounting_entry AS e ON e.policy_account_id = a.id
WHERE a.policy_number = $1`, policyNumber).Scan(&accounts, &entries)
	if err != nil {
		t.Fatal(err)
	}
	return [2]int{accounts, entries}
}

func assertRegistrationCounts(
	t *testing.T,
	ctx context.Context,
	fixture *postgresfixture.Fixture,
	policyNumber string,
	wantAccounts int,
	wantEntries int,
) {
	t.Helper()
	counts := readRegistrationCounts(t, ctx, fixture, policyNumber)
	accounts, entries := counts[0], counts[1]
	if accounts != wantAccounts || entries != wantEntries {
		t.Fatalf(
			"registration counts = (%d, %d), want (%d, %d)",
			accounts,
			entries,
			wantAccounts,
			wantEntries,
		)
	}
}

func assertPrivateReads(
	t *testing.T,
	ctx context.Context,
	store *postgres.Store,
	accountNumber string,
) {
	t.Helper()
	businessDate := time.Date(2025, time.December, 31, 0, 0, 0, 0, time.UTC)
	listAccounts, err := application.NewListAccounts(store)
	if err != nil {
		t.Fatal(err)
	}
	getAccountBalance, err := application.NewGetAccountBalance(
		store,
		func() time.Time { return businessDate },
	)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := listAccounts.Execute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, account := range accounts {
		if account.PolicyAccountNumber == accountNumber {
			found = true
		}
	}
	if !found {
		t.Fatal("registered account is missing from private reads")
	}
	before, err := getAccountBalance.Execute(ctx, accountNumber)
	if err != nil || before.Balance != "0.00" {
		t.Fatalf("balance before coverage = (%s, %v)", before.Balance, err)
	}
	businessDate = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	effective, err := getAccountBalance.Execute(ctx, accountNumber)
	if err != nil || effective.Balance != "-120.00" {
		t.Fatalf("balance at coverage = (%s, %v)", effective.Balance, err)
	}
}
