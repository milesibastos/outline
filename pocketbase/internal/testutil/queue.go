package testutil

import (
	"fmt"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
)

// WaitForJobs waits up to five seconds for a running queue to finish the
// jobs that match where (every job when none is given), and fails the test
// when it does not, or as soon as one of them has failed for good, with
// the errors of the jobs left.
func WaitForJobs(t testing.TB, app core.App, where ...dbx.Expression) {
	t.Helper()
	failed := append([]dbx.Expression{dbx.HashExp{"status": jobs.StatusFailed}}, where...)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if Count(t, app, jobs.Collection, where...) == 0 {
			return
		}
		if Count(t, app, jobs.Collection, failed...) > 0 {
			break
		}
	}
	t.Fatalf("the jobs did not finish: %s", leftJobs(t, app, where))
}

// leftJobs describes the jobs that match where: their names, statuses and
// last errors.
func leftJobs(t testing.TB, app core.App, where []dbx.Expression) string {
	t.Helper()
	var left []struct {
		Name      string `db:"name"`
		Status    string `db:"status"`
		LastError string `db:"lastError"`
	}
	q := app.DB().Select("name", "status", "lastError").From(jobs.Collection)
	for _, w := range where {
		q.AndWhere(w)
	}
	if err := q.All(&left); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%+v", left)
}

// EnableEmail turns SMTP on and registers EmailTask on a queue that never
// runs, so scheduled emails stay in the jobs table for the test to read.
func EnableEmail(t testing.TB, app core.App) {
	t.Helper()
	settings := app.Settings()
	settings.SMTP.Enabled = true
	settings.SMTP.Host = "smtp.example.com"
	settings.SMTP.Port = 587
	if err := app.Save(settings); err != nil {
		t.Fatal(err)
	}
	mail.Register(app, jobs.New(app, jobs.Config{}))
}
