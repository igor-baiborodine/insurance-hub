// Package kafka owns the Payment client of the Policy registration topic.
package kafka

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"strings"
	"sync/atomic"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"go.opentelemetry.io/otel/propagation"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/application"
)

const (
	policyRegistrationTopic = "policy-registered"
	pollTimeout             = 100 * time.Millisecond
	maxPollRecords          = 1
	coordinatorRetry        = 250 * time.Millisecond
	assignmentStability     = 250 * time.Millisecond
	retryInitial            = time.Second
	maxRetries              = 3
	workerReady             = int32(1)
	workerRunning           = int32(2)
	workerFailed            = int32(3)
	workerDraining          = int32(4)
	workerStopped           = int32(5)
)

var (
	// ErrRegistrationHeld reports a record from a topic the worker does not consume. Retrying cannot
	// change it, so the worker stops without advancing Kafka progress.
	ErrRegistrationHeld = errors.New("payment registration held")

	errAssignmentLost   = errors.New("payment registration consumer: assignment lost")
	errRetriesExhausted = errors.New("payment registration consumer: retries exhausted")

	errCoordinatorUnavailable = errors.New(
		"preflight Payment registration consumer: group coordinator unavailable",
	)
)

// Settings captures the registration topic client behavior.
type Settings struct {
	Brokers  []string
	Topic    string
	ClientID string
	CACert   []byte
}

// RegistrationSettings adds the isolated consumer-group identity to the trusted client settings.
type RegistrationSettings struct {
	Settings
	Group         string
	Propagator    propagation.TextMapPropagator
	Observe       func(context.Context) (context.Context, func(context.Context, string, error))
	CommitFailure func(context.Context)
}

type requestClient interface {
	Request(context.Context, kmsg.Request) (kmsg.Response, error)
	Close()
}

type pollResult struct {
	records []*kgo.Record
	errors  []error
}

type consumerClient interface {
	Poll(context.Context, int) pollResult
	Ping(context.Context) error
	CommitRecords(context.Context, ...*kgo.Record) error
	AllowRebalance()
	CloseAllowingRebalance()
}

// RegisterPolicy invokes the application use case without exposing Kafka types to it.
type RegisterPolicy func(context.Context, application.PolicyRegistration) error

type clientFactory interface {
	newInspector(...kgo.Opt) (requestClient, error)
	newConsumer(...kgo.Opt) (consumerClient, error)
}

type franzFactory struct{}

type franzConsumer struct{ client *kgo.Client }

func (franzFactory) newInspector(options ...kgo.Opt) (requestClient, error) {
	return kgo.NewClient(options...)
}

func (franzFactory) newConsumer(options ...kgo.Opt) (consumerClient, error) {
	client, err := kgo.NewClient(options...)
	if err != nil {
		return nil, err
	}
	return franzConsumer{client: client}, nil
}

func (client franzConsumer) Poll(ctx context.Context, limit int) pollResult {
	fetches := client.client.PollRecords(ctx, limit)
	result := pollResult{records: fetches.Records()}
	for _, fetchErr := range fetches.Errors() {
		result.errors = append(result.errors, fetchErr.Err)
	}
	return result
}

func (client franzConsumer) Ping(ctx context.Context) error { return client.client.Ping(ctx) }

func (client franzConsumer) CommitRecords(ctx context.Context, records ...*kgo.Record) error {
	return client.client.CommitRecords(ctx, records...)
}

func (client franzConsumer) AllowRebalance() { client.client.AllowRebalance() }

func (client franzConsumer) CloseAllowingRebalance() {
	client.client.CloseAllowingRebalance()
}

// Worker owns the Payment registration topic client. It neither joins a group nor fetches,
// produces or commits offsets.
type Worker struct {
	preflight func(context.Context) error
}

// RegistrationWorker consumes one registration at a time and commits only handled records.
type RegistrationWorker struct {
	client         consumerClient
	preflight      func(context.Context) (consumerClient, error)
	registerPolicy RegisterPolicy
	topic          string
	propagator     propagation.TextMapPropagator
	observe        func(context.Context) (context.Context, func(context.Context, string, error))
	commitFailure  func(context.Context)
	logger         *slog.Logger
	assigned       *atomic.Bool
	state          atomic.Int32
	retryInitial   time.Duration
}

