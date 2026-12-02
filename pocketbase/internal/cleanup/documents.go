package cleanup

import (
	"context"
	"slices"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// trashedDocumentsBatch is how many documents one transaction deletes, as
// EmptyTrashTask does, so the write lock is not held for the whole run.
const trashedDocumentsBatch = 100

// DeleteTrashedDocuments is CleanupDeletedDocumentsTask: it permanently
// deletes up to limit documents (templates and drafts included) that were
// moved to the trash more than 30 days before now, with
// documents.PermanentlyDelete, and returns how many it deleted.
func DeleteTrashedDocuments(ctx context.Context, app core.App, queue service.Enqueuer, now time.Time, limit int) (int, error) {
	var ids []string
	err := app.DB().Select("id").From("documents").
		Where(dbx.NewExp("[[deletedAt]] != '' AND [[deletedAt]] < {:cutoff}", dbx.Params{"cutoff": dateTime(now.AddDate(0, 0, -30))})).
		Limit(int64(limit)).
		Column(&ids)
	if err != nil {
		return 0, err
	}
	total := 0
	for batch := range slices.Chunk(ids, trashedDocumentsBatch) {
		n, err := documents.PermanentlyDelete(ctx, app, queue, batch)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}
