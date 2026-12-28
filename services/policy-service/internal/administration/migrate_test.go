package administration

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
)

func TestIsOnlyAlreadyApplied_AcceptsOnlyAlreadyAppliedCauses(t *testing.T) {
	other := errors.New("synthetic failure")
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "already applied", err: goose.ErrAlreadyApplied, want: true},
		{
			name: "wrapped already applied",
			err:  fmt.Errorf("apply: %w", goose.ErrAlreadyApplied),
			want: true,
		},
		{
			name: "joined already applied",
			err:  errors.Join(goose.ErrAlreadyApplied, goose.ErrAlreadyApplied),
			want: true,
		},
		{
			name: "joined with another failure",
			err:  errors.Join(goose.ErrAlreadyApplied, other),
			want: false,
		},
		{name: "another failure", err: other, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := isOnlyAlreadyApplied(test.err); got != test.want {
				t.Fatalf(
					"isOnlyAlreadyApplied(%v) = %t, want %t",
					test.err,
					got,
					test.want,
				)
			}
		})
	}
}

func TestMigrate_RefusesRejectedTargetBeforeCreatingHistory(t *testing.T) {
	// given
	connection := &migrationTestConnection{answers: map[string]driver.Value{
		"SELECT pg_try_advisory_lock($1)": true,
		"SELECT pg_advisory_unlock($1)":   true,
		inspectPlatformQuery:              false,
	}}
	db := sql.OpenDB(migrationTestConnector{connection: connection})
	t.Cleanup(func() { _ = db.Close() })

	// when
	err := Migrate(t.Context(), db, Target{})

	// then the run is refused under the session lock, before Goose creates its history
	if err == nil || !strings.Contains(err.Error(), "differ from enrollment") {
		t.Fatalf("expected target refusal, got %v", err)
	}
	if connection.writes != 0 || connection.begins != 0 {
		t.Fatalf(
			"refused migration ran %d writes in %d transactions",
			connection.writes, connection.begins,
		)
	}
	if connection.queries["SELECT pg_try_advisory_lock($1)"] != 1 ||
		connection.queries["SELECT pg_advisory_unlock($1)"] != 1 {
		t.Fatalf("session lock queries = %v", connection.queries)
	}
}

type migrationTestConnector struct{ connection *migrationTestConnection }

func (c migrationTestConnector) Connect(context.Context) (driver.Conn, error) {
	return c.connection, nil
}

func (migrationTestConnector) Driver() driver.Driver { return migrationTestDriver{} }

type migrationTestDriver struct{}

func (migrationTestDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("connector required")
}

// migrationTestConnection answers single-value queries by text and fails every write.
type migrationTestConnection struct {
	answers map[string]driver.Value
	queries map[string]int
	writes  int
	begins  int
}

func (*migrationTestConnection) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected statement preparation")
}

func (*migrationTestConnection) Close() error { return nil }

func (c *migrationTestConnection) Begin() (driver.Tx, error) {
	c.begins++
	return nil, errors.New("unexpected transaction")
}

func (c *migrationTestConnection) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	c.begins++
	return nil, errors.New("unexpected transaction")
}

func (c *migrationTestConnection) QueryContext(
	_ context.Context,
	query string,
	_ []driver.NamedValue,
) (driver.Rows, error) {
	if c.queries == nil {
		c.queries = map[string]int{}
	}
	c.queries[query]++
	value, ok := c.answers[query]
	if !ok {
		return nil, errors.New("unexpected migration query")
	}
	return &migrationTestRow{value: value}, nil
}

func (c *migrationTestConnection) ExecContext(
	context.Context,
	string,
	[]driver.NamedValue,
) (driver.Result, error) {
	c.writes++
	return nil, errors.New("unexpected migration write")
}

type migrationTestRow struct {
	value driver.Value
	sent  bool
}

func (*migrationTestRow) Columns() []string { return []string{"value"} }
func (*migrationTestRow) Close() error      { return nil }

func (row *migrationTestRow) Next(values []driver.Value) error {
	if row.sent {
		return io.EOF
	}
	row.sent = true
	values[0] = row.value
	return nil
}
