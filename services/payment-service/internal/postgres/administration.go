package postgres

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

const administrationConnectionBudget = 5 * time.Second

var (
	errAssumeOwner       = errors.New("cannot assume Payment database owner role")
	errInvalidCA         = errors.New("selected CA contains no certificates")
	errInvalidConnection = errors.New("invalid Payment PostgreSQL connection configuration")
)

// OpenMigrationDatabase connects as the enrolled migrator over verified TLS and assumes the
// Payment owner role on every pooled connection.
func OpenMigrationDatabase(
	ctx context.Context, databaseURL, host string, ca []byte,
) (*sql.DB, error) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errInvalidCA
	}
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil || config.Host != host || config.Database != "payment" ||
		config.User != "go_payment_migrator" || config.Port == 0 || len(config.Fallbacks) != 0 {
		return nil, errInvalidConnection
	}
	config.ConnectTimeout = administrationConnectionBudget
	config.TLSConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: host,
		RootCAs:    roots,
	}
	db := stdlib.OpenDB(*config, stdlib.OptionAfterConnect(
		func(ctx context.Context, conn *pgx.Conn) error {
			if _, err := conn.Exec(ctx, assumeOwnerQuery); err != nil {
				return errAssumeOwner
			}
			_, err := conn.Exec(ctx, administrationSettingsQuery)
			return err
		},
	))
	db.SetMaxOpenConns(2)
	dialCtx, cancel := context.WithTimeout(ctx, administrationConnectionBudget)
	defer cancel()
	if err := db.PingContext(dialCtx); err != nil {
		_ = db.Close()
		if errors.Is(err, errAssumeOwner) {
			return nil, errAssumeOwner
		}
		if dialCtx.Err() != nil {
			return nil, fmt.Errorf(
				"connect to enrolled Payment database: %w",
				dialCtx.Err(),
			)
		}
		return nil, errors.New("connect to enrolled Payment database failed")
	}
	return db, nil
}