// NewWorker constructs the registration topic client without contacting Kafka.
func NewWorker(settings Settings) (*Worker, error) {
	if len(settings.Brokers) == 0 || settings.Topic == "" || settings.ClientID == "" {
		return nil, errors.New("configure Payment registration worker: incomplete settings")
	}
	if len(bytes.TrimSpace(settings.CACert)) == 0 {
		return nil, errors.New(
			"configure Payment registration worker: empty CA certificate",
		)
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		return nil, errors.New("configure Payment registration worker: load system roots")
	}
	if !roots.AppendCertsFromPEM(settings.CACert) {
		return nil, errors.New(
			"configure Payment registration worker: invalid CA certificate",
		)
	}
	tlsSettings := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	baseOptions := []kgo.Opt{
		kgo.SeedBrokers(settings.Brokers...),
		kgo.ClientID(settings.ClientID),
		kgo.DialTLSConfig(tlsSettings),
	}
	return &Worker{preflight: func(ctx context.Context) error {
		inspector, err := kgo.NewClient(baseOptions...)
		if err != nil {
			return errors.New(
				"preflight Payment registration worker: create Kafka inspector",
			)
		}
		defer inspector.Close()
		_, err = readTopicPartitions(ctx, inspector, settings.Topic)
		return err
	}}, nil
}

// NewRegistrationWorker constructs a group consumer only after the topic and an inactive group
// are verified.
func NewRegistrationWorker(
	settings RegistrationSettings,
	registerPolicy RegisterPolicy,
	logger *slog.Logger,
) (*RegistrationWorker, error) {
	return newRegistrationWorker(settings, registerPolicy, logger, franzFactory{})
}

func newRegistrationWorker(
	settings RegistrationSettings,
	registerPolicy RegisterPolicy,
	logger *slog.Logger,
	factory clientFactory,
) (*RegistrationWorker, error) {
	if len(settings.Brokers) == 0 || settings.Group == "" ||
		settings.Topic != policyRegistrationTopic || settings.ClientID == "" ||
		registerPolicy == nil || logger == nil || factory == nil {
		return nil, errors.New(
			"configure Payment registration consumer: incomplete settings",
		)
	}
	if len(bytes.TrimSpace(settings.CACert)) == 0 {
		return nil, errors.New(
			"configure Payment registration consumer: empty CA certificate",
		)
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		return nil, errors.New(
			"configure Payment registration consumer: load system roots",
		)
	}
	if !roots.AppendCertsFromPEM(settings.CACert) {
		return nil, errors.New(
			"configure Payment registration consumer: invalid CA certificate",
		)
	}
	tlsSettings := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	baseOptions := []kgo.Opt{
		kgo.SeedBrokers(settings.Brokers...),
		kgo.ClientID(settings.ClientID),
		kgo.DialTLSConfig(tlsSettings),
	}
	consumerOptions := []kgo.Opt{
		kgo.SeedBrokers(settings.Brokers...),
		kgo.ClientID(settings.ClientID),
		kgo.ConsumerGroup(settings.Group),
		kgo.ConsumeTopics(settings.Topic),
		kgo.DisableAutoCommit(),
		kgo.SessionTimeout(10 * time.Second),
		kgo.HeartbeatInterval(3 * time.Second),
		kgo.RebalanceTimeout(5 * time.Minute),
		kgo.Balancers(kgo.RangeBalancer()),
		kgo.FetchMaxWait(500 * time.Millisecond),
		kgo.BlockRebalanceOnPoll(),
		kgo.DialTLSConfig(tlsSettings),
		kgo.ConsumeStartOffset(kgo.NewOffset().AtStart()),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.WithLogger(resetLogger{logger: logger}),
	}
	assigned := &atomic.Bool{}
	consumerOptions = append(consumerOptions,
		kgo.OnPartitionsAssigned(func(context.Context, *kgo.Client, map[string][]int32) {
			assigned.Store(true)
		}),
		kgo.OnPartitionsRevoked(func(context.Context, *kgo.Client, map[string][]int32) {
			assigned.Store(false)
		}),
		kgo.OnPartitionsLost(func(context.Context, *kgo.Client, map[string][]int32) {
			assigned.Store(false)
		}),
	)
	worker := &RegistrationWorker{
		registerPolicy: registerPolicy,
		topic:          settings.Topic,
		propagator:     settings.Propagator,
		observe:        settings.Observe,
		commitFailure:  settings.CommitFailure,
		logger:         logger,
		assigned:       assigned,
		retryInitial:   retryInitial,
	}
	worker.preflight = func(ctx context.Context) (consumerClient, error) {
		inspector, err := factory.newInspector(baseOptions...)
		if err != nil {
			return nil, errors.New(
				"preflight Payment registration consumer: create Kafka inspector",
			)
		}
		if inspector == nil {
			return nil, errors.New(
				"preflight Payment registration consumer: Kafka inspector is required",
			)
		}
		if err := verifyStartable(
			ctx,
			inspector,
			settings.Topic,
			settings.Group,
		); err != nil {
			inspector.Close()
			return nil, err
		}
		inspector.Close()
		consumer, err := factory.newConsumer(consumerOptions...)
		if err != nil {
			return nil, errors.New(
				"preflight Payment registration consumer: create Kafka consumer",
			)
		}
		return consumer, nil
	}
	return worker, nil
}

