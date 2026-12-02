package testutil

import (
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
)

// WaitForJobs waits up to five seconds for a running queue to finish the
// jobs that match where (every job when none is given), and fails the test
// when it does not.
func WaitForJobs(t testing.TB, app core.App, where ...dbx.Expression) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if Count(t, app, jobs.Collection, where...) == 0 {
			return
		}
	}
	t.Fatal("the jobs did not finish")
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
