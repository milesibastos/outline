package cleanup

import (
	"context"
	"encoding/json"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// fileOperationExpiryDays is FileOperation.expiryDays: exports and imports
// are kept this long.
const fileOperationExpiryDays = 15

// ErrorTimedOutFileOperations is ErrorTimedOutFileOperationsTask: up to limit
// file operations still creating or uploading 12 hours after they were
// created are marked errored ("Timed out"). Like Outline's save without
// hooks, it writes with SQL. It returns how many it marked.
func ErrorTimedOutFileOperations(app core.App, now time.Time, limit int) (int, error) {
	sub := "SELECT [[id]] FROM {{file_operations}} WHERE [[deletedAt]] = '' AND [[state]] IN ('creating', 'uploading') " +
		"AND [[createdAt]] < {:cutoff} LIMIT {:limit}"
	res, err := app.NonconcurrentDB().NewQuery(
		"UPDATE {{file_operations}} SET [[state]] = 'error', [[error]] = {:error}, [[updatedAt]] = {:now} WHERE [[id]] IN (" + sub + ")",
	).Bind(dbx.Params{
		"error": timedOut, "now": dateTime(now), "cutoff": dateTime(now.Add(-12 * time.Hour)), "limit": limit,
	}).Execute()
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ExpireFileOperations is CleanupExpiredFileOperationsTask: up to limit file
// operations created more than 15 days before now and not yet expired have
// their file deleted and are marked expired (FileOperation.expire). It
// returns how many it expired.
func ExpireFileOperations(ctx context.Context, app core.App, storage *files.Storage, now time.Time, limit int) (int, error) {
	var ops []struct {
		ID  string `db:"id"`
		Key string `db:"key"`
	}
	err := app.DB().Select("id", "key").From("file_operations").
		Where(dbx.NewExp("[[deletedAt]] = '' AND [[state]] != 'expired' AND [[createdAt]] < {:cutoff}",
			dbx.Params{"cutoff": dateTime(now.AddDate(0, 0, -fileOperationExpiryDays))})).
		Limit(int64(limit)).
		All(&ops)
	if err != nil || len(ops) == 0 {
		return 0, err
	}
	ids := make([]string, len(ops))
	for i, op := range ops {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		ids[i] = op.ID
		// A file that cannot be deleted is left behind, as in Outline; the
		// operation still expires so that it is not downloaded again.
		if op.Key != "" {
			if err := storage.Delete(op.Key); err != nil {
				app.Logger().Warn("Failed to delete an expired file operation's file", "key", op.Key, "error", err)
			}
		}
	}
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return 0, err
	}
	res, err := app.NonconcurrentDB().NewQuery(
		"UPDATE {{file_operations}} SET [[state]] = 'expired', [[updatedAt]] = {:now} WHERE " + inJSON("id"),
	).Bind(dbx.Params{"ids": string(idsJSON), "now": dateTime(now)}).Execute()
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}