// Preflight verifies the existing registration topic and its partition leaders once.
func (worker *Worker) Preflight(ctx context.Context) error {
	if worker == nil {
		return errors.New("preflight Payment registration worker: worker is required")
	}
	if worker.preflight == nil {
		return nil
	}
	if err := worker.preflight(ctx); err != nil {
		return err
	}
	worker.preflight = nil
	return nil
}

// Preflight verifies the topic and an inactive group before constructing the group consumer.
func (worker *RegistrationWorker) Preflight(ctx context.Context) error {
	if worker == nil {
		return errors.New(
			"preflight Payment registration consumer: worker is required",
		)
	}
	if worker.preflight == nil {
		return nil
	}
	client, err := worker.preflight(ctx)
	if err != nil {
		return err
	}
	if client == nil {
		return errors.New(
			"preflight Payment registration consumer: consumer is required",
		)
	}
	worker.client = client
	worker.preflight = nil
	worker.state.Store(workerReady)
	return nil
}

// Check reports whether the consuming worker can accept or is processing registrations, verifies
// broker reachability and waits for a stable group assignment.
func (worker *RegistrationWorker) Check(ctx context.Context) error {
	if worker == nil {
		return errors.New("check Payment registration consumer: worker is required")
	}
	switch worker.state.Load() {
	case workerReady, workerRunning:
	default:
		return errors.New("check Payment registration consumer: worker is unavailable")
	}
	if err := worker.client.Ping(ctx); err != nil {
		worker.logger.ErrorContext(
			ctx,
			"policy event worker readiness failed",
			slog.String("event_type", "registered"),
			slog.String("reason", "kafka_unavailable"),
		)
		return errors.New("check Payment registration consumer: Kafka unavailable")
	}
	stableSince := time.Time{}
	for {
		if worker.assigned.Load() {
			if stableSince.IsZero() {
				stableSince = time.Now()
			}
			if time.Since(stableSince) >= assignmentStability {
				return nil
			}
		} else {
			stableSince = time.Time{}
		}
		select {
		case <-ctx.Done():
			worker.logger.ErrorContext(
				context.Background(),
				"policy event worker readiness failed",
				slog.String("event_type", "registered"),
				slog.String("reason", "group_assignment_unavailable"),
			)
			return errors.New(
				"check Payment registration consumer: group assignment unavailable",
			)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Run handles records in fetch order and acknowledges each durable result synchronously. It
// commits each record only after it is handled or skipped as permanently malformed. A failed
// operation or commit is retried up to three
// times with backoff and then skipped, so the process keeps running. A
// record from another topic stops the worker. A detected log truncation logs one fixed warning,
// any other fetch error logs one fixed error, and polling continues.
func (worker *RegistrationWorker) Run(ctx context.Context) error {
	if worker == nil || worker.client == nil {
		return errors.New("run Payment registration consumer: preflight is required")
	}
	worker.state.Store(workerRunning)
	defer func() {
		if worker.state.Load() == workerRunning {
			worker.state.Store(workerStopped)
		}
	}()
	for ctx.Err() == nil {
		pollCtx, cancel := context.WithTimeout(ctx, pollTimeout)
		result := worker.client.Poll(pollCtx, maxPollRecords)
		cancel()
		if ctx.Err() != nil {
			worker.client.AllowRebalance()
			return nil
		}
		for _, fetchErr := range result.errors {
			var dataLoss *kgo.ErrDataLoss
			switch {
			case errors.Is(fetchErr, context.Canceled),
				errors.Is(fetchErr, context.DeadlineExceeded):
			case errors.As(fetchErr, &dataLoss):
				// franz-go already resumes where the log diverged; the truncated records cannot
				// be recovered from Kafka, so the worker keeps running and reports it once.
				worker.logger.WarnContext(ctx, "kafka data loss detected")
			default:
				worker.logger.ErrorContext(ctx, "policy event fetch failed")
			}
		}
		for _, record := range result.records {
			if record.Topic != worker.topic {
				recordCtx, finish := worker.start(ctx, record)
				worker.client.AllowRebalance()
				worker.state.Store(workerFailed)
				finish(recordCtx, "error", ErrRegistrationHeld)
				return ErrRegistrationHeld
			}
			// A record that is not committed must not be followed by a later commit, so a lost
			// assignment drops the rest of the batch and the next owner receives it again.
			if err := worker.process(ctx, record); err != nil {
				break
			}
		}
		worker.client.AllowRebalance()
	}
	return nil
}

// process handles and commits one record. A failed attempt is retried up to maxRetries times, unless the
// worker stops or the partition is no longer assigned. A record whose handling still fails is
// skipped, and a commit that still fails is given up; the next commit covers its offset.
func (worker *RegistrationWorker) process(ctx context.Context, record *kgo.Record) error {
	registration, decodeErr := decodeRegistration(record.Key, record.Value)
	handled := false
	for retry := 1; ; retry++ {
		if worker.assigned != nil && !worker.assigned.Load() {
			return errAssignmentLost
		}
		if worker.attempt(ctx, record, registration, decodeErr, &handled) {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if retry > maxRetries {
			if !handled {
				worker.skip(ctx, record)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			worker.cancelled(ctx, record)
			return ctx.Err()
		case <-time.After(retryDelay(worker.retryInitial, retry)):
		}
	}
}

// attempt registers the record once, unless an earlier attempt already did, and commits it. It
// reports whether the record is committed.
func (worker *RegistrationWorker) attempt(
	ctx context.Context,
	record *kgo.Record,
	registration application.PolicyRegistration,
	decodeErr error,
	handled *bool,
) bool {
	recordCtx, finish := worker.start(ctx, record)
	outcome := "success"
	if decodeErr != nil {
		outcome = "malformed"
		if !*handled {
			worker.logger.WarnContext(recordCtx, "malformed policy event skipped")
		}
	} else if !*handled {
		if err := worker.registerPolicy(recordCtx, registration); err != nil {
			if ctx.Err() != nil {
				finish(recordCtx, "cancelled", ctx.Err())
				return false
			}
			finish(recordCtx, "error", err)
			worker.logger.ErrorContext(recordCtx, "policy account registration failed")
			return false
		}
	}
	*handled = true
	if err := worker.client.CommitRecords(recordCtx, record); err != nil {
		if ctx.Err() != nil {
			finish(recordCtx, "cancelled", ctx.Err())
			return false
		}
		if worker.commitFailure != nil {
			worker.commitFailure(recordCtx)
		}
		finish(recordCtx, "error", err)
		return false
	}
	finish(recordCtx, outcome, decodeErr)
	return true
}

func (worker *RegistrationWorker) start(
	ctx context.Context,
	record *kgo.Record,
) (context.Context, func(context.Context, string, error)) {
	recordCtx := ctx
	if worker.propagator != nil {
		recordCtx = worker.propagator.Extract(ctx, kafkaHeaderCarrier(record.Headers))
	}
	if worker.observe == nil {
		return recordCtx, func(context.Context, string, error) {}
	}
	return worker.observe(recordCtx)
}

// cancelled records a shutdown that interrupted the wait before the next attempt.
func (worker *RegistrationWorker) cancelled(ctx context.Context, record *kgo.Record) {
	recordCtx, finish := worker.start(ctx, record)
	finish(recordCtx, "cancelled", ctx.Err())
}

// skip commits a record whose handling failed on every retry, so the next record can be handled.
// The skipped policy is repaired from Policy, the system of record.
func (worker *RegistrationWorker) skip(ctx context.Context, record *kgo.Record) {
	recordCtx, finish := worker.start(ctx, record)
	worker.logger.ErrorContext(recordCtx, "policy event skipped after retries")
	if err := worker.client.CommitRecords(recordCtx, record); err != nil && ctx.Err() == nil {
		if worker.commitFailure != nil {
			worker.commitFailure(recordCtx)
		}
	}
	finish(recordCtx, "exhausted", errRetriesExhausted)
}

// retryDelay is the wait before a retry: 1, 2 and 4 times the initial delay.
func retryDelay(initial time.Duration, retry int) time.Duration {
	return initial << (retry - 1)
}

// Shutdown releases blocked rebalances and closes without committing fetched offsets.
func (worker *RegistrationWorker) Shutdown(ctx context.Context) error {
	if worker == nil || worker.client == nil {
		return nil
	}
	worker.state.Store(workerDraining)
	worker.client.AllowRebalance()
	closed := make(chan struct{})
	go func() {
		worker.client.CloseAllowingRebalance()
		close(closed)
	}()
	select {
	case <-closed:
		worker.state.Store(workerStopped)
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// verifyStartable requires the topic metadata and no active group member. A missing or
// out-of-range committed position is valid: the consumer starts from the earliest offset.
func verifyStartable(ctx context.Context, client requestClient, topic string, group string) error {
	if _, err := readTopicPartitions(ctx, client, topic); err != nil {
		return err
	}
	return requireInactiveGroup(ctx, client, group)
}

func readTopicPartitions(
	ctx context.Context,
	client requestClient,
	topic string,
) ([]int32, error) {
	request := kmsg.NewPtrMetadataRequest()
	request.AllowAutoTopicCreation = false
	request.Topics = []kmsg.MetadataRequestTopic{{Topic: kmsg.StringPtr(topic)}}
	response, err := client.Request(ctx, request)
	metadata, ok := response.(*kmsg.MetadataResponse)
	if err != nil || !ok || metadata == nil || len(metadata.Topics) != 1 ||
		metadata.Topics[0].Topic == nil || *metadata.Topics[0].Topic != topic ||
		metadata.Topics[0].ErrorCode != 0 || metadata.Topics[0].IsInternal ||
		len(metadata.Topics[0].Partitions) == 0 {
		return nil, errors.New("preflight Payment registration worker: topic unavailable")
	}
	partitions := make([]int32, 0, len(metadata.Topics[0].Partitions))
	seen := make(map[int32]struct{}, len(metadata.Topics[0].Partitions))
	for _, partition := range metadata.Topics[0].Partitions {
		if partition.ErrorCode != 0 || partition.Leader < 0 {
			return nil, errors.New(
				"preflight Payment registration worker: partition unavailable",
			)
		}
		if _, duplicate := seen[partition.Partition]; duplicate {
			return nil, errors.New(
				"preflight Payment registration worker: duplicate partition",
			)
		}
		seen[partition.Partition] = struct{}{}
		partitions = append(partitions, partition.Partition)
	}
	return partitions, nil
}

func requireInactiveGroup(ctx context.Context, client requestClient, group string) error {
	for {
		err := describeInactiveGroup(ctx, client, group)
		if !errors.Is(err, errCoordinatorUnavailable) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(coordinatorRetry):
		}
	}
}

// describeInactiveGroup reports a retriable coordinator error, such as a new cluster that has not
// created its offsets topic yet, separately from a group that is not inactive.
func describeInactiveGroup(ctx context.Context, client requestClient, group string) error {
	request := kmsg.NewPtrDescribeGroupsRequest()
	request.Groups = []string{group}
	response, err := client.Request(ctx, request)
	if err != nil && kerr.IsRetriable(err) {
		return errCoordinatorUnavailable
	}
	described, ok := response.(*kmsg.DescribeGroupsResponse)
	if err != nil || !ok || described == nil || len(described.Groups) != 1 ||
		described.Groups[0].Group != group {
		return errors.New(
			"preflight Payment registration consumer: group is not inactive",
		)
	}
	code := described.Groups[0].ErrorCode
	// A group that does not exist yet has no member; the consumer creates it on first join.
	if code == kerr.GroupIDNotFound.Code {
		return nil
	}
	if code != 0 && kerr.IsRetriable(kerr.ErrorForCode(code)) {
		return errCoordinatorUnavailable
	}
	if code != 0 || len(described.Groups[0].Members) != 0 {
		return errors.New(
			"preflight Payment registration consumer: group is not inactive",
		)
	}
	return nil
}

type kafkaHeaderCarrier []kgo.RecordHeader

func (carrier kafkaHeaderCarrier) Get(key string) string {
	for _, header := range carrier {
		if header.Key == key {
			return string(header.Value)
		}
	}
	return ""
}

func (carrier kafkaHeaderCarrier) Set(key, value string) {
	for index := range carrier {
		if carrier[index].Key == key {
			carrier[index].Value = []byte(value)
			return
		}
	}
}

func (carrier kafkaHeaderCarrier) Keys() []string {
	keys := make([]string, 0, len(carrier))
	for _, header := range carrier {
		keys = append(keys, header.Key)
	}
	return keys
}

// resetLogger reports franz-go offset resets with one fixed warning. It drops every franz-go
// key/value pair, so no topic, group, partition, offset or raw error reaches the service logs.
type resetLogger struct{ logger *slog.Logger }

const offsetResetPrefix = "received OFFSET_OUT_OF_RANGE"

func (resetLogger) Level() kgo.LogLevel { return kgo.LogLevelInfo }

func (adapter resetLogger) Log(_ kgo.LogLevel, message string, _ ...any) {
	if strings.HasPrefix(message, offsetResetPrefix) {
		adapter.logger.Warn("kafka offset reset to earliest")
	}
}

var (
	errMalformedRegistration = errors.New("malformed policy registration")
	errMissingPolicyNumber   = errors.New("missing policy number")
	errPolicyKeyMismatch     = errors.New("policy registration key mismatch")
	errInvalidPremium        = errors.New("invalid policy registration premium")
	errInvalidCoverageStart  = errors.New("invalid policy registration coverage start")
	numeric19Scale2Limit     = new(big.Int).Exp(big.NewInt(10), big.NewInt(19), nil)
)

type registrationEnvelope struct {
	Policy *registrationPolicy `json:"policy"`
}

type registrationPolicy struct {
	Number       string      `json:"number"`
	From         []int       `json:"from"`
	TotalPremium json.Number `json:"totalPremium"`
}

// decodeRegistration validates Policy's keyed registration contract. Its errors never contain
// the record contents, and every one is permanent: redelivery cannot change the record.
func decodeRegistration(key, value []byte) (application.PolicyRegistration, error) {
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	var envelope registrationEnvelope
	if err := decoder.Decode(&envelope); err != nil || envelope.Policy == nil {
		return application.PolicyRegistration{}, errMalformedRegistration
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return application.PolicyRegistration{}, errMalformedRegistration
	}

	policy := envelope.Policy
	if strings.TrimSpace(policy.Number) == "" {
		return application.PolicyRegistration{}, errMissingPolicyNumber
	}
	if string(key) != policy.Number {
		return application.PolicyRegistration{}, errPolicyKeyMismatch
	}
	premium, err := exactNumeric19Scale2(policy.TotalPremium)
	if err != nil {
		return application.PolicyRegistration{}, err
	}
	coverageStart, err := calendarDate(policy.From)
	if err != nil {
		return application.PolicyRegistration{}, err
	}
	return application.PolicyRegistration{
		PolicyNumber: policy.Number, Premium: premium, CoverageStart: coverageStart,
	}, nil
}

func exactNumeric19Scale2(number json.Number) (string, error) {
	text := number.String()
	value, ok := new(big.Rat).SetString(text)
	if !ok {
		return "", errInvalidPremium
	}
	scaled := new(big.Rat).Mul(value, big.NewRat(100, 1))
	if scaled.Denom().Cmp(big.NewInt(1)) != 0 {
		return "", errInvalidPremium
	}
	absCents := new(big.Int).Abs(scaled.Num())
	if absCents.Cmp(numeric19Scale2Limit) >= 0 {
		return "", errInvalidPremium
	}
	return text, nil
}

func calendarDate(parts []int) (time.Time, error) {
	if len(parts) != 3 || parts[0] < 1 {
		return time.Time{}, errInvalidCoverageStart
	}
	year, month, day := parts[0], time.Month(parts[1]), parts[2]
	date := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	if date.Year() != year || date.Month() != month || date.Day() != day {
		return time.Time{}, errInvalidCoverageStart
	}
	return date, nil
}
