package application

import (
	"context"
	"errors"
	"time"

	"github.com/igor-baiborodine/insurance-hub/services/payment-service/internal/domain"
)

// StatementState is the durable progress of one logical source and digest.
type StatementState string

const (
	// StatementReview holds bytes that require explicit review without posting credits.
	StatementReview StatementState = "review"
	// StatementPosted records credits committed before object-store archival.
	StatementPosted StatementState = "posted"
	// StatementArchived records a verified processed copy and completed source cleanup.
	StatementArchived StatementState = "archived"
)

// StatementReceipt identifies the durable recovery record for one statement snapshot.
type StatementReceipt struct {
	ID    int64
	State StatementState
}

// StatementStore atomically resolves accounts and stores a receipt with all accepted credits.
type StatementStore interface {
	StoreStatement(context.Context, domain.BankStatement, time.Time) (StatementReceipt, error)
}

// PostStatement commits one validated bank statement through the Payment-owned transaction.
type PostStatement struct {
	statements StatementStore
	now        func() time.Time
}

// NewPostStatement wires statement persistence and its UTC creation-date clock.
func NewPostStatement(
	statements StatementStore,
	now func() time.Time,
) (*PostStatement, error) {
	if statements == nil || now == nil {
		return nil, errors.New("post statement: all dependencies are required")
	}
	return &PostStatement{statements: statements, now: now}, nil
}

// Execute stores one durable outcome without exposing statement contents in failures.
func (useCase *PostStatement) Execute(
	ctx context.Context,
	statement domain.BankStatement,
) (StatementReceipt, error) {
	if !validStatementIdentity(statement.Snapshot) {
		return StatementReceipt{}, domain.ErrStatementInvalid
	}
	instant := useCase.now().UTC()
	creationDate := time.Date(
		instant.Year(), instant.Month(), instant.Day(), 0, 0, 0, 0, time.UTC,
	)
	return useCase.statements.StoreStatement(ctx, statement, creationDate)
}

func validStatementIdentity(snapshot domain.StatementSnapshot) bool {
	if !domain.ValidStatementSourceName(snapshot.SourceName) ||
		len(snapshot.SHA256) != 64 {
		return false
	}
	for _, character := range snapshot.SHA256 {
		if (character < '0' || character > '9') &&
			(character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
