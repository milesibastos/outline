// Command outline-pocketbase is the Go rewrite of Outline's server, built on
// PocketBase. For now it only carries Outline's schema as PocketBase
// collections; the API, auth and collaboration services follow.
package main

import (
	"log"
	"os"
	"strings"

	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/plugins/migratecmd"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

func main() {
	app := pocketbase.New()

	// Automigrate only while running through "go run", so collection changes
	// made in the dashboard during development are written as migrations.
	isGoRun := strings.HasPrefix(os.Args[0], os.TempDir())
	migratecmd.MustRegister(app, app.RootCmd, migratecmd.Config{
		Automigrate: isGoRun,
	})

	auth.Register(app, auth.ConfigFromEnv())

	if err := app.Start(); err != nil {
		log.Fatal(err)
	}
}
