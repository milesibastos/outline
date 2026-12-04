package cleanup_test

import (
	"context"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/cleanup"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

func TestDeleteOlderThan(t *testing.T) {
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })

	now := time.Now()
	insert := func(id string, age time.Duration) {
		t.Helper()
		created, _ := types.ParseDateTime(now.Add(-age))
		if _, err := app.NonconcurrentDB().Insert("events", dbx.Params{
			"id": id, "name": "documents.create", "createdAt": created.String(),
		}).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	year := 365 * 24 * time.Hour
	for i := 0; i < 5; i++ {
		insert("old"+string(rune('a'+i)), year+time.Duration(i+1)*time.Hour)
	}
	insert("new", time.Hour)
	cutoff, _ := types.ParseDateTime(now.Add(-year))

	// The limit caps one run; the oldest go first.
	n, err := cleanup.DeleteOlderThan(context.Background(), app, "events", "createdAt", cutoff, 3)
	if err != nil || n != 3 {
		t.Fatalf("first run: %d, %v", n, err)
	}
	if c, _ := app.CountRecords("events", dbx.HashExp{"id": "olde"}); c != 0 {
		t.Fatal("the oldest event was kept")
	}
	n, err = cleanup.DeleteOlderThan(context.Background(), app, "events", "createdAt", cutoff, 0)
	if err != nil || n != 2 {
		t.Fatalf("second run: %d, %v", n, err)
	}
	if c, _ := app.CountRecords("events"); c != 1 {
		t.Fatalf("%d events left, want the recent one", c)
	}
}
