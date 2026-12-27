package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/document-service/internal/config"
)

type fakeReaderPool struct {
	connection readerConnection
	err        error
}

func (pool fakeReaderPool) Acquire(context.Context) (readerConnection, error) {
	return pool.connection, pool.err
}

type fakeReaderConnection struct {
	rows     pgx.Rows
	queryErr error
	row      pgx.Row
	args     []any
	released bool
}

func (connection *fakeReaderConnection) QueryRow(
	_ context.Context,
	_ string,
	args ...any,
) pgx.Row {
	connection.args = args
	return connection.row
}

type fakeRow struct {
	recorded bool
	err      error
}

func (row fakeRow) Scan(destinations ...any) error {
	if row.err != nil {
		return row.err
	}
	*destinations[0].(*bool) = row.recorded
	return nil
}

func (connection *fakeReaderConnection) Query(
	context.Context,
	string,
	...any,
) (pgx.Rows, error) {
	return connection.rows, connection.queryErr
}

func (connection *fakeReaderConnection) Release() { connection.released = true }

type fakeRows struct {
	rows    [][]any
	index   int
	scans   int
	scanErr error
	err     error
}

func (rows *fakeRows) Close()                                       {}
func (rows *fakeRows) Err() error                                   { return rows.err }
func (rows *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (rows *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (rows *fakeRows) Values() ([]any, error)                       { return nil, nil }
func (rows *fakeRows) RawValues() [][]byte                          { return nil }
func (rows *fakeRows) Conn() *pgx.Conn                              { return nil }
func (rows *fakeRows) TypeMap() *pgtype.Map                         { return nil }
func (rows *fakeRows) Next() bool {
	if rows.index >= len(rows.rows) {
		return false
	}
	rows.index++
	return true
}

func (rows *fakeRows) Scan(dest ...any) error {
	rows.scans++
	if rows.scanErr != nil {
		return rows.scanErr
	}
	values := rows.rows[rows.index-1]
	*dest[0].(*string) = values[0].(string)
	*dest[1].(*[]byte) = values[1].([]byte)
	*dest[2].(*int) = values[2].(int)
	*dest[3].(*bool) = values[3].(bool)
	return nil
}

func TestPoolAndReader_RejectInvalidDependencies(t *testing.T) {
	// when / then
	if _, err := OpenPool(context.Background(), config.Database{}); err == nil {
		t.Fatal("invalid pool settings accepted")
	}
	if err := CheckReadAccess(context.Background(), nil); err == nil {
		t.Fatal("missing readiness pool accepted")
	}

	// given
	tests := []struct {
		acquire         time.Duration
		query           time.Duration
		documentMaximum int
		responseMaximum int
	}{
		{time.Second, time.Second, 1, 2},
		{0, time.Second, 1, 2},
		{time.Second, 0, 1, 2},
		{time.Second, time.Second, 0, 2},
		{time.Second, time.Second, 1, 0},
	}
	for _, test := range tests {
		// when
		_, err := NewReader(
			nil,
			nil,
			test.acquire,
			test.query,
			test.documentMaximum,
			test.responseMaximum,
		)

		// then
		if err == nil {
			t.Fatal("invalid reader settings accepted")
		}
	}
}

func TestReaderErrorClassification_PreservesSafeCauses(t *testing.T) {
	// given
	cause := errors.New("private-password")

	// when
	failure := classifyContext("read", context.Background(), cause)

	// then
	if !errors.Is(failure, application.ErrUnavailable) || !errors.Is(failure, cause) ||
		strings.Contains(failure.Error(), "private-password") {
		t.Fatalf("failure = %v", failure)
	}

	// given
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	// when / then
	if failure = classifyContext(
		"read",
		cancelled,
		cause,
	); !errors.Is(
		failure,
		context.Canceled,
	) {
		t.Fatalf("cancelled failure = %v", failure)
	}

	// when / then
	if !errors.Is(
		classifyContext("read", context.Background(), context.DeadlineExceeded),
		context.DeadlineExceeded,
	) {
		t.Fatal("deadline cause not preserved")
	}
}

func TestReader_FindByPolicyNumber_MapsRowsAndFailures(t *testing.T) {
	// given
	rows := &fakeRows{rows: [][]any{{"SYN-362", []byte("pdf"), 3, false}}}
	connection := &fakeReaderConnection{rows: rows}
	reader, err := newReader(
		fakeReaderPool{connection: connection},
		time.Second,
		time.Second,
		8,
		16,
	)
	if err != nil {
		t.Fatal(err)
	}

	// when
	documents, err := reader.FindByPolicyNumber(context.Background(), "SYN-362")

	// then
	if err != nil || len(documents) != 1 || string(documents[0].Bytes) != "pdf" ||
		!connection.released {
		t.Fatalf("documents = (%v, %v), released = %t", documents, err, connection.released)
	}

	// given
	tests := []struct {
		name string
		pool readerPool
	}{
		{"acquire", fakeReaderPool{err: errors.New("private")}},
		{
			"query",
			fakeReaderPool{
				connection: &fakeReaderConnection{queryErr: errors.New("private")},
			},
		},
		{
			"scan",
			fakeReaderPool{
				connection: &fakeReaderConnection{
					rows: &fakeRows{
						rows:    [][]any{{}},
						scanErr: errors.New("private"),
					},
				},
			},
		},
		{
			"iterate",
			fakeReaderPool{
				connection: &fakeReaderConnection{
					rows: &fakeRows{err: errors.New("private")},
				},
			},
		},
		{
			"oversize",
			fakeReaderPool{
				connection: &fakeReaderConnection{
					rows: &fakeRows{
						rows: [][]any{{"SYN-362", []byte(nil), 9, false}},
					},
				},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			reader, err := newReader(test.pool, time.Second, time.Second, 8, 16)
			if err != nil {
				t.Fatal(err)
			}

			// when
			_, err = reader.FindByPolicyNumber(
				context.Background(),
				"SYN-362",
			)

			// then
			if err == nil {
				t.Fatal("reader failure accepted")
			}
		})
	}
}

func TestReader_HasObjectKey_ReportsRecordedKeyAndFailures(t *testing.T) {
	failure := errors.New("synthetic private failure")
	tests := []struct {
		name         string
		pool         fakeReaderPool
		wantRecorded bool
		wantError    error
	}{
		{
			name: "recorded key",
			pool: fakeReaderPool{
				connection: &fakeReaderConnection{row: fakeRow{recorded: true}},
			},
			wantRecorded: true,
		},
		{
			name: "no recorded key",
			pool: fakeReaderPool{connection: &fakeReaderConnection{row: fakeRow{}}},
		},
		{
			name: "query failure",
			pool: fakeReaderPool{
				connection: &fakeReaderConnection{row: fakeRow{err: failure}},
			},
			wantError: application.ErrUnavailable,
		},
		{
			name:      "acquire failure",
			pool:      fakeReaderPool{err: failure},
			wantError: application.ErrUnavailable,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// given
			reader, err := newReader(test.pool, time.Second, time.Second, 8, 16)
			if err != nil {
				t.Fatal(err)
			}

			// when
			recorded, err := reader.HasObjectKey(
				context.Background(),
				"SYN-363",
				"2026/02/SYN-363.pdf",
			)

			// then
			if recorded != test.wantRecorded || !errors.Is(err, test.wantError) ||
				(test.wantError == nil && err != nil) {
				t.Fatalf("HasObjectKey() = (%t, %v), want (%t, %v)",
					recorded, err, test.wantRecorded, test.wantError)
			}
			if connection, ok := test.pool.connection.(*fakeReaderConnection); ok {
				if !connection.released {
					t.Fatal("connection was not released")
				}
				if len(connection.args) != 2 || connection.args[0] != "SYN-363" ||
					string(
						connection.args[1].([]byte),
					) != "2026/02/SYN-363.pdf" {
					t.Fatalf("query arguments = %v", connection.args)
				}
			}
		})
	}
}

func TestReader_FindByPolicyNumber_StopsAtAggregateStoredByteLimit(t *testing.T) {
	// given
	rows := &fakeRows{rows: [][]any{
		{"SYN-362", []byte("12345"), 5, false},
		{"SYN-362", []byte("67890"), 5, false},
		{"SYN-362", []byte("later"), 5, false},
	}}
	reader, err := newReader(
		fakeReaderPool{connection: &fakeReaderConnection{rows: rows}},
		time.Second,
		time.Second,
		8,
		8,
	)
	if err != nil {
		t.Fatal(err)
	}

	// when
	_, err = reader.FindByPolicyNumber(context.Background(), "SYN-362")

	// then
	if !errors.Is(err, application.ErrResponseLimit) {
		t.Fatalf("error = %v", err)
	}
	if rows.scans != 2 {
		t.Fatalf("scanned rows = %d, want 2", rows.scans)
	}
}
