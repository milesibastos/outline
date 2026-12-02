package main

import (
	"strings"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/porting"
)

func TestReport(t *testing.T) {
	m, err := porting.Parse(`
todo    server/**                                # F3
ported  server/commands/starCreator.ts           pocketbase/internal/repo # the store
dropped server/storage/redis.ts                  # SQLite
`)
	if err != nil {
		t.Fatal(err)
	}
	changes := parseNameStatus(strings.Join([]string{
		"M\tserver/commands/starCreator.ts",
		"A\tserver/commands/starCreator.test.ts",
		"R087\tserver/commands/starCreator.ts\tserver/commands/starMaker.ts",
		"M\tserver/routes/api/users/users.ts",
		"D\tserver/storage/redis.ts",
		"M\tplugins/new/server/index.ts",
	}, "\n"))
	if len(changes) != 6 || changes[2].kind != "R" || changes[2].to != "server/commands/starMaker.ts" {
		t.Fatalf("parseNameStatus: %+v", changes)
	}

	var b strings.Builder
	report(&b, m, changes, false)
	want := `
## Reapply in the port (ported)

server/commands/starCreator.ts  [map.txt:3]
  port: pocketbase/internal/repo
  note: the store
  M server/commands/starCreator.ts
  A server/commands/starCreator.test.ts  (test)
  R server/commands/starCreator.ts -> server/commands/starMaker.ts

## No rule in internal/porting/map.txt: add one

  M plugins/new/server/index.ts

## Not ported yet: nothing to reapply (todo)

server/**  [map.txt:2]
  note: F3
  1 files

## No port by design (dropped)

server/storage/redis.ts  [map.txt:4]
  note: SQLite
  1 files
`
	if got := b.String(); got != want {
		t.Errorf("report:\n%s\nwant:\n%s", got, want)
	}

	b.Reset()
	report(&b, m, changes, true)
	if !strings.Contains(b.String(), "  M server/routes/api/users/users.ts\n") {
		t.Errorf("-v lists the files of todo rules:\n%s", b.String())
	}
}
