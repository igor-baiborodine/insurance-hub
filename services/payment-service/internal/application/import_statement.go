package application

import (
	"context"
	"errors"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/domain"
)

var (
	// ErrStatementLimit reports a statement that exceeds the configured snapshot bound.
	ErrStatementLimit = errors.New("bank statement exceeds the accepted size")
	// ErrStatementUnavailable reports a failed object-store snapshot read.
	ErrStatementUnavailable = errors.New("bank statement is unavailable")
	// ErrStatementNotFound reports an absent source or processed statement object.
	ErrStatementNotFound = errors.New("bank statement is not found")
	// ErrStatementConflict preserves bytes that differ from the durable receipt.
	ErrStatementConflict = errors.New("bank statement requires review")
)

// StatementObjects owns decoded source reads and digest-guarded object archival.
type StatementObjects interface {
	ReadStatement(context.Context, string) (domain.BankStatement, error)
	ReadProcessedStatement(context.Context, string) (domain.BankStatement, error)
	ArchiveStatement(context.Context, domain.StatementSnapshot) error
}

// StatementPoster commits a fully validated source statement, as PostStatement does.
type StatementPoster interface {
	Execute(context.Context, domain.BankStatement) (StatementReceipt, error)
}

// StatementReceipts resumes and completes the durable receipt state machine.
type StatementReceipts interface {
	ResumeStatement(context.Context, domain.StatementSnapshot) (StatementReceipt, error)
	ArchiveStatement(
		context.Context,
		StatementReceipt,
		domain.StatementSnapshot,
	) (StatementReceipt, error)
}

// ImportStatement coordinates the SQL commit before recoverable object archival.
type ImportStatement struct {
	objects  StatementObjects
	poster   StatementPoster
	receipts StatementReceipts
}

// NewImportStatement wires the Payment-owned statement recovery use case.
func NewImportStatement(
	objects StatementObjects,
	poster StatementPoster,
	receipts StatementReceipts,
) (*ImportStatement, error) {
	if objects == nil || poster == nil || receipts == nil {
		return nil, errors.New("import statement: all dependencies are required")
	}
	return &ImportStatement{objects: objects, poster: poster, receipts: receipts}, nil
}

// Execute posts one source snapshot or resumes a matching processed-only receipt.
func (useCase *ImportStatement) Execute(
	ctx context.Context,
	sourceName string,
) (StatementReceipt, error) {
	if !domain.ValidStatementSourceName(sourceName) {
		return StatementReceipt{}, domain.ErrStatementInvalid
	}
	statement, err := useCase.objects.ReadStatement(ctx, sourceName)
	processedOnly := false
	if errors.Is(err, ErrStatementNotFound) {
		processedOnly = true
		statement, err = useCase.objects.ReadProcessedStatement(ctx, sourceName)
	}
	if err != nil {
		return StatementReceipt{}, err
	}
	snapshot := statement.Snapshot

	var receipt StatementReceipt
	if processedOnly {
		receipt, err = useCase.receipts.ResumeStatement(ctx, snapshot)
	} else {
		receipt, err = useCase.poster.Execute(ctx, statement)
	}
	if err != nil || receipt.State == StatementReview ||
		(processedOnly && receipt.State == StatementArchived) {
		return receipt, err
	}
	if receipt.State != StatementPosted && receipt.State != StatementArchived {
		return StatementReceipt{}, ErrStatementConflict
	}
	if err := useCase.objects.ArchiveStatement(ctx, snapshot); err != nil {
		return receipt, err
	}
	return useCase.receipts.ArchiveStatement(ctx, receipt, snapshot)
}
