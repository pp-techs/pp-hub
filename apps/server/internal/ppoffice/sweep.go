package ppoffice

import (
	"context"
	"log/slog"
	"time"

	"github.com/nhatbui/pp-hub/apps/server/internal/store"
)

const sweepInterval = time.Minute

// RunDeletions deletes, in PP Office, the documents whose nodes were deleted
// permanently, until ctx ends.
func (c *Client) RunDeletions(ctx context.Context, q *store.Queries) {
	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		if err := c.SweepDeletions(ctx, q); err != nil {
			slog.WarnContext(ctx, "pp office deletion sweep failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// SweepDeletions handles one batch. A failed delete stays queued and is
// retried later.
func (c *Client) SweepDeletions(ctx context.Context, q *store.Queries) error {
	ids, err := q.ListDueOfficeDocDeletions(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := c.Delete(ctx, id); err != nil {
			slog.WarnContext(ctx, "pp office document not deleted", "doc", id, "err", err)
			if err := q.DeferOfficeDocDeletion(ctx, id); err != nil {
				return err
			}
			continue
		}
		if err := q.FinishOfficeDocDeletion(ctx, id); err != nil {
			return err
		}
	}
	return nil
}
