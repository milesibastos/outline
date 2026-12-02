package porting

import (
	"regexp"
	"testing"
)

func TestPatterns(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"server/**", "server/a/b.ts", true},
		{"server/**", "plugins/a.ts", false},
		{"server/*.ts", "server/env.ts", true},
		{"server/*.ts", "server/models/User.ts", false},
		{"server/**/index.ts", "server/index.ts", true},
		{"server/**/index.ts", "server/a/b/index.ts", true},
		{"server/{a,b}.ts", "server/b.ts", true},
		{"server/{a,b}.ts", "server/c.ts", false},
		{"server/{a,b}.{ts,tsx}", "server/a.tsx", true},
		{"server/*Task.ts", "server/EmailTask.ts", true},
		{"server/a.ts", "server/aXts", false},
		{"server/?.ts", "server/a.ts", true},
		{"server/é.ts", "server/é.ts", true},
	}
	for _, c := range cases {
		re, err := compile(c.pattern)
		if err != nil {
			t.Fatal(err)
		}
		if got := re.MatchString(c.path); got != c.want {
			t.Errorf("%s ~ %s = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, src := range []string{
		"ported",
		"shipped server/**",
		"ported server/{a,b",
		"ported server/a}",
		"ported server/{a,{b}}",
	} {
		if _, err := Parse(src); err == nil {
			t.Errorf("Parse(%q) succeeded", src)
		}
	}
}

func TestLookup(t *testing.T) {
	m, err := Parse(`
# comment
todo    server/**                       # F3
ported  server/commands/starCreator.ts  pocketbase/internal/repo a/b # the store
partial server/helpers/Doc.tsx          pocketbase/internal/content
`)
	if err != nil {
		t.Fatal(err)
	}
	r := m.Lookup("server/commands/starCreator.ts")
	if r == nil || r.Status != Ported || r.Note != "the store" || len(r.Targets) != 2 || r.Line != 4 {
		t.Fatalf("starCreator.ts: %+v", r)
	}
	if r := m.Lookup("server/commands/starCreator.test.ts"); r == nil || r.Status != Ported {
		t.Fatalf("a test follows the file it tests: %+v", r)
	}
	if r := m.Lookup("server/helpers/Doc.test.ts"); r == nil || r.Status != Partial {
		t.Fatalf("a .test.ts follows the .tsx file it tests: %+v", r)
	}
	if r := m.Lookup("server/commands/pinCreator.ts"); r == nil || r.Status != Todo || r.Note != "F3" {
		t.Fatalf("the last matching rule wins: %+v", r)
	}
	if r := m.Lookup("plugins/x.ts"); r != nil {
		t.Fatalf("unmapped path: %+v", r)
	}
}

func TestSynced(t *testing.T) {
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(Synced()) {
		t.Fatalf("synced.txt holds %q, want a full commit id", Synced())
	}
}
