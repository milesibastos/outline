package cleanup

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// fileOperationExpiryDays is FileOperation.expiryDays: exports and imports
// are kept this long.
const fileOperationExpiryDays = 15

// ErrorTimedOutFileOperations is ErrorTimedOutFileOperationsTask: up to limit
// (no limit when 0) file operations still creating or uploading 12 hours
// after they were created are marked errored ("Timed out"). Like Outline's
// save without hooks, it writes with SQL. It returns how many it marked.
func ErrorTimedOutFileOperations(app core.App, now time.Time, limit int) (int, error) {
	sub := "SELECT [[id]] FROM {{file_operations}} WHERE [[deletedAt]] = '' AND [[state]] IN ('creating', 'uploading') " +
		"AND [[createdAt]] < {:cutoff} LIMIT {:limit}"
	res, err := app.NonconcurrentDB().NewQuery(
		"UPDATE {{file_operations}} SET [[state]] = 'error', [[error]] = {:error}, [[updatedAt]] = {:now} WHERE [[id]] IN (" + sub + ")",
	).Bind(dbx.Params{
		"error": timedOut, "now": dateTime(now), "cutoff": dateTime(now.Add(-12 * time.Hour)), "limit": sqlLimit(limit),
	}).Execute()
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ExpireFileOperations is CleanupExpiredFileOperationsTask: up to limit file
// operations (no limit when 0) created more than 15 days before now and not
// yet expired have their file deleted and are marked expired
// (FileOperation.expire). It returns how many it expired.
func ExpireFileOperations(ctx context.Context, app core.App, storage *files.Storage, now time.Time, limit int) (int, error) {
	var ops []struct {
		ID  string `db:"id"`
		Key string `db:"key"`
	}
	err := app.DB().Select("id", "key").From("file_operations").
		Where(dbx.NewExp("[[deletedAt]] = '' AND [[state]] != 'expired' AND [[createdAt]] < {:cutoff}",
			dbx.Params{"cutoff": dateTime(now.AddDate(0, 0, -fileOperationExpiryDays))})).
		Limit(sqlLimit(limit)).
		All(&ops)
	if err != nil || len(ops) == 0 {
		return 0, err
	}
	var ids []string
	for _, op := range ops {
		if err := ctx.Err(); err != nil {
			return 0, err
		}

		// Outline throws on retryable errors, so the operation stays
		// unexpired and the next run deletes its file again. Errors cannot be
		// told apart here, so only an invalid key, which no retry fixes, lets
		// the operation expire with its file left behind.
		if op.Key != "" {
			if err := storage.Delete(op.Key); err != nil && !errors.Is(err, files.ErrInvalidKey) {
				app.Logger().Warn("Failed to delete an expired file operation's file", "key", op.Key, "error", err)
				continue
			}
		}
		ids = append(ids, op.ID)
	}
	if len(ids) == 0 {
		return 0, nil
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
