package administration

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

const (
	schemaVersion = 1
	// AppliedStatus is the status reported for the reviewed schema version.
	AppliedStatus = "version=1"
	// The migrator's session lock and the seeder's transaction lock share this key.
	administrationLockID int64 = 190002
	cleanupBudget              = 5 * time.Second
)

//go:embed migrations/*.sql
var migrationSQL embed.FS

// Migrate verifies the protected target and schema under the same session lock Goose uses for
// history setup and version-1 execution, then applies the tariff grants. Replays validate even
// when version 1 is already applied.
func Migrate(ctx context.Context, db *sql.DB, target Target) error {
	source, err := fs.Sub(migrationSQL, "migrations")
	if err != nil {
		return &operationError{"load Pricing migrations failed"}
	}
	sessionLocker, err := lock.NewPostgresSessionLocker(
		lock.WithLockID(administrationLockID), lock.WithLockTimeout(1, 30),
		lock.WithUnlockTimeout(1, 5),
	)
	if err != nil {
		return &operationError{"configure Pricing migration lock failed"}
	}
	provider, err := goose.NewProvider(
		goose.DialectPostgres,
		db,
		source,
		goose.WithDisableGlobalRegistry(true),
		// The administration connection's search_path is pg_catalog, so the history is qualified.
		goose.WithTableName("public.goose_db_version"),
		goose.WithSessionLocker(
			validatingLocker{SessionLocker: sessionLocker, target: target},
		),
	)
	if err != nil {
		return &operationError{"configure Pricing migration failed"}
	}
	if _, err := provider.ApplyVersion(ctx, schemaVersion, true); err != nil &&
		!isOnlyAlreadyApplied(err) {
		var safe *operationError
		if errors.As(err, &safe) {
			return safe
		}
		return databaseError("apply Pricing migration", err)
	}
	return applyGrants(ctx, db, target)
}

// applyGrants also runs on replay, so an interrupted grant phase needs no special repair command.
func applyGrants(ctx context.Context, db *sql.DB, target Target) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return databaseError("begin Pricing grants", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(
		ctx,
		acquireAdministrationLockQuery,
		administrationLockID,
	); err != nil {
		return databaseError("acquire Pricing administration lock", err)
	}
	status, err := inspect(ctx, tx, target)
	if err != nil {
		return err
	}
	if status != AppliedStatus {
		return &operationError{"Pricing migration did not reach version 1"}
	}
	if _, err := tx.ExecContext(ctx, grantTariffAccessQuery); err != nil {
		return databaseError("grant Pricing tariff access", err)
	}
	if err := tx.Commit(); err != nil {
		return databaseError("commit Pricing grants; inspect and retry safely", err)
	}
	return nil
}

func isOnlyAlreadyApplied(err error) bool {
	if !errors.Is(err, goose.ErrAlreadyApplied) {
		return false
	}
	var combined interface{ Unwrap() []error }
	if !errors.As(err, &combined) {
		return true
	}
	causes := combined.Unwrap()
	if len(causes) == 0 {
		return false
	}
	for _, cause := range causes {
		if !isOnlyAlreadyApplied(cause) {
			return false
		}
	}
	return true
}

// validatingLocker checks the target and schema after taking the session lock and before Goose
// creates its history, so a refused run leaves no history or schema behind.
type validatingLocker struct {
	lock.SessionLocker
	target Target
}

func (l validatingLocker) SessionLock(ctx context.Context, conn *sql.Conn) error {
	if err := l.SessionLocker.SessionLock(ctx, conn); err != nil {
		return err
	}
	status, err := inspect(ctx, conn, l.target)
	if err == nil && status == "unmanaged" {
		err = &operationError{"refuse unmanaged Pricing tariff schema"}
	}
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupBudget)
		defer cancel()
		return errors.Join(err, l.SessionLocker.SessionUnlock(cleanup, conn))
	}
	return nil
}

func (l validatingLocker) SessionUnlock(ctx context.Context, conn *sql.Conn) error {
	cleanup, cancel := context.WithTimeout(ctx, cleanupBudget)
	defer cancel()
	return l.SessionLocker.SessionUnlock(cleanup, conn)
}

// operationError carries diagnostics safe to report without PostgreSQL messages or DSNs.
type operationError struct{ message string }

func (e *operationError) Error() string { return e.message }

func databaseError(operation string, err error) error {
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, context.Canceled):
		return &operationError{operation + ": cancelled"}
	case errors.Is(err, context.DeadlineExceeded):
		return &operationError{operation + ": deadline exceeded"}
	case errors.As(err, &pgErr):
		return &operationError{fmt.Sprintf("%s (SQLSTATE %s)", operation, pgErr.Code)}
	default:
		return &operationError{operation + " failed"}
	}
}
