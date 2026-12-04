package cleanup

import (
	"context"
	"encoding/json"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// timedOut is the error stuck imports and file operations are given.
const timedOut = "Timed out"

// oldImportsPerRun is how many finished imports CleanupOldImportsTask
// clears the tasks of per run.
const oldImportsPerRun = 1000

// inJSON is an SQL condition that column is one of the ids of the JSON array
// bound as {:ids}.
func inJSON(column string) string {
	return "[[" + column + "]] IN (SELECT [[value]] FROM json_each({:ids}))"
}

// DeleteOldImportTasks is CleanupOldImportsTask: it deletes the import_tasks
// of up to 1000 imports, oldest first, that finished (completed, errored or
// canceled) more than a day before now, deleted imports included, and
// returns how many tasks it deleted.
//
// Unlike Outline, imports whose tasks are already gone are skipped, so the
// oldest thousand imports do not hold back the newer ones forever.
func DeleteOldImportTasks(ctx context.Context, app core.App, now time.Time) (int, error) {
	var ids []string
	err := app.DB().Select("id").From("imports").
		Where(dbx.In("state", "completed", "errored", "canceled")).
		AndWhere(dbx.NewExp("[[createdAt]] < {:cutoff}", dbx.Params{"cutoff": dateTime(now.AddDate(0, 0, -1))})).
		AndWhere(dbx.Exists(dbx.NewExp("SELECT 1 FROM {{import_tasks}} t WHERE [[t.importId]] = [[imports.id]]"))).
		OrderBy("createdAt", "id").
		Limit(oldImportsPerRun).
		Column(&ids)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	idsJSON, err := json.Marshal(ids)
	if err != nil {
		return 0, err
	}
	return deleteInBatches(ctx, app, "import_tasks", inJSON("importId"), dbx.Params{"ids": string(idsJSON)}, 0)
}

// ErrorTimedOutImports is ErrorTimedOutImportsTask: up to limit import tasks
// (no limit when 0) still created or in progress a day after they were
// created, oldest first, are marked errored ("Timed out") along with their
// imports. Tasks of canceled or deleted imports are left alone, and imports
// that already reached processed or a terminal state keep it. It returns how
// many imports it marked errored.
func ErrorTimedOutImports(app core.App, now time.Time, limit int) (int, error) {
	var imports int64
	err := app.RunInTransaction(func(tx core.App) error {
		// Select in the transaction that writes, so that a task that finished
		// or an import that was canceled meanwhile is not marked errored.
		var ids []string
		err := tx.DB().Select("t.id").From("import_tasks t").
			InnerJoin("imports i", dbx.NewExp("[[i.id]] = [[t.importId]] AND [[i.deletedAt]] = '' AND [[i.state]] != 'canceled'")).
			Where(dbx.In("t.state", "created", "in_progress")).
			AndWhere(dbx.NewExp("[[t.createdAt]] < {:cutoff}", dbx.Params{"cutoff": dateTime(now.Add(-24 * time.Hour))})).
			OrderBy("t.createdAt", "t.id").
			Limit(sqlLimit(limit)).
			Column(&ids)
		if err != nil || len(ids) == 0 {
			return err
		}
		idsJSON, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		params := dbx.Params{"ids": string(idsJSON), "state": "errored", "error": timedOut, "now": dateTime(now)}
		set := "SET [[state]] = {:state}, [[error]] = {:error}, [[updatedAt]] = {:now} WHERE "
		res, err := tx.DB().NewQuery("UPDATE {{imports}} " + set + "[[state]] IN ('created', 'in_progress') AND " +
			"[[id]] IN (SELECT DISTINCT [[importId]] FROM {{import_tasks}} WHERE " + inJSON("id") + ")").Bind(params).Execute()
		if err != nil {
			return err
		}
		if imports, err = res.RowsAffected(); err != nil {
			return err
		}
		_, err = tx.DB().NewQuery("UPDATE {{import_tasks}} " + set + inJSON("id")).Bind(params).Execute()
		return err
	})
	if err != nil {
		return 0, err
	}
	return int(imports), nil
}
