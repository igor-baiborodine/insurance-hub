package administration

import (
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

func TestMigrate_RefusesBeforeCreatingHistory(t *testing.T) {
	for _, test := range []struct {
		name    string
		answers map[string][]driver.Value
		want    string
	}{
		{
			name:    "rejected target",
			answers: map[string][]driver.Value{inspectPlatformQuery: {false}},
			want:    "connected role differs from enrollment",
		},
		{
			name: "installed schema without history",
			answers: map[string][]driver.Value{
				inspectPlatformQuery:       {true},
				inspectPlatformMarkerQuery: {true},
				inspectSchemaObjectsQuery:  {true, false},
			},
			want: "installed Pricing schema has no migration history",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			// given
			var locks, unlocks int
			connection := &transactionTestConnection{
				exec: func(string) error { return errors.New("unexpected migration write") },
				query: func(query string) ([]driver.Value, error) {
					switch query {
					case "SELECT pg_try_advisory_lock($1)":
						locks++
						return []driver.Value{true}, nil
					case "SELECT pg_advisory_unlock($1)":
						unlocks++
						return []driver.Value{true}, nil
					}
					if values, ok := test.answers[query]; ok {
						return values, nil
					}
					return nil, errors.New("unexpected migration query")
				},
			}
			db := openTransactionTestDB(t, connection)

			// when
			err := Migrate(t.Context(), db, Target{SeedAllowed: new(bool)})

			// then the run is refused under the session lock, before Goose creates its history
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected %q refusal, got %v", test.want, err)
			}
			if len(connection.executed) != 0 || connection.begins != 0 {
				t.Fatalf(
					"refused migration executed %d statements in %d transactions",
					len(connection.executed),
					connection.begins,
				)
			}
			if locks != 1 || unlocks != 1 {
				t.Fatalf("session lock = %d locks, %d unlocks", locks, unlocks)
			}
		})
	}
}
