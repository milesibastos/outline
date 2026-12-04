package migrations

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
)

// _jobs and _kv replace what Outline keeps in Redis: Bull's job queues
// (internal/jobs) and short-lived keys such as verification codes and logout
// tokens (internal/kv). Both are system collections with no API rules, so
// only superusers see them, in the dashboard.
func init() {
	m.Register(func(app core.App) error {
		jobs := core.NewBaseCollection("_jobs")
		jobs.System = true
		jobs.Fields.Add(
			&core.TextField{Name: "queue", Required: true},
			&core.TextField{Name: "name", Required: true},
			&core.JSONField{Name: "payload"},
			&core.SelectField{Name: "status", Required: true, MaxSelect: 1, Values: []string{"pending", "running", "failed"}},
			&core.NumberField{Name: "priority", OnlyInt: true},
			// key de-duplicates queued jobs, like Bull's jobId.
			&core.TextField{Name: "key"},
			&core.NumberField{Name: "attempts", OnlyInt: true},
			&core.DateField{Name: "runAt", Required: true},
			&core.TextField{Name: "lastError"},
			&core.AutodateField{Name: "created", OnCreate: true},
			&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
		)
		// The next due job of a queue is found by status, then priority.
		jobs.AddIndex("idx__jobs_claim", false, "`queue`, `status`, `priority`, `runAt`", "")
		jobs.AddIndex("idx__jobs_key", true, "`name`, `key`", "`key` != '' AND `status` IN ('pending', 'running')")
		if err := app.Save(jobs); err != nil {
			return err
		}

		kv := core.NewBaseCollection("_kv")
		kv.System = true
		kv.Fields.Add(
			&core.TextField{Name: "key", Required: true},
			&core.TextField{Name: "value"},
			&core.DateField{Name: "expiresAt"},
		)
		kv.AddIndex("idx__kv_key", true, "`key`", "")
		kv.AddIndex("idx__kv_expiresAt", false, "`expiresAt`", "")
		return app.Save(kv)
	}, func(app core.App) error {
		for _, name := range []string{"_jobs", "_kv"} {
			c, err := app.FindCollectionByNameOrId(name)
			if err != nil {
				return err
			}
			// System collections cannot be deleted through app.Delete.
			c.System = false
			if err := app.Delete(c); err != nil {
				return err
			}
		}
		return nil
	})
}
