package main

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/cmd"
)

// servesHTTPS reads PocketBase's own serve flags, so this pins them: a
// renamed flag would otherwise wrap the listener in TLS twice.
func TestServesHTTPS(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"--http=0.0.0.0:3000"}, false},
		{[]string{"--http=0.0.0.0:80", "--https=0.0.0.0:443"}, true},
		{[]string{"outline.example.com"}, true},
	} {
		// app.Start adds the serve command, as here.
		app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
		serve := cmd.NewServeCommand(app, false)
		app.RootCmd.AddCommand(serve)
		if err := serve.ParseFlags(c.args); err != nil {
			t.Fatal(err)
		}
		if got := servesHTTPS(app); got != c.want {
			t.Errorf("serve %v: servesHTTPS = %v, want %v", c.args, got, c.want)
		}
	}
}
