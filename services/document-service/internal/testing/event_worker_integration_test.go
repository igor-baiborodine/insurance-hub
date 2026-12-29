//go:build integration

package testing_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/config"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/domain"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/jsreport"
	documentkafka "github.com/igor-baiborodine/insurance-hub/services/document-service/internal/kafka"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/objectstore"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/postgres"
)

func TestEventWorkerIntegration_ResumesAfterMalformedRecordWithoutReplay(t *testing.T) {
	// given
	broker := requiredIntegrationSetting(t, "DOCUMENT_TEST_KAFKA_BROKERS")
	topic := requiredIntegrationSetting(t, "DOCUMENT_TEST_KAFKA_TOPIC")
	group := requiredIntegrationSetting(t, "DOCUMENT_TEST_KAFKA_GROUP")
	caCertificate, err := os.ReadFile(
		requiredIntegrationSetting(t, "DOCUMENT_TEST_KAFKA_CA_FILE"),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	producer, err := kgo.NewClient(integrationTLSOptions(t, broker, caCertificate)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(producer.Close)
	waitForIntegrationKafka(t, ctx, producer)
	// The disposable broker has no group or committed progress before the first start.
	createIntegrationTopic(t, ctx, producer, topic)

	renderer := &integrationRenderer{}
	uploader := &integrationUploader{}
	metadata := &integrationMetadata{written: make(chan struct{}, 4)}
	generation, err := application.NewGenerateDocument(renderer, uploader, metadata, metadata)
	if err != nil {
		t.Fatal(err)
	}
	settings := documentkafka.Settings{
		Brokers: []string{broker}, Group: group, Topic: topic,
		ClientID: "policy-registered-document-listener", CACert: caCertificate,
		EventType: "registered",
	}
	worker := newIntegrationWorker(t, ctx, settings, generation, discardIntegrationLogger)
	workerCtx, cancelWorker := context.WithCancel(ctx)
	workerResult := make(chan error, 1)
	go func() { workerResult <- worker.Run(workerCtx) }()
	checkIntegrationWorker(t, ctx, worker)

	// when
	produceIntegrationRecord(t, ctx, producer, topic, "SYN-363-A", registrationFor("SYN-363-A"))
	produceIntegrationRecord(t, ctx, producer, topic, "SYN-363-B", registrationFor("SYN-363-B"))
	waitForIntegrationWrites(t, ctx, metadata.written, 2)
	waitForIntegrationCommittedOffset(t, ctx, producer, topic, group, 2)
	stopIntegrationWorker(t, cancelWorker, workerResult, worker)

	restarted := newIntegrationWorker(t, ctx, settings, generation, discardIntegrationLogger)
	restartCtx, cancelRestart := context.WithCancel(ctx)
	restartResult := make(chan error, 1)
	go func() { restartResult <- restarted.Run(restartCtx) }()
	checkIntegrationWorker(t, ctx, restarted)
	produceIntegrationRecord(t, ctx, producer, topic, "OTHER", validRegistration)
	produceIntegrationRecord(t, ctx, producer, topic, "SYN-363-C", registrationFor("SYN-363-C"))
	waitForIntegrationWrites(t, ctx, metadata.written, 1)
	waitForIntegrationCommittedOffset(t, ctx, producer, topic, group, 4)
	stopIntegrationWorker(t, cancelRestart, restartResult, restarted)

	// then
	wantKeys := []string{
		"2026/02/SYN-363-A.pdf",
		"2026/02/SYN-363-B.pdf",
		"2026/02/SYN-363-C.pdf",
	}
	if renderer.count() != 3 || !slices.Equal(uploader.keys(), wantKeys) {
		t.Fatalf(
			"generation effects = renders:%d uploads:%v",
			renderer.count(),
			uploader.keys(),
		)
	}
	wantMetadata := []string{
		"SYN-363-A:2026/02/SYN-363-A.pdf",
		"SYN-363-B:2026/02/SYN-363-B.pdf",
		"SYN-363-C:2026/02/SYN-363-C.pdf",
	}
	if got := metadata.values(); !slices.Equal(got, wantMetadata) {
		t.Fatalf("metadata writes = %v", got)
	}
}

func TestEventWorkerIntegration_ResumesAtEarliestAfterOutOfRangeCommit(t *testing.T) {
	// given
	broker := requiredIntegrationSetting(t, "DOCUMENT_TEST_KAFKA_BROKERS")
	topic := requiredIntegrationSetting(t, "DOCUMENT_TEST_KAFKA_TOPIC")
	group := requiredIntegrationSetting(t, "DOCUMENT_TEST_KAFKA_GROUP")
	caCertificate, err := os.ReadFile(
		requiredIntegrationSetting(t, "DOCUMENT_TEST_KAFKA_CA_FILE"),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	producer, err := kgo.NewClient(integrationTLSOptions(t, broker, caCertificate)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(producer.Close)
	waitForIntegrationKafka(t, ctx, producer)
	createIntegrationTopic(t, ctx, producer, topic)
	renderer := &integrationRenderer{}
	uploader := &integrationUploader{}
	metadata := &integrationMetadata{written: make(chan struct{}, 8)}
	generation, err := application.NewGenerateDocument(renderer, uploader, metadata, metadata)
	if err != nil {
		t.Fatal(err)
	}
	settings := documentkafka.Settings{
		Brokers: []string{broker}, Group: group, Topic: topic,
		ClientID: "policy-registered-document-listener", CACert: caCertificate,
		EventType: "registered",
	}
	produceIntegrationRecord(t, ctx, producer, topic, "SYN-550-A", registrationFor("SYN-550-A"))
	produceIntegrationRecord(t, ctx, producer, topic, "SYN-550-B", registrationFor("SYN-550-B"))
	runIntegrationWorkerUntil(
		t, ctx, producer, settings, generation, discardIntegrationLogger, metadata, 2, 2,
	)

	// when
	// A commit beyond the log end resumes from the earliest retained offset.
	commitIntegrationOffset(t, ctx, producer, topic, group, 1002)
	var beyondEnd lockedBuffer
	runIntegrationWorkerUntil(
		t, ctx, producer, settings, generation,
		slog.New(slog.NewTextHandler(&beyondEnd, nil)), metadata, 2, 2,
	)
	// A commit below the log start resumes from the new log start.
	deleteIntegrationRecordsBefore(t, ctx, producer, topic, 2)
	produceIntegrationRecord(t, ctx, producer, topic, "SYN-550-C", registrationFor("SYN-550-C"))
	commitIntegrationOffset(t, ctx, producer, topic, group, 0)
	var belowStart lockedBuffer
	runIntegrationWorkerUntil(
		t, ctx, producer, settings, generation,
		slog.New(slog.NewTextHandler(&belowStart, nil)), metadata, 1, 3,
	)

	// then
	wantKeys := []string{
		"2026/02/SYN-550-A.pdf",
		"2026/02/SYN-550-B.pdf",
		"2026/02/SYN-550-A.pdf",
		"2026/02/SYN-550-B.pdf",
		"2026/02/SYN-550-C.pdf",
	}
	if renderer.count() != 5 || !slices.Equal(uploader.keys(), wantKeys) {
		t.Fatalf(
			"generation effects = renders:%d uploads:%v",
			renderer.count(),
			uploader.keys(),
		)
	}
	for name, logs := range map[string]string{
		"beyond the log end":  beyondEnd.String(),
		"below the log start": belowStart.String(),
	} {
		if strings.Count(logs, "kafka offset reset to earliest") != 1 ||
			strings.Count(strings.TrimSpace(logs), "\n") != 0 {
			t.Fatalf("%s reset logs = %q, want one fixed warning", name, logs)
		}
		for _, private := range []string{topic, group, "SYN-550", "1002"} {
			if strings.Contains(logs, private) {
				t.Fatalf("%s reset warning exposes %q", name, private)
			}
		}
	}
}

// runIntegrationWorkerUntil starts a worker, waits for the given number of generated documents
// and for the committed offset, then stops it, so a stop cannot cancel the last commit.
func runIntegrationWorkerUntil(
	t *testing.T,
	ctx context.Context,
	client *kgo.Client,
	settings documentkafka.Settings,
	generation *application.GenerateDocument,
	logger *slog.Logger,
	metadata *integrationMetadata,
	writes int,
	committed int64,
) {
	t.Helper()
	worker := newIntegrationWorker(t, ctx, settings, generation, logger)
	workerCtx, cancelWorker := context.WithCancel(ctx)
	workerResult := make(chan error, 1)
	go func() { workerResult <- worker.Run(workerCtx) }()
	checkIntegrationWorker(t, ctx, worker)
	waitForIntegrationWrites(t, ctx, metadata.written, writes)
	waitForIntegrationCommittedOffset(
		t, ctx, client, settings.Topic, settings.Group, committed,
	)
	stopIntegrationWorker(t, cancelWorker, workerResult, worker)
}

var discardIntegrationLogger = slog.New(slog.NewTextHandler(io.Discard, nil))

// lockedBuffer collects franz-go log output written from client goroutines.
type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (buffer *lockedBuffer) Write(data []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.buffer.Write(data)
}

func (buffer *lockedBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.buffer.String()
}

const validRegistration = `{"policy":{"number":"SYN-363","from":[2026,2,3],` +
	`"to":[2027,2,2],"policyHolder":"Synthetic Holder","productCode":"HSI",` +
	`"totalPremium":9007199254740993.1234567,"agentLogin":null}}`

func registrationFor(number string) string {
	return strings.Replace(validRegistration, "SYN-363", number, 1)
}

func TestEventWorkerIntegration_GeneratesRetrievableDocument(t *testing.T) {
	// This fixture uses an isolated group supplied only to the worker under test. Config loading
	// still validates the ordinary serving coordinates without acquiring that ordinary group.
	configured, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	broker := requiredIntegrationSetting(t, "DOCUMENT_TEST_KAFKA_BROKERS")
	topic := requiredIntegrationSetting(t, "DOCUMENT_TEST_KAFKA_TOPIC")
	group := requiredIntegrationSetting(t, "DOCUMENT_TEST_KAFKA_GROUP")
	caCertificate, err := os.ReadFile(
		requiredIntegrationSetting(t, "DOCUMENT_TEST_KAFKA_CA_FILE"),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	writerPool, err := pgxpool.New(ctx, configured.Events.WriterDatabase.URL.Value())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writerPool.Close)
	jsreportOrigin, err := url.Parse(
		requiredIntegrationSetting(t, "DOCUMENT_TEST_JSREPORT_URL"),
	)
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := jsreport.NewClient(jsreport.Settings{
		Origin: jsreportOrigin, ConnectTimeout: 2 * time.Second,
		RequestTimeout: 8 * time.Second, MaximumBytes: configured.MaximumDocumentBytes,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(renderer.Close)
	uploader, err := objectstore.NewWriter(
		configured.Events.WriterObjectStore,
		configured.Events.UploadTimeout,
		configured.MaximumDocumentBytes,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(uploader.Close)
	metadata, err := postgres.NewWriter(
		writerPool,
		nil,
		configured.Events.WriterDatabase.AcquireTimeout,
		configured.Events.WriterDatabase.QueryTimeout,
	)
	if err != nil {
		t.Fatal(err)
	}
	readerPool, err := pgxpool.New(ctx, configured.Database.URL.Value())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(readerPool.Close)
	lookup, err := postgres.NewReader(
		readerPool,
		nil,
		configured.Database.AcquireTimeout,
		configured.Database.QueryTimeout,
		configured.MaximumDocumentBytes,
		configured.MaximumResponseBytes,
	)
	if err != nil {
		t.Fatal(err)
	}
	generation, err := application.NewGenerateDocument(renderer, uploader, metadata, lookup)
	if err != nil {
		t.Fatal(err)
	}

	producer, err := kgo.NewClient(integrationTLSOptions(t, broker, caCertificate)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(producer.Close)
	waitForIntegrationKafka(t, ctx, producer)
	// The disposable broker has no group or committed progress before the first start.
	createIntegrationTopic(t, ctx, producer, topic)
	worker := newIntegrationWorker(t, ctx, documentkafka.Settings{
		Brokers: []string{broker}, Group: group, Topic: topic,
		ClientID: "policy-registered-document-listener", CACert: caCertificate,
		EventType: "registered",
	}, generation, discardIntegrationLogger)
	workerCtx, cancelWorker := context.WithCancel(ctx)
	workerResult := make(chan error, 1)
	go func() { workerResult <- worker.Run(workerCtx) }()
	checkIntegrationWorker(t, ctx, worker)

	produceIntegrationRecord(t, ctx, producer, topic, "SYN-363", validRegistration)
	waitForGeneratedDocument(t, ctx, configured)
	stopIntegrationWorker(t, cancelWorker, workerResult, worker)
}

func waitForGeneratedDocument(t *testing.T, ctx context.Context, configured config.Config) {
	t.Helper()
	readerPool, err := pgxpool.New(ctx, configured.Database.URL.Value())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(readerPool.Close)
	metadata, err := postgres.NewReader(
		readerPool,
		nil,
		configured.Database.AcquireTimeout,
		configured.Database.QueryTimeout,
		configured.MaximumDocumentBytes,
		configured.MaximumResponseBytes,
	)
	if err != nil {
		t.Fatal(err)
	}
	contents, err := objectstore.NewReader(
		configured.ObjectStore,
		configured.MaximumDocumentBytes,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(contents.Close)
	lookup, err := application.NewFindDocuments(
		metadata,
		contents,
		configured.MaximumResponseBytes,
		configured.MaximumConcurrentLookups,
	)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		result, lookupErr := lookup.Execute(ctx, "SYN-363")
		if lookupErr == nil && len(result.Documents) == 1 &&
			bytes.HasPrefix(result.Documents[0].Content, []byte("%PDF-")) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("generated document did not become retrievable")
}

func newIntegrationWorker(
	t *testing.T,
	ctx context.Context,
	settings documentkafka.Settings,
	generation *application.GenerateDocument,
	logger *slog.Logger,
) *documentkafka.Worker {
	t.Helper()
	worker, err := documentkafka.NewWorker(settings, generation.Execute, logger)
	if err != nil {
		t.Fatal(err)
	}
	preflightCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := worker.Preflight(preflightCtx); err != nil {
		t.Fatalf("worker preflight: %v", err)
	}
	return worker
}

func checkIntegrationWorker(t *testing.T, ctx context.Context, worker *documentkafka.Worker) {
	t.Helper()
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := worker.Check(checkCtx); err != nil {
		t.Fatalf("worker readiness: %v", err)
	}
}

func stopIntegrationWorker(
	t *testing.T,
	cancel context.CancelFunc,
	result <-chan error,
	worker *documentkafka.Worker,
) {
	t.Helper()
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("worker run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop")
	}
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelShutdown()
	if err := worker.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("worker shutdown: %v", err)
	}
}

func requiredIntegrationSetting(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is required", name)
	}
	return value
}

func integrationTLSOptions(t *testing.T, broker string, caCertificate []byte) []kgo.Opt {
	t.Helper()
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caCertificate) {
		t.Fatal("append fixture Kafka CA")
	}
	return []kgo.Opt{
		kgo.SeedBrokers(broker),
		kgo.DialTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}),
	}
}

func waitForIntegrationKafka(t *testing.T, ctx context.Context, client *kgo.Client) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := client.Ping(attemptCtx)
		cancel()
		if err == nil {
			return
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			t.Fatalf("Kafka did not become ready: %T", err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func createIntegrationTopic(t *testing.T, ctx context.Context, client *kgo.Client, topic string) {
	t.Helper()
	request := kmsg.NewPtrCreateTopicsRequest()
	request.TimeoutMillis = 30_000
	request.Topics = append(request.Topics, kmsg.CreateTopicsRequestTopic{
		Topic: topic, NumPartitions: 1, ReplicationFactor: 1,
	})
	response, err := client.Request(ctx, request)
	created, ok := response.(*kmsg.CreateTopicsResponse)
	if err != nil || !ok || len(created.Topics) != 1 || created.Topics[0].ErrorCode != 0 {
		t.Fatalf("create event topic = (%T, %v)", response, err)
	}
}

// commitIntegrationOffset commits with the default leader epoch (-1), so the broker reports
// OFFSET_OUT_OF_RANGE instead of a truncation and the client takes its configured reset.
func commitIntegrationOffset(
	t *testing.T,
	ctx context.Context,
	client *kgo.Client,
	topic string,
	group string,
	offset int64,
) {
	t.Helper()
	partition := kmsg.NewOffsetCommitRequestTopicPartition()
	partition.Offset = offset
	requestTopic := kmsg.NewOffsetCommitRequestTopic()
	requestTopic.Topic = topic
	requestTopic.Partitions = append(requestTopic.Partitions, partition)
	request := kmsg.NewPtrOffsetCommitRequest()
	request.Group = group
	request.Topics = append(request.Topics, requestTopic)
	response, err := client.Request(ctx, request)
	committed, ok := response.(*kmsg.OffsetCommitResponse)
	if err != nil || !ok || len(committed.Topics) != 1 ||
		len(committed.Topics[0].Partitions) != 1 ||
		committed.Topics[0].Partitions[0].ErrorCode != 0 {
		t.Fatalf("commit event progress = (%T, %v)", response, err)
	}
}

func readIntegrationCommittedOffset(
	t *testing.T,
	ctx context.Context,
	client *kgo.Client,
	topic string,
	group string,
) int64 {
	t.Helper()
	request := kmsg.NewPtrOffsetFetchRequest()
	request.Group = group
	request.Topics = []kmsg.OffsetFetchRequestTopic{{Topic: topic, Partitions: []int32{0}}}
	response, err := client.Request(ctx, request)
	fetched, ok := response.(*kmsg.OffsetFetchResponse)
	if err != nil || !ok || fetched.ErrorCode != 0 || len(fetched.Topics) != 1 ||
		len(fetched.Topics[0].Partitions) != 1 ||
		fetched.Topics[0].Partitions[0].ErrorCode != 0 {
		t.Fatalf("read committed event progress = (%T, %v)", response, err)
	}
	return fetched.Topics[0].Partitions[0].Offset
}

func waitForIntegrationCommittedOffset(
	t *testing.T,
	ctx context.Context,
	client *kgo.Client,
	topic string,
	group string,
	want int64,
) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	got := int64(-1)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if got = readIntegrationCommittedOffset(t, ctx, client, topic, group); got == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("committed event offset = %d, want %d", got, want)
}

func deleteIntegrationRecordsBefore(
	t *testing.T,
	ctx context.Context,
	client *kgo.Client,
	topic string,
	offset int64,
) {
	t.Helper()
	partition := kmsg.NewDeleteRecordsRequestTopicPartition()
	partition.Offset = offset
	request := kmsg.NewPtrDeleteRecordsRequest()
	request.Topics = []kmsg.DeleteRecordsRequestTopic{
		{Topic: topic, Partitions: []kmsg.DeleteRecordsRequestTopicPartition{partition}},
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

func produceIntegrationRecord(
	t *testing.T,
	ctx context.Context,
	producer *kgo.Client,
	topic string,
	key string,
	value string,
) {
	t.Helper()
	result := producer.ProduceSync(ctx, &kgo.Record{
		Topic: topic, Key: []byte(key), Value: []byte(value),
	})
	if err := result.FirstErr(); err != nil {
		t.Fatalf("produce event: %v", err)
	}
}

func waitForIntegrationWrites(
	t *testing.T,
	ctx context.Context,
	written <-chan struct{},
	count int,
) {
	t.Helper()
	for range count {
		select {
		case <-written:
		case <-ctx.Done():
			t.Fatal("generation effect not observed")
		}
	}
}

type integrationRenderer struct {
	mu      sync.Mutex
	renders int
}

func (renderer *integrationRenderer) Render(
	context.Context,
	domain.PolicyRegistration,
) ([]byte, error) {
	renderer.mu.Lock()
	defer renderer.mu.Unlock()
	renderer.renders++
	return []byte("%PDF-synthetic"), nil
}

func (renderer *integrationRenderer) count() int {
	renderer.mu.Lock()
	defer renderer.mu.Unlock()
	return renderer.renders
}

type integrationUploader struct {
	mu       sync.Mutex
	uploaded []string
}

func (uploader *integrationUploader) UploadPDF(
	_ context.Context,
	key string,
	_ []byte,
) error {
	uploader.mu.Lock()
	defer uploader.mu.Unlock()
	uploader.uploaded = append(uploader.uploaded, key)
	return nil
}

func (uploader *integrationUploader) keys() []string {
	uploader.mu.Lock()
	defer uploader.mu.Unlock()
	return append([]string(nil), uploader.uploaded...)
}

type integrationMetadata struct {
	mu      sync.Mutex
	inserts []string
	written chan struct{}
}

func (metadata *integrationMetadata) InsertObjectKey(
	_ context.Context,
	policyNumber string,
	objectKey string,
) error {
	metadata.mu.Lock()
	metadata.inserts = append(metadata.inserts, policyNumber+":"+objectKey)
	metadata.mu.Unlock()
	metadata.written <- struct{}{}
	return nil
}

// HasObjectKey reports no recorded key, so these consumer cases observe every generated
// registration; the real reader-role check runs in the generation smoke.
func (*integrationMetadata) HasObjectKey(context.Context, string, string) (bool, error) {
	return false, nil
}

func (metadata *integrationMetadata) values() []string {
	metadata.mu.Lock()
	defer metadata.mu.Unlock()
	return append([]string(nil), metadata.inserts...)
}
