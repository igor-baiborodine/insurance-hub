package postgres

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	kittelemetry "github.com/igor-baiborodine/insurance-hub/libs/servicekit/telemetry"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/application"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/domain"
	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/postgres/dbgen"
)

const storageCleanupBudget = 5 * time.Second

// statementCreditBudget is the posting allowance for one statement credit: at most one account
// lookup and one insert, each an in-cluster round trip well below a millisecond.
const statementCreditBudget = 2 * time.Millisecond

// TxBeginner starts transactions on the process-owned writer pool.
type TxBeginner interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

// StoreSettings bounds every store operation. Each operation acquires its connection within
// AcquireTimeout and runs, with its commit, within QueryTimeout. Statement posting, whose work
// grows with the statement, adds a fixed allowance per credit.
type StoreSettings struct {
	AcquireTimeout time.Duration
	QueryTimeout   time.Duration
	// Calls and Pool are optional; without them the store records no telemetry.
	Calls CallObserver
	Pool  *kittelemetry.PoolObserver
}

// Store reads and writes Payment accounts through the runtime writer pool.
type Store struct {
	pool     TxBeginner
	settings StoreSettings
}

// NewStore wraps the process-owned writer pool. The caller owns closing it.
func NewStore(pool TxBeginner, settings StoreSettings) (*Store, error) {
	if pool == nil {
		return nil, errors.New("create Payment store: pool is required")
	}
	if settings.AcquireTimeout <= 0 || settings.QueryTimeout <= 0 {
		return nil, errors.New("create Payment store: operation bounds must be positive")
	}
	return &Store{pool: pool, settings: settings}, nil
}

// ListAccounts returns the account projections in database-defined order.
func (store *Store) ListAccounts(
	ctx context.Context,
) (result []domain.Account, resultErr error) {
	resultErr = store.readOnly(
		ctx,
		"list_accounts",
		func(ctx context.Context, queries *dbgen.Queries) error {
			rows, err := queries.ListAccounts(ctx)
			if err != nil {
				return fmt.Errorf("read payment accounts: %w", err)
			}
			result = make([]domain.Account, 0, len(rows))
			for _, row := range rows {
				account, err := accountProjection(
					row.PolicyAccountNumber,
					row.PolicyNumber,
					row.Created,
					row.Updated,
				)
				if err != nil {
					return err
				}
				result = append(result, account)
			}
			return nil
		},
	)
	return result, resultErr
}

