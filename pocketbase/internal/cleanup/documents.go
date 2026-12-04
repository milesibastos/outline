package cleanup

import (
	"context"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// trashedDocumentsBatch is how many documents one transaction deletes, as
// EmptyTrashTask does, so the write lock is not held for the whole run.
const trashedDocumentsBatch = 100

// DeleteTrashedDocuments is CleanupDeletedDocumentsTask: it permanently
// deletes up to limit documents (no limit when 0, templates and drafts
// included) that were moved to the trash more than 30 days before now, with
// documents.PermanentlyDelete, and returns how many it deleted.
func DeleteTrashedDocuments(ctx context.Context, app core.App, queue service.Enqueuer, now time.Time, limit int) (int, error) {
	trashed := dbx.NewExp("[[deletedAt]] != '' AND [[deletedAt]] < {:cutoff}", dbx.Params{"cutoff": dateTime(now.AddDate(0, 0, -30))})
	total := 0
	for limit <= 0 || total < limit {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		batch := trashedDocumentsBatch
		if limit > 0 {
			batch = min(batch, limit-total)
		}

		// Each batch is selected in the transaction that deletes it, so that a
		// document restored and trashed again meanwhile keeps its 30 days.
		n := 0
		err := app.RunInTransaction(func(tx core.App) error {
			var ids []string
			err := tx.DB().Select("id").From("documents").Where(trashed).Limit(int64(batch)).Column(&ids)
			if err != nil || len(ids) == 0 {
				return err
			}
			n, err = documents.PermanentlyDelete(ctx, tx, queue, ids)
			return err
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < batch {
			break
		}
	}
	return total, nil
}
