package main

import (
	"log"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/plugins/migratecmd"
	"github.com/pocketbase/pocketbase/tools/osutils"

	"github.com/milesibastos/outline/pocketbase/checks"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/pgimport"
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

	mail.Register(app)
	auth.Register(app, auth.ConfigFromEnv())
	files.Register(app)

	// Copies an existing Outline Postgres database into this one.
	app.RootCmd.AddCommand(pgimport.NewCommand(app))

	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}