// ReadAccountBalance returns one account and its signed balance on the inclusive date.
func (store *Store) ReadAccountBalance(
	ctx context.Context,
	accountNumber string,
	businessDate time.Time,
) (result domain.AccountBalance, resultErr error) {
	resultErr = store.readOnly(
		ctx,
		"read_account_balance",
		func(ctx context.Context, queries *dbgen.Queries) error {
			row, err := queries.GetAccountBalance(ctx, dbgen.GetAccountBalanceParams{
				BusinessDate:  pgtype.Date{Time: businessDate, Valid: true},
				AccountNumber: accountNumber,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return application.ErrAccountNotFound
			}
			if err != nil {
				return fmt.Errorf("read payment account balance: %w", err)
			}
			account, err := accountProjection(
				row.PolicyAccountNumber,
				row.PolicyNumber,
				row.Created,
				row.Updated,
			)
			if err != nil {
				return err
			}
			balance, err := decimalValue(row.Balance)
			if err != nil {
				return fmt.Errorf("read payment account balance: %w", err)
			}
			result = domain.AccountBalance{Account: account, Balance: balance}
			return nil
		},
	)
	return result, resultErr
}

// StoreRegistration creates one account and expected debit, or compares a durable replay.
func (store *Store) StoreRegistration(
	ctx context.Context,
	registration application.AccountRegistration,
) error {
	return store.write(
		ctx,
		"store_registration",
		func(ctx context.Context, queries *dbgen.Queries) error {
			coverageStart := pgtype.Date{Time: registration.CoverageStart, Valid: true}
			accountID, err := queries.InsertPolicyAccount(
				ctx,
				dbgen.InsertPolicyAccountParams{
					PolicyNumber:        registration.PolicyNumber,
					PolicyAccountNumber: registration.PolicyAccountNumber,
					RegisteredPremium:   registration.Premium,
					RegisteredCoverFrom: coverageStart,
					RegisteredAt: pgtype.Timestamp{
						Time:  registration.RegisteredAt,
						Valid: true,
					},
				},
			)
			if errors.Is(err, pgx.ErrNoRows) {
				same, err := queries.RegistrationMatches(
					ctx,
					dbgen.RegistrationMatchesParams{
						RegisteredPremium:   registration.Premium,
						RegisteredCoverFrom: coverageStart,
						PolicyNumber:        registration.PolicyNumber,
					},
				)
				if err != nil {
					return fmt.Errorf("compare payment registration: %w", err)
				}
				if !same.Valid {
					return errors.New(
						"compare payment registration: result is missing",
					)
				}
				if !same.Bool {
					return application.ErrRegistrationConflict
				}
				return nil
			}
			if err != nil {
				return fmt.Errorf("insert payment account: %w", err)
			}
			registeredAt := registration.RegisteredAt.UTC()
			creationDate := pgtype.Date{
				Time: time.Date(
					registeredAt.Year(),
					registeredAt.Month(),
					registeredAt.Day(),
					0,
					0,
					0,
					0,
					time.UTC,
				),
				Valid: true,
			}
			if err := queries.InsertExpectedPayment(
				ctx,
				dbgen.InsertExpectedPaymentParams{
					PolicyAccountID: accountID,
					CreationDate:    creationDate,
					EffectiveDate:   coverageStart,
					Amount:          registration.Premium,
				},
			); err != nil {
				return fmt.Errorf("insert expected payment: %w", err)
			}
			return nil
		},
	)
}

// StoreStatement records one review outcome or atomically posts every accepted credit.
func (store *Store) StoreStatement(
	ctx context.Context,
	statement domain.BankStatement,
	creationDate time.Time,
) (result application.StatementReceipt, resultErr error) {
	budget := store.settings.QueryTimeout +
		time.Duration(len(statement.Credits))*statementCreditBudget
	resultErr = store.writeWithin(
		ctx,
		"store_statement",
		budget,
		func(ctx context.Context, queries *dbgen.Queries) error {
			if err := queries.LockStatementSource(
				ctx,
				statement.Snapshot.SourceName,
			); err != nil {
				return fmt.Errorf("lock bank statement source: %w", err)
			}
			receipts, err := queries.ListStatementReceipts(
				ctx,
				statement.Snapshot.SourceName,
			)
			if err != nil {
				return fmt.Errorf("read bank statement receipts: %w", err)
			}
			for _, receipt := range receipts {
				if receipt.Sha256 == statement.Snapshot.SHA256 {
					result, err = statementReceipt(receipt.ID, receipt.State)
					return err
				}
			}
			if len(receipts) > 0 {
				result, err = insertStatementReceipt(
					ctx,
					queries,
					statement,
					application.StatementReview,
				)
				return err
			}

			accountIDs := make(map[string]int64, len(statement.Credits))
			unknownAccount := false
			for _, credit := range statement.Credits {
				if _, resolved := accountIDs[credit.AccountNumber]; resolved {
					continue
				}
				accountID, findErr := queries.FindPolicyAccountID(
					ctx,
					credit.AccountNumber,
				)
				if errors.Is(findErr, pgx.ErrNoRows) {
					unknownAccount = true
					continue
				}
				if findErr != nil {
					return fmt.Errorf(
						"resolve bank statement account: %w",
						findErr,
					)
				}
				accountIDs[credit.AccountNumber] = accountID
			}
			if unknownAccount {
				result, err = insertStatementReceipt(
					ctx,
					queries,
					statement,
					application.StatementReview,
				)
				return err
			}

			result, err = insertStatementReceipt(
				ctx,
				queries,
				statement,
				application.StatementPosted,
			)
			if err != nil {
				return err
			}
			for _, credit := range statement.Credits {
				if err := queries.InsertStatementCredit(
					ctx,
					dbgen.InsertStatementCreditParams{
						PolicyAccountID: accountIDs[credit.AccountNumber],
						CreationDate: pgtype.Date{
							Time:  creationDate,
							Valid: true,
						},
						EffectiveDate: pgtype.Date{
							Time:  credit.EffectiveDate,
							Valid: true,
						},
						Amount: credit.Amount,
						StatementReceiptID: pgtype.Int8{
							Int64: result.ID,
							Valid: true,
						},
					},
				); err != nil {
					return fmt.Errorf("insert bank statement credit: %w", err)
				}
			}
			return nil
		},
	)
	if resultErr != nil {
		return application.StatementReceipt{}, resultErr
	}
	return result, resultErr
}

// ResumeStatement returns only a matching durable posting or completed archive.
func (store *Store) ResumeStatement(
	ctx context.Context,
	snapshot domain.StatementSnapshot,
) (result application.StatementReceipt, resultErr error) {
	resultErr = store.readOnly(
		ctx,
		"resume_statement",
		func(ctx context.Context, queries *dbgen.Queries) error {
			row, err := queries.GetStatementReceipt(
				ctx,
				dbgen.GetStatementReceiptParams{
					SourceName: snapshot.SourceName,
					Sha256:     snapshot.SHA256,
				},
			)
			if errors.Is(err, pgx.ErrNoRows) {
				return application.ErrStatementConflict
			}
			if err != nil {
				return fmt.Errorf("resume bank statement receipt: %w", err)
			}
			result, err = statementReceipt(row.ID, row.State)
			if err != nil {
				return err
			}
			if result.State == application.StatementReview {
				return application.ErrStatementConflict
			}
			return nil
		},
	)
	if resultErr != nil {
		return application.StatementReceipt{}, resultErr
	}
	return result, nil
}

// PostedStatementSources lists durable postings that still require archive reconciliation.
func (store *Store) PostedStatementSources(ctx context.Context) (
	result []string,
	resultErr error,
) {
	resultErr = store.readOnly(
		ctx,
		"list_posted_statements",
		func(ctx context.Context, queries *dbgen.Queries) error {
			items, err := queries.ListPostedStatementSources(ctx)
			if err != nil {
				return fmt.Errorf("list posted bank statement receipts: %w", err)
			}
			result = append(result, items...)
			return nil
		},
	)
	return result, resultErr
}

// ArchiveStatement advances the matching posted receipt after object reconciliation.
func (store *Store) ArchiveStatement(
	ctx context.Context,
	receipt application.StatementReceipt,
	snapshot domain.StatementSnapshot,
) (result application.StatementReceipt, resultErr error) {
	resultErr = store.write(
		ctx,
		"archive_statement",
		func(ctx context.Context, queries *dbgen.Queries) error {
			if err := queries.LockStatementSource(
				ctx,
				snapshot.SourceName,
			); err != nil {
				return fmt.Errorf("lock bank statement source: %w", err)
			}
			row, err := queries.GetStatementReceipt(
				ctx,
				dbgen.GetStatementReceiptParams{
					SourceName: snapshot.SourceName,
					Sha256:     snapshot.SHA256,
				},
			)
			if errors.Is(err, pgx.ErrNoRows) {
				return application.ErrStatementConflict
			}
			if err != nil {
				return fmt.Errorf("read bank statement receipt: %w", err)
			}
			current, err := statementReceipt(row.ID, row.State)
			if err != nil {
				return err
			}
			if current.ID != receipt.ID ||
				current.State == application.StatementReview {
				return application.ErrStatementConflict
			}
			if current.State == application.StatementArchived {
				result = current
				return nil
			}
			archived, err := queries.ArchiveStatementReceipt(
				ctx,
				dbgen.ArchiveStatementReceiptParams{
					ID:         current.ID,
					SourceName: snapshot.SourceName,
					Sha256:     snapshot.SHA256,
				},
			)
			if errors.Is(err, pgx.ErrNoRows) {
				return application.ErrStatementConflict
			}
			if err != nil {
				return fmt.Errorf("archive bank statement receipt: %w", err)
			}
			result, err = statementReceipt(archived.ID, archived.State)
			return err
		},
	)
	if resultErr != nil {
		return application.StatementReceipt{}, resultErr
	}
	return result, nil
}

func insertStatementReceipt(
	ctx context.Context,
	queries *dbgen.Queries,
	statement domain.BankStatement,
	state application.StatementState,
) (application.StatementReceipt, error) {
	row, err := queries.InsertStatementReceipt(ctx, dbgen.InsertStatementReceiptParams{
		SourceName: statement.Snapshot.SourceName,
		Sha256:     statement.Snapshot.SHA256,
		State:      string(state),
	})
	if err != nil {
		return application.StatementReceipt{}, fmt.Errorf(
			"insert bank statement receipt: %w",
			err,
		)
	}
	return statementReceipt(row.ID, row.State)
}

func statementReceipt(id int64, state string) (application.StatementReceipt, error) {
	receipt := application.StatementReceipt{ID: id, State: application.StatementState(state)}
	switch receipt.State {
	case application.StatementReview,
		application.StatementPosted,
		application.StatementArchived:
		return receipt, nil
	default:
		return application.StatementReceipt{}, errors.New(
			"bank statement receipt state is invalid",
		)
	}
}

func (store *Store) readOnly(
	ctx context.Context,
	operation string,
	work func(context.Context, *dbgen.Queries) error,
) error {
	return store.transaction(ctx, operation, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	}, "Payment read transaction", store.settings.QueryTimeout, work)
}

