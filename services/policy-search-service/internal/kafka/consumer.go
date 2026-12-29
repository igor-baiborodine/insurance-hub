// Package kafka consumes the Policy registration and termination event envelopes.
package kafka

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"go.opentelemetry.io/otel/propagation"

	"github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/domain"
)

const (
	pollTimeout         = 100 * time.Millisecond
	maxRecords          = 500
	assignmentStability = 250 * time.Millisecond
	coordinatorRetry    = 250 * time.Millisecond
	retryInitial        = time.Second
	maxRetries          = 3
)

var (
	errAssignmentLost   = errors.New("policy event worker: assignment lost")
	errRetriesExhausted = errors.New("policy event worker: retries exhausted")

	errCoordinatorUnavailable = errors.New(
		"preflight policy event workers: group coordinator unavailable",
	)
)

// Settings configures one policy event worker.
type Settings struct {
	Brokers    []string
	Group      string
	Topic      string
	ClientID   string
	CACert     []byte
	EventType  string
	Propagator propagation.TextMapPropagator
	Observe    func(context.Context, string) (context.Context, func(context.Context, string, error))
	// CommitFailure records a fixed offset commit failure; nil logs it instead.
	CommitFailure func(context.Context, string)
}

// ProjectPolicy invokes the application use case without exposing Kafka types to it.
type ProjectPolicy func(context.Context, application.PolicyEvent) error

type pollResult struct {
	records []*kgo.Record
	errors  []error
}

type requestClient interface {
	Request(context.Context, kmsg.Request) (kmsg.Response, error)
	Close()
}

type consumerClient interface {
	Poll(context.Context, int) pollResult
	Ping(context.Context) error
	AllowRebalance()
	CommitRecords(context.Context, ...*kgo.Record) error
	CloseAllowingRebalance()
}

type franzClient struct{ client *kgo.Client }

func (client franzClient) Poll(ctx context.Context, limit int) pollResult {
	fetches := client.client.PollRecords(ctx, limit)
	result := pollResult{records: fetches.Records()}
	for _, fetchErr := range fetches.Errors() {
		result.errors = append(result.errors, fetchErr.Err)
	}
	return result
}

func (client franzClient) Ping(ctx context.Context) error { return client.client.Ping(ctx) }
func (client franzClient) AllowRebalance()                { client.client.AllowRebalance() }
func (client franzClient) CommitRecords(ctx context.Context, records ...*kgo.Record) error {
	return client.client.CommitRecords(ctx, records...)
}
func (client franzClient) CloseAllowingRebalance() { client.client.CloseAllowingRebalance() }

// Worker synchronously projects one record at a time and commits only handled records.
type Worker struct {
	client        consumerClient
	connect       func() (consumerClient, error)
	projectPolicy ProjectPolicy
	logger        *slog.Logger
	assigned      *atomic.Bool
	eventType     string
	propagator    propagation.TextMapPropagator
	observe       func(context.Context, string) (context.Context, func(context.Context, string, error))
	commitFailure func(context.Context, string)
	retryInitial  time.Duration
}

