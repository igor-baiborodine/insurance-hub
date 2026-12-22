// Package kafka consumes the legacy policy event envelopes.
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
	"sync/atomic"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/propagation"

	"github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/policy-search-service/internal/domain"
)

const (
	pollTimeout         = 100 * time.Millisecond
	maxRecords          = 500
	assignmentStability = 250 * time.Millisecond
)

var (
	// ErrPolicyEventHeld reports a record that cannot safely advance Kafka progress.
	ErrPolicyEventHeld = errors.New("policy search event held")
	// ErrPolicyEventCommitUncertain reports that a projected record could not be acknowledged.
	ErrPolicyEventCommitUncertain = errors.New("policy search event commit uncertain")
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

type projection interface {
	ProjectPolicy(context.Context, application.PolicyEvent) error
}

type pollResult struct {
	records []*kgo.Record
	errors  []error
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
	projection    projection
	logger        *slog.Logger
	assigned      *atomic.Bool
	eventType     string
	propagator    propagation.TextMapPropagator
	observe       func(context.Context, string) (context.Context, func(context.Context, string, error))
	commitFailure func(context.Context, string)
}

// NewWorker creates one independently owned topic consumer.
func NewWorker(settings Settings, projection projection, logger *slog.Logger) (*Worker, error) {
	if len(settings.Brokers) == 0 || settings.Group == "" || settings.Topic == "" ||
		settings.ClientID == "" || settings.EventType == "" || projection == nil || logger == nil {
		return nil, errors.New("configure policy event worker: incomplete settings")
	}
	if len(bytes.TrimSpace(settings.CACert)) == 0 {
		return nil, errors.New("configure policy event worker: empty CA certificate")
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
	roots, err := x509.SystemCertPool()
	if err != nil {
		return nil, errors.New("configure policy event worker: load system roots")
	}
	if !roots.AppendCertsFromPEM(settings.CACert) {
		return nil, errors.New(
			"configure policy event worker: invalid CA certificate",
		)
	}
	options = append(options, kgo.DialTLSConfig(&tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
	}))
	consumer, err := kgo.NewClient(options...)
	if err != nil {
		return nil, errors.New("configure policy event worker: create Kafka client")
	}
	return &Worker{
		client: franzClient{client: consumer}, projection: projection,
		logger: logger, assigned: assigned,
		eventType: settings.EventType, propagator: settings.Propagator,
		observe: settings.Observe, commitFailure: settings.CommitFailure,
	}, nil
}

func newWorker(client consumerClient, projection projection, logger *slog.Logger) *Worker {
	assigned := &atomic.Bool{}
	assigned.Store(true)
	return &Worker{
		client: client, projection: projection, logger: logger, assigned: assigned,
		eventType: "registered",
	}
}

// Check verifies broker reachability and waits for a stable group assignment.
func (worker *Worker) Check(ctx context.Context) error {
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
// projected or skipped as permanently malformed. A projection failure holds the worker without a
// commit, so the record is redelivered after a restart. A detected log truncation logs one fixed
// warning and polling continues.
func (worker *Worker) Run(ctx context.Context) error {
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
			if err := worker.handle(ctx, record); err != nil {
				worker.client.AllowRebalance()
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
		}
		worker.client.AllowRebalance()
	}
	return nil
}

func (worker *Worker) handle(ctx context.Context, record *kgo.Record) error {
	recordCtx := ctx
	if worker.propagator != nil {
		recordCtx = worker.propagator.Extract(ctx, kafkaHeaderCarrier(record.Headers))
	}
	finish := func(context.Context, string, error) {}
	if worker.observe != nil {
		recordCtx, finish = worker.observe(recordCtx, worker.eventType)
	}
	outcome := "success"
	event, err := decode(record.Value)
	if err != nil {
		outcome = "malformed"
		worker.logger.WarnContext(recordCtx, "malformed policy event skipped")
	} else if err := worker.projection.ProjectPolicy(recordCtx, event); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			finish(recordCtx, "cancelled", err)
			return ErrPolicyEventHeld
		}
		finish(recordCtx, "error", err)
		worker.logger.ErrorContext(recordCtx, "policy event projection failed")
		return ErrPolicyEventHeld
	}
	if err := worker.client.CommitRecords(recordCtx, record); err != nil {
		if ctx.Err() != nil {
			finish(recordCtx, "cancelled", ctx.Err())
			return ErrPolicyEventCommitUncertain
		}
		if worker.commitFailure != nil {
			worker.commitFailure(recordCtx, worker.eventType)
		} else {
			worker.logger.ErrorContext(recordCtx, "policy event offset commit failed")
		}
		finish(recordCtx, "error", err)
		return ErrPolicyEventCommitUncertain
	}
	finish(recordCtx, outcome, err)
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

// Shutdown releases rebalances and closes the client. Every handled record is already committed,
// so it commits nothing.
func (worker *Worker) Shutdown(ctx context.Context) error {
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