func (store *Store) write(
	ctx context.Context,
	operation string,
	work func(context.Context, *dbgen.Queries) error,
) error {
	return store.writeWithin(ctx, operation, store.settings.QueryTimeout, work)
}

func (store *Store) writeWithin(
	ctx context.Context,
	operation string,
	budget time.Duration,
	work func(context.Context, *dbgen.Queries) error,
) error {
	return store.transaction(ctx, operation, pgx.TxOptions{
		IsoLevel:   pgx.ReadCommitted,
		AccessMode: pgx.ReadWrite,
	}, "Payment write transaction", budget, work)
}

// transaction acquires a connection within the acquisition bound, then runs work and its commit
// within budget. The rollback has its own budget, even after cancellation.
func (store *Store) transaction(
	ctx context.Context,
	operation string,
	options pgx.TxOptions,
	name string,
	budget time.Duration,
	work func(context.Context, *dbgen.Queries) error,
) (resultErr error) {
	ctx, finish := store.observe(ctx, operation)
	defer func() { finish(ctx, callOutcome(resultErr)) }()
	tx, err := store.begin(ctx, "begin "+name, options)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(
			context.WithoutCancel(ctx),
			storageCleanupBudget,
		)
		defer cancel()
		if err := tx.Rollback(cleanup); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			resultErr = errors.Join(
				resultErr,
				fmt.Errorf("roll back %s: %w", name, err),
			)
		}
	}()
	operationCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if err := work(operationCtx, dbgen.New(tx)); err != nil {
		return err
	}
	if err := tx.Commit(operationCtx); err != nil {
		return fmt.Errorf("commit %s: %w", name, err)
	}
	return nil
}

