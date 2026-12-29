// Package objectstore owns bounded MinIO access to the payments-import bucket.
package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/config"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/domain"
)

type minioClient interface {
	GetObject(context.Context, string, string, minio.GetObjectOptions) (*minio.Object, error)
	ListObjects(context.Context, string, minio.ListObjectsOptions) <-chan minio.ObjectInfo
	PutObject(
		context.Context,
		string,
		string,
		io.Reader,
		int64,
		minio.PutObjectOptions,
	) (minio.UploadInfo, error)
	StatObject(
		context.Context,
		string,
		string,
		minio.StatObjectOptions,
	) (minio.ObjectInfo, error)
	RemoveObject(context.Context, string, string, minio.RemoveObjectOptions) error
}

type versionDelete func(context.Context, string, string) error

// CallObserver starts one observed MinIO operation; the returned function records its outcome.
type CallObserver interface {
	Start(
		ctx context.Context,
		dependency string,
		operation string,
	) (context.Context, func(context.Context, string))
}

// Reader reads and reconciles statements in the fixed payments-import bucket.
type Reader struct {
	client                minioClient
	transport             *http.Transport
	bucket                string
	maximumStatementBytes int
	fetchTimeout          time.Duration
	deleteAccepted        versionDelete
	calls                 CallObserver
}

