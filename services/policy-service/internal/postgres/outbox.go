package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/igor-baiborodine/insurance-hub/services/policy-service/internal/application"
)

// PublishNext locks the oldest eligible pending intent, invokes publish while the lock is held,
// and marks the row only after broker acknowledgement. The query excludes every intent whose
// policy still has an earlier unpublished row, so concurrent publishers cannot overtake it. The
// relay budget bounds the whole transaction, and the query bound each statement. Only a relay
// that locked an intent is observed, so idle polling records no dependency calls.
func (s *Store) PublishNext(
	ctx context.Context,
	publish func(context.Context, application.EventIntent) error,
) (published bool, resultErr error) {
	if publish == nil {
		return false, errors.New("publish next Policy event: callback is required")
	}
	queryTimeout := s.settings.QueryTimeout
	resultErr = s.transaction(
		ctx,
		"",
		s.settings.RelayTimeout,
		func(ctx context.Context, tx Transaction) (relayErr error) {
			lockCtx, cancelLock := context.WithTimeout(ctx, queryTimeout)
			row, err := tx.queries.LockNextOutboxIntent(lockCtx)
			cancelLock()
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("lock next Policy event intent: %w", err)
			}
			ctx, finish := s.observe(ctx, "publish_event")
			defer func() { finish(ctx, callOutcome(relayErr)) }()
			if !row.IntentID.Valid {
				return errors.New(
					"read next Policy event intent: intent ID is missing",
				)
			}
			intent := application.EventIntent{
				ID:          row.IntentID.Bytes,
				Topic:       row.Topic,
				Key:         row.MessageKey,
				Payload:     row.Payload,
				TraceParent: row.TraceParent.String,
				TraceState:  row.TraceState.String,
			}
			if err := publish(ctx, intent); err != nil {
				return err
			}
			markCtx, cancelMark := context.WithTimeout(ctx, queryTimeout)
			defer cancelMark()
			updated, err := tx.queries.MarkOutboxIntentPublished(markCtx, row.ID)
			if err != nil {
				return fmt.Errorf("mark Policy event intent published: %w", err)
			}
			if updated != 1 {
				return errors.New(
					"mark Policy event intent published: row changed concurrently",
				)
			}
			published = true
			return nil
		},
	)
	return published, resultErr
}
