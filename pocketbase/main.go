// Command outline-pocketbase is the Go rewrite of Outline's server, built on
// PocketBase. For now it only carries Outline's schema as PocketBase
// collections; the API, auth and collaboration services follow.
package main

import (
	"log"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/plugins/migratecmd"
	"github.com/pocketbase/pocketbase/tools/osutils"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

func main() {
	app := pocketbase.New()

	// Automigrate only while running through "go run", so collection changes
	// made in the dashboard during development are written as migrations.
	migratecmd.MustRegister(app, app.RootCmd, migratecmd.Config{
		Automigrate: osutils.IsProbablyGoRun(),
	})

	auth.Register(app, auth.ConfigFromEnv())
	files.Register(app)

	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}