// NewWorker prepares one topic consumer. It creates no Kafka client: Connect creates the group
// consumer after Preflight has passed.
func NewWorker(
	settings Settings,
	projectPolicy ProjectPolicy,
	logger *slog.Logger,
) (*Worker, error) {
	if len(settings.Brokers) == 0 || settings.Group == "" || settings.Topic == "" ||
		settings.ClientID == "" || settings.EventType == "" || projectPolicy == nil || logger == nil {
		return nil, errors.New("configure policy event worker: incomplete settings")
	}
	tlsSettings, err := trustedTLS(settings.CACert)
	if err != nil {
		return nil, err
	}
	options := []kgo.Opt{
		kgo.SeedBrokers(settings.Brokers...),
		kgo.ClientID(settings.ClientID),
		kgo.ConsumerGroup(settings.Group),
		kgo.ConsumeTopics(settings.Topic),
		kgo.ConsumeStartOffset(kgo.NewOffset().AtStart()),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.SessionTimeout(10 * time.Second),
		kgo.HeartbeatInterval(3 * time.Second),
		kgo.RebalanceTimeout(5 * time.Minute),
		kgo.Balancers(kgo.RangeBalancer()),
		kgo.FetchMaxWait(500 * time.Millisecond),
		kgo.BlockRebalanceOnPoll(),
		kgo.DialTLSConfig(tlsSettings),
		kgo.WithLogger(resetLogger{logger: logger}),
	}
	assigned := &atomic.Bool{}
	options = append(options,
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
	return &Worker{
		connect: func() (consumerClient, error) {
			consumer, err := kgo.NewClient(options...)
			if err != nil {
				return nil, errors.New(
					"connect policy event worker: create Kafka consumer",
				)
			}
			return franzClient{client: consumer}, nil
		},
		projectPolicy: projectPolicy,
		logger:        logger, assigned: assigned,
		eventType: settings.EventType, propagator: settings.Propagator,
		observe: settings.Observe, commitFailure: settings.CommitFailure,
		retryInitial: retryInitial,
	}, nil
}

// Connect creates the worker's group consumer. Call it only after Preflight has passed.
func (worker *Worker) Connect() error {
	if worker == nil {
		return errors.New("connect policy event worker: worker is required")
	}
	if worker.connect == nil {
		return nil
	}
	client, err := worker.connect()
	if err != nil {
		return err
	}
	if client == nil {
		return errors.New("connect policy event worker: consumer is required")
	}
	worker.client = client
	worker.connect = nil
	return nil
}

// Preflight proves that every topic exists and that the group has no active member. The workers
// share one group, so it runs once, before any worker connects; a running member of an older
// instance therefore refuses startup instead of sharing the partitions.
func Preflight(ctx context.Context, settings Settings, topics []string) error {
	if len(settings.Brokers) == 0 || settings.Group == "" || settings.ClientID == "" ||
		len(topics) == 0 {
		return errors.New("preflight policy event workers: incomplete settings")
	}
	tlsSettings, err := trustedTLS(settings.CACert)
	if err != nil {
		return err
	}
	inspector, err := kgo.NewClient(
		kgo.SeedBrokers(settings.Brokers...),
		kgo.ClientID(settings.ClientID),
		kgo.DialTLSConfig(tlsSettings),
	)
	if err != nil {
		return errors.New("preflight policy event workers: create Kafka inspector")
	}
	defer inspector.Close()
	return verifyStartable(ctx, inspector, topics, settings.Group)
}

func trustedTLS(caCert []byte) (*tls.Config, error) {
	if len(bytes.TrimSpace(caCert)) == 0 {
		return nil, errors.New("configure policy event worker: empty CA certificate")
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		return nil, errors.New("configure policy event worker: load system roots")
	}
	if !roots.AppendCertsFromPEM(caCert) {
		return nil, errors.New("configure policy event worker: invalid CA certificate")
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}, nil
}

// verifyStartable requires each topic's metadata and no active group member. A missing or
// out-of-range committed position is valid: the consumer starts from the earliest offset.
func verifyStartable(
	ctx context.Context,
	client requestClient,
	topics []string,
	group string,
) error {
	for _, topic := range topics {
		if err := requireTopic(ctx, client, topic); err != nil {
			return err
		}
	}
	return requireInactiveGroup(ctx, client, group)
}

func requireTopic(ctx context.Context, client requestClient, topic string) error {
	request := kmsg.NewPtrMetadataRequest()
	request.AllowAutoTopicCreation = false
	request.Topics = []kmsg.MetadataRequestTopic{{Topic: kmsg.StringPtr(topic)}}
	response, err := client.Request(ctx, request)
	metadata, ok := response.(*kmsg.MetadataResponse)
	if err != nil || !ok || metadata == nil || len(metadata.Topics) != 1 ||
		metadata.Topics[0].Topic == nil || *metadata.Topics[0].Topic != topic ||
		metadata.Topics[0].ErrorCode != 0 || metadata.Topics[0].IsInternal ||
		len(metadata.Topics[0].Partitions) == 0 {
		return errors.New("preflight policy event workers: topic unavailable")
	}
	seen := make(map[int32]struct{}, len(metadata.Topics[0].Partitions))
	for _, partition := range metadata.Topics[0].Partitions {
		if partition.ErrorCode != 0 || partition.Leader < 0 {
			return errors.New("preflight policy event workers: partition unavailable")
		}
		if _, duplicate := seen[partition.Partition]; duplicate {
			return errors.New("preflight policy event workers: duplicate partition")
		}
		seen[partition.Partition] = struct{}{}
	}
	return nil
}

func requireInactiveGroup(ctx context.Context, client requestClient, group string) error {
	for {
		err := describeInactiveGroup(ctx, client, group)
		if !errors.Is(err, errCoordinatorUnavailable) {
			return err
		}
		select {
		case <-ctx.Done():
			return errCoordinatorUnavailable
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
		return errors.New("preflight policy event workers: group is not inactive")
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
		return errors.New("preflight policy event workers: group is not inactive")
	}
	return nil
}

func newWorker(client consumerClient, projectPolicy ProjectPolicy, logger *slog.Logger) *Worker {
	assigned := &atomic.Bool{}
	assigned.Store(true)
	return &Worker{
		client:        client,
		projectPolicy: projectPolicy,
		logger:        logger,
		assigned:      assigned,
		eventType:     "registered",
		retryInitial:  time.Millisecond,
	}
}

// Check verifies broker reachability and waits for a stable group assignment.
func (worker *Worker) Check(ctx context.Context) error {
	if worker == nil || worker.client == nil {
		return errors.New("check policy event worker: connect is required")
	}
	if err := worker.client.Ping(ctx); err != nil {
		worker.logger.ErrorContext(
			ctx,
			"policy event worker readiness failed",
			slog.String("event_type", worker.eventType),
			slog.String("reason", "kafka_unavailable"),
		)
		return errors.New("check policy event worker: Kafka unavailable")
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
				slog.String("event_type", worker.eventType),
				slog.String("reason", "group_assignment_unavailable"),
			)
			return errors.New("check policy event worker: group assignment unavailable")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Run polls and processes records until cancellation. It commits each record only after it is
// projected or skipped as permanently malformed. A failed projection or commit is retried up to three
// times with backoff and then skipped, so the process keeps running. A detected log truncation logs one fixed
// warning and polling continues.
func (worker *Worker) Run(ctx context.Context) error {
	if worker == nil || worker.client == nil {
		return errors.New("run policy event worker: connect is required")
	}
	for ctx.Err() == nil {
		pollCtx, cancel := context.WithTimeout(ctx, pollTimeout)
		result := worker.client.Poll(pollCtx, maxRecords)
		cancel()
		if ctx.Err() != nil {
			worker.client.AllowRebalance()
			return nil
		}
		for _, fetchErr := range result.errors {
			var dataLoss *kgo.ErrDataLoss
			switch {
			case errors.Is(fetchErr, context.DeadlineExceeded),
				errors.Is(fetchErr, context.Canceled):
			case errors.As(fetchErr, &dataLoss):
				// franz-go already resumes where the log diverged; the truncated records cannot
				// be recovered from Kafka, so the worker keeps running and reports it once.
				worker.logger.WarnContext(ctx, "kafka data loss detected")
			default:
				worker.logger.ErrorContext(ctx, "policy event fetch failed")
			}
		}
		for _, record := range result.records {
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
func (worker *Worker) process(ctx context.Context, record *kgo.Record) error {
	event, decodeErr := decode(record.Value)
	handled := false
	for retry := 1; ; retry++ {
		if !worker.assigned.Load() {
			return errAssignmentLost
		}
		if worker.attempt(ctx, record, event, decodeErr, &handled) {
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

// attempt projects the record once, unless an earlier attempt already did, and commits it. It
// reports whether the record is committed.
func (worker *Worker) attempt(
	ctx context.Context,
	record *kgo.Record,
	event application.PolicyEvent,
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
		if err := worker.projectPolicy(recordCtx, event); err != nil {
			// Only shutdown cancels a record; a dependency deadline is a handling failure.
			if ctx.Err() != nil {
				finish(recordCtx, "cancelled", err)
				return false
			}
			finish(recordCtx, "error", err)
			worker.logger.ErrorContext(recordCtx, "policy event projection failed")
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
			worker.commitFailure(recordCtx, worker.eventType)
		} else {
			worker.logger.ErrorContext(recordCtx, "policy event offset commit failed")
		}
		finish(recordCtx, "error", err)
		return false
	}
	finish(recordCtx, outcome, decodeErr)
	return true
}

func (worker *Worker) start(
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
	return worker.observe(recordCtx, worker.eventType)
}

// cancelled records a shutdown that interrupted the wait before the next attempt.
func (worker *Worker) cancelled(ctx context.Context, record *kgo.Record) {
	recordCtx, finish := worker.start(ctx, record)
	finish(recordCtx, "cancelled", ctx.Err())
}

// skip commits a record whose handling failed on every retry, so the next record can be handled.
// The skipped policy is repaired from Policy, the system of record.
func (worker *Worker) skip(ctx context.Context, record *kgo.Record) {
	recordCtx, finish := worker.start(ctx, record)
	worker.logger.ErrorContext(recordCtx, "policy event skipped after retries")
	if err := worker.client.CommitRecords(recordCtx, record); err != nil && ctx.Err() == nil {
		if worker.commitFailure != nil {
			worker.commitFailure(recordCtx, worker.eventType)
		} else {
			worker.logger.ErrorContext(recordCtx, "policy event offset commit failed")
		}
	}
	finish(recordCtx, "exhausted", errRetriesExhausted)
}

// retryDelay is the wait before a retry: 1, 2 and 4 times the initial delay.
func retryDelay(initial time.Duration, retry int) time.Duration {
	return initial << (retry - 1)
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

// Shutdown releases rebalances and closes the client. Every handled record is already committed,
// so it commits nothing.
func (worker *Worker) Shutdown(ctx context.Context) error {
	if worker == nil || worker.client == nil {
		return nil
	}
	worker.client.AllowRebalance()
	closed := make(chan struct{})
	go func() {
		worker.client.CloseAllowingRebalance()
		close(closed)
	}()
	select {
	case <-closed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type envelope struct {
	Policy *policy `json:"policy"`
}

type policy struct {
	Number       string          `json:"number"`
	From         json.RawMessage `json:"from"`
	To           json.RawMessage `json:"to"`
	PolicyHolder string          `json:"policyHolder"`
}

func decode(value []byte) (application.PolicyEvent, error) {
	var input envelope
	if err := json.Unmarshal(value, &input); err != nil || input.Policy == nil ||
		input.Policy.Number == "" {
		return application.PolicyEvent{}, errors.New(
			"decode policy event: invalid envelope",
		)
	}
	from, err := parseDate(input.Policy.From)
	if err != nil {
		return application.PolicyEvent{}, err
	}
	to, err := parseDate(input.Policy.To)
	if err != nil {
		return application.PolicyEvent{}, err
	}
	return application.PolicyEvent{
		Number: input.Policy.Number, From: from, To: to,
		PolicyHolder: input.Policy.PolicyHolder,
	}, nil
}

func parseDate(value json.RawMessage) (*domain.Date, error) {
	trimmed := bytes.TrimSpace(value)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var text string
	if trimmed[0] == '"' {
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return nil, errors.New("decode policy event: invalid date")
		}
	} else {
		var components []int
		if err := json.Unmarshal(
			trimmed,
			&components,
		); err != nil || len(components) != 3 ||
			components[0] < 1 ||
			components[0] > 9999 {
			return nil, errors.New("decode policy event: invalid date")
		}
		text = fmt.Sprintf("%04d-%02d-%02d", components[0], components[1], components[2])
	}
	date, err := domain.ParseDate(text)
	if err != nil {
		return nil, errors.New("decode policy event: invalid date")
	}
	return &date, nil
}
