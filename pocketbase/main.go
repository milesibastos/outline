package main

import (
	"log"
	"os"
	"slices"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/plugins/migratecmd"
	"github.com/pocketbase/pocketbase/tools/osutils"

	"github.com/milesibastos/outline/pocketbase/checks"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collab"
	"github.com/milesibastos/outline/pocketbase/internal/collections"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/pgimport"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

func main() {
	app := pocketbase.New()

	// Enforce the CHECK constraints of Outline's schema, which collections
	// cannot express.
	checks.Register(app)

	// Automigrate only while running through "go run", so collection changes
	// made in the dashboard during development are written as migrations.
	migratecmd.MustRegister(app, app.RootCmd, migratecmd.Config{
		Automigrate: osutils.IsProbablyGoRun(),
	})

	authConfig := auth.ConfigFromEnv()
	auth.Register(app, authConfig)
	files.Register(app)
	collab.Register(app, collab.ConfigFromEnv(authConfig))

	// The API endpoint groups share one sidecar client, job queue and event
	// publisher, and their writes are audited once.
	deps := service.Deps{Auth: authConfig, SecretKey: os.Getenv("SECRET_KEY")}.WithDefaults(app)
	events.Register(app, deps.Events, slices.Concat(collections.Audited, documents.Audited)...)
	collections.Register(app, deps)
	documents.Register(app, deps)

	// Copies an existing Outline Postgres database into this one.
	app.RootCmd.AddCommand(pgimport.NewCommand(app))

	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}
