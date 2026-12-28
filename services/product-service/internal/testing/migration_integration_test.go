//go:build integration

package integrationtest

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/igor-baiborodine/insurance-hub/services/product-service/internal/administration"
)

func TestProductMigration(t *testing.T) {
	root, err := ResolveBaselineRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := LoadCatalog(root, FixtureQA)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	harness, err := Start(ctx, Options{
		FixtureRoot: root, Image: DefaultPostgresImage,
		provision: func(context.Context, *pgxpool.Pool, string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := harness.Close(); err != nil {
			t.Error(err)
		}
	})
	admin := stdlib.OpenDB(*harness.adminPool.Config().ConnConfig)
	t.Cleanup(func() { _ = admin.Close() })
	setup := []string{
		`CREATE ROLE product LOGIN NOINHERIT`,
		`CREATE ROLE postgres NOLOGIN`,
		`CREATE ROLE go_product_migrator LOGIN NOINHERIT PASSWORD 'synthetic-migrator-password'`,
		`CREATE ROLE go_product_reader LOGIN NOINHERIT PASSWORD 'synthetic-reader-password'`,
		`GRANT product TO go_product_migrator WITH INHERIT FALSE, SET TRUE, ADMIN FALSE`,
		`CREATE DATABASE product OWNER product`,
		`REVOKE ALL ON DATABASE product FROM PUBLIC`,
		`GRANT CONNECT ON DATABASE product TO go_product_migrator,go_product_reader`,
	}
	for _, query := range setup {
		if _, err := admin.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	adminConfig := *harness.adminPool.Config().ConnConfig
	adminConfig.Database = "product"
	productAdmin := stdlib.OpenDB(adminConfig)
	t.Cleanup(func() { _ = productAdmin.Close() })
	for _, query := range []string{
		`CREATE SCHEMA product_admin AUTHORIZATION postgres`,
		`SET ROLE postgres`,
		`CREATE TABLE product_admin.target_identity(singleton boolean PRIMARY KEY CHECK(singleton),
environment text NOT NULL, instance_id uuid NOT NULL, cluster_uid text NOT NULL, seed_allowed boolean NOT NULL)`,
		`RESET ROLE`,
		`INSERT INTO product_admin.target_identity VALUES(true,'disposable','00000000-0000-4000-8000-000000000190','synthetic-cluster-uid',false)`,
		`REVOKE ALL ON SCHEMA product_admin FROM PUBLIC`,
		`GRANT USAGE ON SCHEMA product_admin TO product,go_product_migrator`,
		`GRANT SELECT ON product_admin.target_identity TO product,go_product_migrator`,
		`ALTER DEFAULT PRIVILEGES FOR ROLE product REVOKE ALL ON TABLES FROM PUBLIC`,
		`ALTER DEFAULT PRIVILEGES FOR ROLE product IN SCHEMA public REVOKE ALL ON TABLES FROM PUBLIC`,
		`ALTER DEFAULT PRIVILEGES FOR ROLE product REVOKE ALL ON SEQUENCES FROM PUBLIC`,
		`ALTER DEFAULT PRIVILEGES FOR ROLE product REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC`,
	} {
		if _, err := productAdmin.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	migratorConfig := adminConfig
	migratorConfig.User = "go_product_migrator"
	migratorConfig.Password = "synthetic-migrator-password"
	migrator := stdlib.OpenDB(migratorConfig,
		stdlib.OptionAfterConnect(func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, `SET ROLE product`)
			return err
		}))
	migrator.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = migrator.Close() })
	readerConfig := adminConfig
	readerConfig.User = "go_product_reader"
	readerConfig.Password = "synthetic-reader-password"
	reader := stdlib.OpenDB(readerConfig)
	t.Cleanup(func() { _ = reader.Close() })
	target := administration.Target{
		Environment:      "disposable",
		Context:          "synthetic-owned",
		DataNamespace:    "owned",
		ServiceNamespace: "owned",
		Cluster:          "synthetic",
		ClusterUID:       "synthetic-cluster-uid",
		InstanceID:       "00000000-0000-4000-8000-000000000190",
		Database:         "product",
		Host:             "localhost",
		Disposable:       true,
	}
	reset := func(t *testing.T) {
		t.Helper()
		for _, query := range []string{
			`DROP SCHEMA public CASCADE`,
			`CREATE SCHEMA public AUTHORIZATION product`,
			`REVOKE ALL ON SCHEMA public FROM PUBLIC`,
			`GRANT USAGE ON SCHEMA public TO go_product_reader`,
		} {
			if _, err := productAdmin.ExecContext(ctx, query); err != nil {
				t.Fatal(err)
			}
		}
	}
	// insertRows inserts the fixture catalog through a connection that holds the Product owner role.
	insertRows := func(t *testing.T, conn *sql.Conn) {
		t.Helper()
		for _, row := range fixture.Rows {
			if _, err := conn.ExecContext(
				ctx,
				`INSERT INTO public.product VALUES($1,$2::jsonb)`,
				row.Code,
				row.RawLosslessDefinitionJSON,
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	legacy := func(t *testing.T) {
		t.Helper()
		conn, err := productAdmin.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.ExecContext(ctx, `SET ROLE product`); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = conn.ExecContext(ctx, `RESET ROLE`) }()
		if _, err := conn.ExecContext(
			ctx,
			`CREATE TABLE public.product(code varchar(255) PRIMARY KEY, definition jsonb NOT NULL)`,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(
			ctx,
			`GRANT SELECT ON public.product TO go_product_reader`,
		); err != nil {
			t.Fatal(err)
		}
		insertRows(t, conn)
	}
	// populate adds the fixture rows to a migrated catalog, as the Product owner.
	populate := func(t *testing.T) {
		t.Helper()
		conn, err := productAdmin.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.ExecContext(ctx, `SET ROLE product`); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = conn.ExecContext(ctx, `RESET ROLE`) }()
		insertRows(t, conn)
	}
	productFingerprint := func(t *testing.T) []string {
		t.Helper()
		return []string{
			queryScalar(t, ctx, productAdmin, productSchemaQuery),
			queryScalar(
				t,
				ctx,
				productAdmin,
				`SELECT md5(string_agg(code||':'||md5(definition::text),',' ORDER BY code)) FROM public.product`,
			),
			queryScalar(
				t,
				ctx,
				productAdmin,
				`SELECT row(oid,relfilenode,relowner)::text FROM pg_class WHERE oid='public.product'::regclass`,
			),
		}
	}
	t.Run("fresh schema and read-only status", func(t *testing.T) {
		// given
		reset(t)

		// when
		state, err := administration.Status(ctx, migrator, target)

		// then
		if err != nil || state != "uninitialized" {
			t.Fatalf("unexpected initial status %q: %v", state, err)
		}
		if got := queryScalar(
			t,
			ctx,
			productAdmin,
			`SELECT (to_regclass('public.goose_db_version') IS NULL)::text`,
		); got != "true" {
			t.Fatal("status created history")
		}
		if err := administration.Migrate(ctx, migrator, target); err != nil {
			t.Fatal(err)
		}
		var rowCount int
		if err := reader.QueryRowContext(ctx, `SELECT count(*) FROM public.product`).
			Scan(&rowCount); err != nil ||
			rowCount != 0 {
			t.Fatalf("reader cannot inspect fresh table: %v", err)
		}
		assertProductReaderDenied(t, ctx, reader)
		if got := queryScalar(
			t,
			ctx,
			productAdmin,
			productSchemaQuery,
		); got != fixture.SchemaIdentity.Value {
			t.Fatal("migration differs from accepted Product schema")
		}
		if state, err = administration.Status(
			ctx,
			migrator,
			target,
		); err != nil ||
			state != "version=1" {
			t.Fatalf("unexpected managed status %q: %v", state, err)
		}
		schema, err := os.ReadFile("../postgres/sql/schema.sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := productAdmin.ExecContext(
			ctx,
			`DROP TABLE public.product`,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := productAdmin.ExecContext(ctx, string(schema)); err != nil {
			t.Fatal(err)
		}
		if got := queryScalar(
			t,
			ctx,
			productAdmin,
			productSchemaQuery,
		); got != fixture.SchemaIdentity.Value {
			t.Fatal("migration and sqlc schema differ")
		}
	})
	t.Run("installed schema without history is refused", func(t *testing.T) {
		// given
		reset(t)
		legacy(t)
		if _, err := administration.Status(ctx, migrator, target); err == nil ||
			!strings.Contains(
				err.Error(),
				"installed Product schema has no migration history",
			) {
			t.Fatalf("status accepted a schema without history: %v", err)
		}
		before := productFingerprint(t)

		// when
		err := administration.Migrate(ctx, migrator, target)

		// then the schema is refused before Goose creates its history
		if err == nil ||
			!strings.Contains(
				err.Error(),
				"installed Product schema has no migration history",
			) {
			t.Fatalf("schema without history was not refused: %v", err)
		}
		if after := productFingerprint(t); !reflect.DeepEqual(before, after) {
			t.Fatalf("refusal changed Product: %v -> %v", before, after)
		}
		if got := queryScalar(
			t,
			ctx,
			productAdmin,
			`SELECT (to_regclass('public.goose_db_version') IS NULL)::text`,
		); got != "true" {
			t.Fatal("refusal created migration history")
		}
	})
	for _, scenario := range []struct {
		name, prepare string
	}{
		{"ordinary indexes and constraint names are compatible", `ALTER TABLE public.product RENAME CONSTRAINT product_pkey TO catalog_code_key; CREATE INDEX catalog_code_lookup ON public.product(code)`},
		{"replay restores intended grants", `REVOKE SELECT ON public.product FROM go_product_reader`},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			// given
			reset(t)
			if err := administration.Migrate(ctx, migrator, target); err != nil {
				t.Fatal(err)
			}
			populate(t)
			execSQL(t, ctx, productAdmin, scenario.prepare)
			before := productFingerprint(t)

			// when
			err := administration.Migrate(ctx, migrator, target)
			// then
			if err != nil {
				t.Fatal(err)
			}
			if after := productFingerprint(t); !reflect.DeepEqual(before, after) {
				t.Fatalf(
					"migration changed existing Product state: %v -> %v",
					before,
					after,
				)
			}
			var count int
			if err := reader.QueryRowContext(ctx, `SELECT count(*) FROM public.product`).
				Scan(&count); err != nil ||
				count != len(fixture.Rows) {
				t.Fatalf(
					"reader grant or retained rows differ: count=%d, error=%v",
					count,
					err,
				)
			}
			assertProductReaderDenied(t, ctx, reader)
			if scenario.name == "ordinary indexes and constraint names are compatible" &&
				queryScalar(t, ctx, productAdmin, `SELECT (to_regclass('public.catalog_code_lookup') IS NOT NULL)::text`) != "true" {
				t.Fatal("migration removed the additional index")
			}
		})
	}
	t.Run("target mismatch makes no history", func(t *testing.T) {
		// given
		reset(t)
		if _, err := productAdmin.ExecContext(
			ctx,
			`UPDATE product_admin.target_identity SET instance_id='00000000-0000-4000-8000-000000000191'`,
		); err != nil {
			t.Fatal(err)
		}

		// when
		if _, err := administration.Status(ctx, migrator, target); err == nil {
			t.Fatal("mismatched target was inspected as valid")
		}
		if err := administration.Migrate(ctx, migrator, target); err == nil {
			t.Fatal("mismatched target was migrated")
		}

		// then
		if got := queryScalar(
			t,
			ctx,
			productAdmin,
			`SELECT (to_regclass('public.goose_db_version') IS NULL)::text`,
		); got != "true" {
			t.Fatal("target rejection created history")
		}
		if _, err := productAdmin.ExecContext(
			ctx,
			`UPDATE product_admin.target_identity SET instance_id='00000000-0000-4000-8000-000000000190'`,
		); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("managed history drift is rejected", func(t *testing.T) {
		// given
		reset(t)
		if err := administration.Migrate(ctx, migrator, target); err != nil {
			t.Fatal(err)
		}
		if _, err := productAdmin.ExecContext(
			ctx,
			`UPDATE public.goose_db_version SET is_applied=false WHERE version_id=1`,
		); err != nil {
			t.Fatal(err)
		}

		// when
		if _, err := administration.Status(ctx, migrator, target); err == nil {
			t.Fatal("drifted history reported a version")
		}
		if err := administration.Migrate(ctx, migrator, target); err == nil {
			t.Fatal("drifted history was accepted")
		}

		// then
		if got := queryScalar(
			t,
			ctx,
			productAdmin,
			`SELECT string_agg(version_id::text||':'||is_applied::text,',' ORDER BY id) FROM public.goose_db_version`,
		); got != "0:true,1:false" {
			t.Fatal("rejection changed history")
		}
	})
	t.Run("failed migration retains zero history and retries", func(t *testing.T) {
		// given
		reset(t)
		for _, query := range []string{
			`CREATE FUNCTION product_admin.reject_product_create() RETURNS event_trigger
LANGUAGE plpgsql AS $$ BEGIN
IF EXISTS(SELECT FROM pg_event_trigger_ddl_commands() WHERE object_identity='public.product') THEN
 RAISE EXCEPTION 'synthetic Product DDL failure';
END IF;
END $$`,
			`CREATE EVENT TRIGGER reject_product_create ON ddl_command_end
WHEN TAG IN ('CREATE TABLE') EXECUTE FUNCTION product_admin.reject_product_create()`,
		} {
			if _, err := productAdmin.ExecContext(ctx, query); err != nil {
				t.Fatal(err)
			}
		}

		// when
		if err := administration.Migrate(ctx, migrator, target); err == nil {
			t.Fatal("injected Product DDL failure was ignored")
		}

		// then
		if got := queryScalar(
			t,
			ctx,
			productAdmin,
			`SELECT string_agg(version_id::text,',' ORDER BY id) FROM public.goose_db_version`,
		); got != "0" {
			t.Fatalf("failed migration stamped history: %s", got)
		}
		if got := queryScalar(t, ctx, productAdmin,
			`SELECT (to_regclass('public.product') IS NULL)::text`); got != "true" {
			t.Fatal("failed Product DDL was retained")
		}
		for _, query := range []string{
			`DROP EVENT TRIGGER reject_product_create`,
			`DROP FUNCTION product_admin.reject_product_create()`,
		} {
			if _, err := productAdmin.ExecContext(ctx, query); err != nil {
				t.Fatal(err)
			}
		}
		if state, err := administration.Status(
			ctx,
			migrator,
			target,
		); err != nil ||
			state != "pending" {
			t.Fatalf("zero-history recovery state lost: %q, %v", state, err)
		}
		if err := administration.Migrate(ctx, migrator, target); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("enrolled production migrates without seed role", func(t *testing.T) {
		// given
		reset(t)
		if _, err := productAdmin.ExecContext(
			ctx,
			`UPDATE product_admin.target_identity SET environment='production'`,
		); err != nil {
			t.Fatal(err)
		}
		production := target
		production.Environment = "production"

		// when
		if err := administration.Migrate(ctx, migrator, production); err != nil {
			t.Fatal(err)
		}

		// then
		if state, err := administration.Status(
			ctx,
			migrator,
			production,
		); err != nil ||
			state != "version=1" {
			t.Fatalf("production inspection failed %q: %v", state, err)
		}
		if _, err := productAdmin.ExecContext(
			ctx,
			`UPDATE product_admin.target_identity SET environment='disposable'`,
		); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("schema drift creates no history", func(t *testing.T) {
		for _, scenario := range []struct{ name, alter string }{
			{"missing primary key", `ALTER TABLE public.product DROP CONSTRAINT product_pkey`},
			{"wrong column type", `ALTER TABLE public.product ALTER COLUMN code TYPE text`},
			{"extra column", `ALTER TABLE public.product ADD COLUMN extra text`},
			{"wrong owner", `ALTER TABLE public.product OWNER TO postgres`},
			{"row security", `ALTER TABLE public.product ENABLE ROW LEVEL SECURITY`},
			{"extra unique index", `CREATE UNIQUE INDEX extra_unique ON public.product(definition)`},
			{"extra constraint", `ALTER TABLE public.product ADD CHECK (code <> 'DENIED')`},
			{"column default", `ALTER TABLE public.product ALTER COLUMN definition SET DEFAULT '{}'`},
			{"user trigger", `CREATE FUNCTION public.ignore_write() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$; CREATE TRIGGER ignore_write BEFORE INSERT ON public.product FOR EACH ROW EXECUTE FUNCTION public.ignore_write()`},
		} {
			t.Run(scenario.name, func(t *testing.T) {
				// given
				reset(t)
				legacy(t)
				execSQL(t, ctx, productAdmin, scenario.alter)
				before := productFingerprint(t)

				// when
				err := administration.Migrate(ctx, migrator, target)

				// then
				if err == nil {
					t.Fatal("incompatible schema was accepted")
				}
				if got := queryScalar(
					t,
					ctx,
					productAdmin,
					`SELECT (to_regclass('public.goose_db_version') IS NULL)::text`,
				); got != "true" {
					t.Fatal("schema rejection created history")
				}
				if after := productFingerprint(
					t,
				); !reflect.DeepEqual(
					before,
					after,
				) {
					t.Fatal("schema rejection changed Product state")
				}
			})
		}
	})
	t.Run("simultaneous runners and cancelled lock", func(t *testing.T) {
		// given
		reset(t)
		results := make(chan error, 2)

		// when
		for range 2 {
			go func() { results <- administration.Migrate(ctx, migrator, target) }()
		}
		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}

		// then
		if got := queryScalar(
			t,
			ctx,
			productAdmin,
			`SELECT string_agg(version_id::text,',' ORDER BY id) FROM public.goose_db_version`,
		); got != "0,1" {
			t.Fatal("concurrent migration duplicated history")
		}
		conn, err := productAdmin.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(190001)`); err != nil {
			t.Fatal(err)
		}
		bounded, stop := context.WithTimeout(ctx, 100*time.Millisecond)
		defer stop()
		if err := administration.Migrate(bounded, migrator, target); err == nil ||
			!errors.Is(bounded.Err(), context.DeadlineExceeded) {
			t.Fatal("contended migration was not cancelled")
		}
		if _, err := conn.ExecContext(
			ctx,
			`SELECT pg_advisory_unlock(190001)`,
		); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("grant failure is atomic and retryable", func(t *testing.T) {
		// given
		reset(t)
		if err := administration.Migrate(ctx, migrator, target); err != nil {
			t.Fatal(err)
		}
		populate(t)
		execSQL(
			t,
			ctx,
			productAdmin,
			`REVOKE SELECT ON public.product FROM go_product_reader`,
		)
		execSQL(
			t,
			ctx,
			productAdmin,
			`UPDATE product_admin.target_identity SET seed_allowed=true`,
		)
		t.Cleanup(func() {
			execSQL(
				t,
				ctx,
				productAdmin,
				`UPDATE product_admin.target_identity SET seed_allowed=false`,
			)
		})
		seedTarget := target
		seedTarget.SeedAllowed = true // Platform has not provisioned the seed role yet.
		before := productFingerprint(t)

		// when
		err := administration.Migrate(ctx, migrator, seedTarget)

		// then
		if err == nil {
			t.Fatal("missing seed role did not fail grant setup")
		}
		if got := queryScalar(
			t,
			ctx,
			productAdmin,
			`SELECT has_table_privilege('go_product_reader','public.product','SELECT')::text`,
		); got != "false" {
			t.Fatal("failed grant transaction retained a partial reader grant")
		}
		if got := queryScalar(
			t,
			ctx,
			productAdmin,
			`SELECT string_agg(version_id::text,',' ORDER BY id) FROM public.goose_db_version`,
		); got != "0,1" {
			t.Fatal("grant failure changed migration history")
		}
		execSQL(
			t,
			ctx,
			productAdmin,
			`UPDATE product_admin.target_identity SET seed_allowed=false`,
		)
		if err := administration.Migrate(ctx, migrator, target); err != nil {
			t.Fatal(err)
		}
		if after := productFingerprint(t); !reflect.DeepEqual(before, after) {
			t.Fatal("grant recovery changed Product schema or data")
		}
		var count int
		if err := reader.QueryRowContext(ctx, `SELECT count(*) FROM public.product`).
			Scan(&count); err != nil ||
			count != len(fixture.Rows) {
			t.Fatalf(
				"grant replay did not restore reads: count=%d, error=%v",
				count,
				err,
			)
		}
	})
	t.Run("enrolled seed role receives only explicit managed reads", func(t *testing.T) {
		// given
		reset(t)
		for _, query := range []string{
			`CREATE ROLE go_product_seeder LOGIN NOINHERIT PASSWORD 'synthetic-seed-password'`,
			`GRANT CONNECT ON DATABASE product TO go_product_seeder`,
			`GRANT USAGE ON SCHEMA public,product_admin TO go_product_seeder`,
			`GRANT SELECT ON product_admin.target_identity TO go_product_seeder`,
			`UPDATE product_admin.target_identity SET seed_allowed=true`,
		} {
			if _, err := productAdmin.ExecContext(ctx, query); err != nil {
				t.Fatal(err)
			}
		}
		seededTarget := target
		seededTarget.SeedAllowed = true
		if err := administration.Migrate(ctx, migrator, seededTarget); err != nil {
			t.Fatal(err)
		}
		seedConfig := adminConfig
		seedConfig.User = "go_product_seeder"
		seedConfig.Password = "synthetic-seed-password"
		seed := stdlib.OpenDB(seedConfig)
		defer func() { _ = seed.Close() }()

		// when
		var version int
		versionErr := seed.QueryRowContext(
			ctx,
			`SELECT max(version_id) FROM public.goose_db_version`,
		).Scan(&version)
		_, historyWriteErr := seed.ExecContext(
			ctx,
			`UPDATE public.goose_db_version SET version_id=9`,
		)
		_, insertErr := seed.ExecContext(
			ctx,
			`INSERT INTO public.product VALUES('NEW','{}')`,
		)
		_, updateErr := seed.ExecContext(
			ctx,
			`UPDATE public.product SET definition='{}'`,
		)

		// then
		if versionErr != nil || version != 1 {
			t.Fatalf("seed role cannot inspect managed history: %v", versionErr)
		}
		assertPermissionDenied(t, historyWriteErr)
		if insertErr != nil {
			t.Fatalf("seed role lacks insert privilege: %v", insertErr)
		}
		assertPermissionDenied(t, updateErr)
	})
}

func assertPermissionDenied(t *testing.T, err error) {
	t.Helper()
	var postgresErr *pgconn.PgError
	if !errors.As(err, &postgresErr) || postgresErr.Code != "42501" {
		t.Fatalf("expected PostgreSQL permission denial, got %v", err)
	}
}

func assertProductReaderDenied(t *testing.T, ctx context.Context, reader *sql.DB) {
	t.Helper()
	for _, statement := range []string{
		`INSERT INTO public.product VALUES('DENIED','{}')`,
		`UPDATE public.product SET definition='{}'`,
		`DELETE FROM public.product`,
		`TRUNCATE public.product`,
		`CREATE TABLE public.denied(id integer)`,
		`ALTER TABLE public.product ADD COLUMN denied text`,
		`DROP TABLE public.product`,
		`SELECT * FROM public.goose_db_version`,
		`UPDATE public.goose_db_version SET version_id=9`,
		`SELECT nextval('public.goose_db_version_id_seq')`,
	} {
		tx, err := reader.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, probeErr := tx.ExecContext(ctx, statement)
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		assertPermissionDenied(t, probeErr)
	}
}
