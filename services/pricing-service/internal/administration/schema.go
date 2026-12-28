package administration

import (
	"context"
	"database/sql"
)

// Status verifies the enrolled target and inspects migration history read-only.
func Status(ctx context.Context, db *sql.DB, target Target) (string, error) {
	tx, err := db.BeginTx(
		ctx,
		&sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead},
	)
	if err != nil {
		return "", databaseError("begin read-only Pricing status", err)
	}
	defer func() { _ = tx.Rollback() }()
	return inspect(ctx, tx, target)
}

// queryRower is satisfied by the read-only status transaction, the grant and seed transactions,
// and the connection that holds Goose's session lock.
type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func inspect(ctx context.Context, tx queryRower, target Target) (string, error) {
	if err := inspectPlatform(ctx, tx, target, databaseName, migratorRole); err != nil {
		return "", err
	}
	return inspectSchema(ctx, tx)
}

func inspectPlatform(
	ctx context.Context,
	tx queryRower,
	target Target,
	effectiveRole, loginRole string,
) error {
	var matches bool
	// Check the relation and its owner before evaluating any SQL against the marker itself.
	err := tx.QueryRowContext(ctx, inspectPlatformQuery, effectiveRole, loginRole).
		Scan(&matches)
	if err != nil {
		return databaseError("verify protected Pricing target and role", err)
	}
	if !matches {
		return &operationError{
			"Pricing target marker or connected role differs from enrollment",
		}
	}

	err = tx.QueryRowContext(ctx, inspectPlatformMarkerQuery,
		target.Environment, target.InstanceID, target.ClusterUID, *target.SeedAllowed,
	).Scan(&matches)
	if err != nil {
		return databaseError("read Pricing target marker", err)
	}
	if !matches {
		return &operationError{"Pricing target marker differs from enrollment"}
	}

	return nil
}

func inspectSchema(ctx context.Context, tx queryRower) (string, error) {
	var hasHistory, hasTariffObjects bool
	if err := tx.QueryRowContext(ctx, inspectSchemaObjectsQuery).
		Scan(&hasTariffObjects, &hasHistory); err != nil {
		return "", databaseError("locate Pricing migration history and tariff schema", err)
	}
	if !hasHistory {
		if hasTariffObjects {
			return "", &operationError{
				"installed Pricing schema has no migration history",
			}
		}
		return "uninitialized", nil
	}
	status, err := inspectHistory(ctx, tx, hasTariffObjects)
	if err != nil || status != AppliedStatus {
		return status, err
	}
	if err := inspectPricing(ctx, tx); err != nil {
		return "", err
	}
	return status, nil
}

func inspectHistory(ctx context.Context, tx queryRower, hasTariffObjects bool) (string, error) {
	var validHistory bool
	if err := tx.QueryRowContext(ctx, inspectHistorySchemaQuery).
		Scan(&validHistory); err != nil {
		return "", databaseError("inspect Pricing migration history schema", err)
	}
	if !validHistory {
		return "", &operationError{"invalid Pricing migration history schema"}
	}

	var status string
	if err := tx.QueryRowContext(ctx, inspectHistoryRowsQuery, hasTariffObjects).
		Scan(&status); err != nil {
		return "", databaseError("inspect Pricing migration history rows", err)
	}
	if status == "invalid" {
		return "", &operationError{"unsupported Pricing migration history"}
	}
	return status, nil
}

func inspectPricing(ctx context.Context, tx queryRower) error {
	var complete bool
	if err := tx.QueryRowContext(ctx, inspectPricingSchemaQuery).Scan(&complete); err != nil {
		return databaseError("inspect recorded Pricing schema", err)
	}
	if !complete {
		return &operationError{
			"Pricing migration history differs from the installed schema",
		}
	}
	return nil
}