// NewReader constructs the verified bounded object-store adapter. Calls is optional; without it
// the reader records no telemetry.
func NewReader(settings config.ObjectStore, calls CallObserver) (*Reader, error) {
	if settings.Endpoint == nil || settings.Bucket == "" || settings.FetchTimeout <= 0 ||
		settings.MaximumStatementBytes <= 0 {
		return nil, errors.New(
			"create object reader: configuration and limits are required",
		)
	}
	rootCAs, err := x509.SystemCertPool()
	if err != nil {
		return nil, errors.New("create object reader: load system trust")
	}
	if settings.Endpoint.Scheme == "https" {
		certificate, readErr := os.ReadFile(settings.CAFile)
		if readErr != nil || !rootCAs.AppendCertsFromPEM(certificate) {
			return nil, errors.New("create object reader: load configured trust")
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: rootCAs}
	transport.DialContext = (&net.Dialer{Timeout: settings.FetchTimeout}).DialContext
	client, err := minio.New(settings.Endpoint.Host, &minio.Options{
		Creds: credentials.NewStaticV4(
			settings.AccessKey.Value(),
			settings.SecretKey.Value(),
			"",
		),
		Secure:       settings.Endpoint.Scheme == "https",
		Transport:    transport,
		BucketLookup: minio.BucketLookupPath,
		MaxRetries:   1,
	})
	if err != nil {
		transport.CloseIdleConnections()
		return nil, errors.New("create object reader: initialize client")
	}
	reader := &Reader{
		client: client, transport: transport, bucket: settings.Bucket,
		maximumStatementBytes: settings.MaximumStatementBytes,
		fetchTimeout:          settings.FetchTimeout,
		calls:                 calls,
	}
	reader.deleteAccepted = newVersionDelete(
		settings.Bucket,
		client,
		settings.FetchTimeout,
	)
	return reader, nil
}

// Close releases retained idle connections without owning remote resources.
func (reader *Reader) Close() {
	if reader != nil && reader.transport != nil {
		reader.transport.CloseIdleConnections()
	}
}

// Check verifies the required read boundary for service readiness.
func (reader *Reader) Check(ctx context.Context) error { return reader.CheckReadAccess(ctx) }

// CheckReadAccess performs a bounded non-mutating list against the payments-import bucket.
func (reader *Reader) CheckReadAccess(ctx context.Context) error {
	if reader == nil || reader.client == nil {
		return errors.New("check object-store read access: reader is required")
	}
	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	items := reader.client.ListObjects(
		probeCtx,
		reader.bucket,
		minio.ListObjectsOptions{MaxKeys: 1},
	)
	select {
	case item, ok := <-items:
		if !ok {
			return nil
		}
		if item.Err != nil {
			return errors.New("check object-store read access: unavailable")
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DiscoverStatements lists eligible source identities through the supplied UTC business date.
func (reader *Reader) DiscoverStatements(
	ctx context.Context,
	businessDate time.Time,
) (result []string, resultErr error) {
	if reader == nil || reader.client == nil {
		return nil, application.ErrStatementUnavailable
	}
	ctx, finish := reader.observe(ctx, "list_statements")
	defer func() { finish(ctx, callOutcome(resultErr)) }()
	deadline := time.Date(
		businessDate.UTC().Year(),
		businessDate.UTC().Month(),
		businessDate.UTC().Day(),
		0,
		0,
		0,
		0,
		time.UTC,
	)
	listCtx, cancel := context.WithTimeout(ctx, reader.fetchTimeout)
	defer cancel()
	dates := make(map[string]time.Time)
	for item := range reader.client.ListObjects(
		listCtx,
		reader.bucket,
		minio.ListObjectsOptions{Recursive: true},
	) {
		if item.Err != nil {
			if err := listCtx.Err(); err != nil {
				return nil, err
			}
			return nil, application.ErrStatementUnavailable
		}
		if strings.HasPrefix(item.Key, "_processed_") {
			continue
		}
		sourceName := item.Key
		date, valid := domain.StatementSourceDate(sourceName)
		if !valid || date.After(deadline) {
			continue
		}
		dates[sourceName] = date
	}
	if err := listCtx.Err(); err != nil {
		return nil, err
	}
	sources := make([]string, 0, len(dates))
	for sourceName := range dates {
		sources = append(sources, sourceName)
	}
	sort.Slice(sources, func(left, right int) bool {
		leftDate := dates[sources[left]]
		rightDate := dates[sources[right]]
		if leftDate.Equal(rightDate) {
			return sources[left] < sources[right]
		}
		return leftDate.Before(rightDate)
	})
	return sources, nil
}

// ReadStatement captures and hashes one bounded source object without retrying the payload read,
// then decodes it after the observed call.
func (reader *Reader) ReadStatement(
	ctx context.Context,
	key string,
) (domain.BankStatement, error) {
	if reader == nil || reader.client == nil || !domain.ValidStatementSourceName(key) {
		return domain.BankStatement{}, application.ErrStatementUnavailable
	}
	ctx, finish := reader.observe(ctx, "read_statement")
	snapshot, err := reader.readObject(ctx, key, key)
	finish(ctx, callOutcome(err))
	if err != nil {
		return domain.BankStatement{}, err
	}
	return decodeStatement(snapshot)
}

// ReadProcessedStatement reads and decodes accepted bytes only for durable-receipt recovery.
func (reader *Reader) ReadProcessedStatement(
	ctx context.Context,
	sourceName string,
) (domain.BankStatement, error) {
	if reader == nil || reader.client == nil ||
		!domain.ValidStatementSourceName(sourceName) {
		return domain.BankStatement{}, application.ErrStatementUnavailable
	}
	ctx, finish := reader.observe(ctx, "read_processed_statement")
	snapshot, err := reader.readObject(ctx, processedName(sourceName), sourceName)
	finish(ctx, callOutcome(err))
	if err != nil {
		return domain.BankStatement{}, err
	}
	return decodeStatement(snapshot)
}

// decodeStatement reads the bank's headered RFC 4180 file. The third, fourth and fifth columns of
// each row hold the effective date, account number and amount; the domain validates their values.
func decodeStatement(snapshot domain.StatementSnapshot) (domain.BankStatement, error) {
	records := csv.NewReader(bytes.NewReader(snapshot.Content))
	header, err := records.Read()
	if err != nil || len(header) < 5 {
		return domain.BankStatement{}, domain.ErrStatementInvalid
	}
	rows := make([]domain.StatementRow, 0)
	for {
		record, err := records.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(record) < 5 {
			return domain.BankStatement{}, domain.ErrStatementInvalid
		}
		rows = append(rows, domain.StatementRow{
			EffectiveDate: record[2],
			AccountNumber: record[3],
			Amount:        record[4],
		})
	}
	return domain.NewBankStatement(snapshot, rows)
}

func (reader *Reader) readObject(
	ctx context.Context,
	key string,
	sourceName string,
) (domain.StatementSnapshot, error) {
	snapshot, _, err := reader.readObjectWithVersion(ctx, key)
	if err != nil {
		return domain.StatementSnapshot{}, err
	}
	snapshot.SourceName = sourceName
	return snapshot, nil
}

// ArchiveStatement creates or verifies accepted bytes, then conditionally removes their source.
func (reader *Reader) ArchiveStatement(
	ctx context.Context,
	snapshot domain.StatementSnapshot,
) (resultErr error) {
	if reader == nil || reader.client == nil || reader.deleteAccepted == nil ||
		!validSnapshot(snapshot) {
		return domain.ErrStatementInvalid
	}
	ctx, finish := reader.observe(ctx, "archive_statement")
	defer func() { finish(ctx, callOutcome(resultErr)) }()
	if err := reader.ensureProcessed(ctx, snapshot); err != nil {
		return err
	}
	return reader.removeSource(ctx, snapshot)
}

func (reader *Reader) observe(
	ctx context.Context,
	operation string,
) (context.Context, func(context.Context, string)) {
	if reader.calls == nil {
		return ctx, func(context.Context, string) {}
	}
	return reader.calls.Start(ctx, "object_store", operation)
}

// callOutcome reports the MinIO outcome of one operation. An answer decided from the stored
// objects, such as a missing, oversized or changed statement, is a successful call.
func callOutcome(err error) string {
	switch {
	case err == nil, errors.Is(err, application.ErrStatementNotFound),
		errors.Is(err, application.ErrStatementLimit),
		errors.Is(err, application.ErrStatementConflict):
		return "success"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	default:
		return "error"
	}
}

func (reader *Reader) ensureProcessed(
	ctx context.Context,
	snapshot domain.StatementSnapshot,
) error {
	key := processedName(snapshot.SourceName)
	processed, err := reader.readObject(ctx, key, snapshot.SourceName)
	if err == nil {
		return matchingDigest(processed, snapshot.SHA256)
	}
	if !errors.Is(err, application.ErrStatementNotFound) {
		return err
	}
	options := minio.PutObjectOptions{ContentType: "text/csv", SendContentMd5: true}
	options.SetMatchETagExcept("*")
	putCtx, cancel := context.WithTimeout(ctx, reader.fetchTimeout)
	_, putErr := reader.client.PutObject(
		putCtx,
		reader.bucket,
		key,
		bytes.NewReader(snapshot.Content),
		int64(len(snapshot.Content)),
		options,
	)
	cancel()
	processed, readErr := reader.readObject(ctx, key, snapshot.SourceName)
	if readErr == nil {
		return matchingDigest(processed, snapshot.SHA256)
	}
	if putErr != nil {
		return application.ErrStatementUnavailable
	}
	return readErr
}

func (reader *Reader) removeSource(
	ctx context.Context,
	snapshot domain.StatementSnapshot,
) error {
	current, versionID, err := reader.readObjectWithVersion(ctx, snapshot.SourceName)
	if errors.Is(err, application.ErrStatementNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := matchingDigest(current, snapshot.SHA256); err != nil {
		return err
	}
	if versionID == "" || versionID == "null" {
		return application.ErrStatementUnavailable
	}
	deleteErr := reader.deleteAccepted(ctx, snapshot.SourceName, versionID)
	after, _, readErr := reader.readObjectWithVersion(ctx, snapshot.SourceName)
	if errors.Is(readErr, application.ErrStatementNotFound) {
		return nil
	}
	if readErr != nil {
		return application.ErrStatementUnavailable
	}
	if after.SHA256 != snapshot.SHA256 {
		return application.ErrStatementConflict
	}
	if deleteErr != nil {
		return deleteErr
	}
	return application.ErrStatementUnavailable
}

func (reader *Reader) readObjectWithVersion(
	ctx context.Context,
	key string,
) (domain.StatementSnapshot, string, error) {
	statCtx, cancel := context.WithTimeout(ctx, reader.fetchTimeout)
	info, err := reader.client.StatObject(
		statCtx,
		reader.bucket,
		key,
		minio.StatObjectOptions{},
	)
	if err != nil {
		readErr := objectReadError(statCtx, err)
		cancel()
		return domain.StatementSnapshot{}, "", readErr
	}
	cancel()
	if info.ETag == "" {
		return domain.StatementSnapshot{}, "", application.ErrStatementUnavailable
	}
	options := minio.GetObjectOptions{}
	if err := options.SetMatchETag(info.ETag); err != nil {
		return domain.StatementSnapshot{}, "", application.ErrStatementUnavailable
	}
	getCtx, cancel := context.WithTimeout(ctx, reader.fetchTimeout)
	defer cancel()
	object, err := reader.client.GetObject(getCtx, reader.bucket, key, options)
	if err != nil {
		return domain.StatementSnapshot{}, "", objectReadError(getCtx, err)
	}
	defer func() { _ = object.Close() }()
	content, err := io.ReadAll(io.LimitReader(
		object,
		int64(reader.maximumStatementBytes)+1,
	))
	if err != nil {
		return domain.StatementSnapshot{}, "", objectReadError(getCtx, err)
	}
	if len(content) > reader.maximumStatementBytes {
		return domain.StatementSnapshot{}, "", application.ErrStatementLimit
	}
	digest := sha256.Sum256(content)
	return domain.StatementSnapshot{
		SourceName: key,
		SHA256:     fmt.Sprintf("%x", digest),
		Content:    content,
	}, info.VersionID, nil
}

func validSnapshot(snapshot domain.StatementSnapshot) bool {
	if !domain.ValidStatementSourceName(snapshot.SourceName) ||
		len(snapshot.SHA256) != 64 || len(snapshot.Content) == 0 {
		return false
	}
	digest := sha256.Sum256(snapshot.Content)
	return fmt.Sprintf("%x", digest) == snapshot.SHA256
}

func matchingDigest(snapshot domain.StatementSnapshot, digest string) error {
	if snapshot.SHA256 != digest {
		return application.ErrStatementConflict
	}
	return nil
}

func processedName(sourceName string) string { return "_processed_" + sourceName }

func objectReadError(ctx context.Context, err error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	response := minio.ToErrorResponse(err)
	if response.Code == "NoSuchKey" || response.Code == "NoSuchObject" {
		return application.ErrStatementNotFound
	}
	return application.ErrStatementUnavailable
}

func newVersionDelete(
	bucket string,
	client minioClient,
	fetchTimeout time.Duration,
) versionDelete {
	return func(ctx context.Context, key string, versionID string) error {
		deleteCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		err := client.RemoveObject(
			deleteCtx,
			bucket,
			key,
			minio.RemoveObjectOptions{VersionID: versionID},
		)
		if contextErr := deleteCtx.Err(); contextErr != nil {
			return contextErr
		}
		if err != nil {
			return application.ErrStatementUnavailable
		}
		return nil
	}
}