// begin acquires a pooled connection within the acquisition bound and opens a transaction on it.
// The transaction outlives the acquisition context.
func (store *Store) begin(
	ctx context.Context,
	operation string,
	options pgx.TxOptions,
) (pgx.Tx, error) {
	acquireCtx, cancel := context.WithTimeout(ctx, store.settings.AcquireTimeout)
	defer cancel()
	started := time.Now()
	tx, err := store.pool.BeginTx(acquireCtx, options)
	store.settings.Pool.RecordAcquire(ctx, acquireCtx, time.Since(started), err)
	if err != nil {
		return nil, beginError(acquireCtx, operation, err)
	}
	return tx, nil
}

func (store *Store) observe(
	ctx context.Context,
	operation string,
) (context.Context, func(context.Context, string)) {
	if store.settings.Calls == nil {
		return ctx, func(context.Context, string) {}
	}
	return store.settings.Calls.Start(ctx, "postgresql", operation)
}

func beginError(ctx context.Context, operation string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("%s: %w", operation, ctxErr)
	}
	if _, connect := errors.AsType[*pgconn.ConnectError](err); connect {
		return fmt.Errorf(
			"%s: %w: %w",
			operation,
			application.ErrStorageUnavailable,
			err,
		)
	}
	return fmt.Errorf("%s: %w", operation, err)
}

func accountProjection(
	accountNumber string,
	policyNumber string,
	created pgtype.Timestamp,
	updated pgtype.Timestamp,
) (domain.Account, error) {
	if !created.Valid || !updated.Valid {
		return domain.Account{}, errors.New(
			"read payment account: timestamp is missing",
		)
	}
	return domain.Account{
		PolicyAccountNumber: accountNumber,
		PolicyNumber:        policyNumber,
		Created:             created.Time.UTC(),
		Updated:             updated.Time.UTC(),
	}, nil
}

func decimalValue(value pgtype.Numeric) (string, error) {
	if !value.Valid || value.NaN || value.InfinityModifier != pgtype.Finite {
		return "", errors.New("balance has an invalid numeric representation")
	}
	encoded, err := value.Value()
	if err != nil {
		return "", err
	}
	decimal, ok := encoded.(string)
	if !ok {
		return "", errors.New("balance has an unexpected numeric representation")
	}
	number, ok := new(big.Rat).SetString(decimal)
	if !ok {
		return "", errors.New("balance cannot be represented exactly")
	}
	return number.FloatString(2), nil
}
