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
		"M", "server/commands/starCreator.ts",
		"A", "server/commands/starCreator.test.ts",
		"R087", "server/commands/starCreator.ts", "server/commands/starMaker.ts",
		"M", "server/routes/api/users/users.ts",
		"D", "server/storage/redis.ts",
		"M", "plugins/new/server/index.ts",
	}, "\x00") + "\x00")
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

func TestReportRenameIntoPort(t *testing.T) {
	m, err := porting.Parse(`
todo    server/**                                # F3
ported  server/commands/starCreator.ts           pocketbase/internal/repo
`)
	if err != nil {
		t.Fatal(err)
	}
	changes := parseNameStatus("R090\x00server/utils/star.ts\x00server/commands/starCreator.ts\x00")
	var b strings.Builder
	report(&b, m, changes, false)
	if !strings.Contains(b.String(), "## Reapply in the port (ported)") {
		t.Errorf("a rename into a ported file is reported as ported:\n%s", b.String())
	}
}

func TestParseNameStatusQuoting(t *testing.T) {
	changes := parseNameStatus("M\x00server/a\tb \"é\".ts\x00")
	if len(changes) != 1 || changes[0].path != "server/a\tb \"é\".ts" {
		t.Fatalf("parseNameStatus: %+v", changes)
	}
	if got := parseNameStatus(""); len(got) != 0 {
		t.Fatalf("empty output: %+v", got)
	}
}

func TestIsRange(t *testing.T) {
	for rev, want := range map[string]bool{
		"v1.2.0..v1.3.0": true,
		"a...b":          true,
		"HEAD^!":         true,
		"HEAD^-":         true,
		"v1.2.0":         false,
		"server/models":  false,
	} {
		if got := isRange(rev); got != want {
			t.Errorf("isRange(%q) = %v, want %v", rev, got, want)
		}
	}
}
