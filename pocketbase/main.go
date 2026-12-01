package main

import (
	"log"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/plugins/migratecmd"
	"github.com/pocketbase/pocketbase/tools/osutils"

	"github.com/milesibastos/outline/pocketbase/checks"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collab"
	"github.com/milesibastos/outline/pocketbase/internal/files"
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

	authCfg := auth.ConfigFromEnv()
	auth.Register(app, authCfg)
	files.Register(app)
	collab.Register(app, collab.ConfigFromEnv(authCfg))

	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}
