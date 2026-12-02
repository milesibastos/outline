// Package porting maps the Node server's source files to the code that ports
// them, so that a change made upstream (github.com/outline/outline) can be
// reapplied where it now lives. The Node code stays in the repository as the
// reference for the Go server; map.txt says, for each Node path, whether it
// is ported and where to. cmd/upstream reads it to triage an upstream range.
//
// # map.txt
//
// Each line is a rule:
//
//	<status> <pattern> [<target>...] [# note]
//
// The pattern is a path from the repository root. "*" matches within one
// path segment, "**" matches any number of segments and "{a,b}" matches
// either alternative. When several rules match a path, the last one wins,
// as in .gitignore and CODEOWNERS: write broad rules first and the
// exceptions after them. A Node test (foo.test.ts) follows the rule of the
// file it tests (foo.ts, or foo.tsx).
//
// Targets are paths from the repository root to the Go packages or files
// (or the sidecar files) that hold the port. The note says what to watch
// for, and is printed with every file the rule matches.
//
// Statuses, in the order a sync handles them:
//
//   - ported: the Go port is complete; reapply the change in the targets,
//     and mirror changed Node tests in the Go tests.
//   - partial: part of the file is ported; reapply the change if it touches
//     that part (the note says which).
//   - kept: the code still runs as JavaScript (the web app, the editor, the
//     collaboration sidecar); the upstream merge brings the change, so check
//     that the targets still build and pass their tests.
//   - todo: not ported yet; nothing to reapply, as the port will start from
//     the merged code. The note names the roadmap task.
//   - dropped: no port by design, as PocketBase or SQLite replaces it
//     (Sequelize, Postgres, Redis, Bull plumbing); the note says what does.
//   - fork: Node code that only this fork has (the collaboration sidecar),
//     so upstream never changes it.
//
// Whoever ports a Node file moves its rule to ported or partial in the same
// pull request.
//
// # synced.txt
//
// synced.txt holds the upstream commit that the Node code in this
// repository was last synced to. Pull requests are squash merged, so the
// upstream history is not an ancestor of main and git merge-base cannot
// find this point. A sync merges upstream into its branch, reapplies the
// ported changes in Go and writes the new upstream commit here.
package porting

import (
	_ "embed"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Status is how far a Node path is ported.
type Status string

// The statuses, in the order a sync handles them.
const (
	Ported  Status = "ported"
	Partial Status = "partial"
	Kept    Status = "kept"
	Todo    Status = "todo"
	Dropped Status = "dropped"
	Fork    Status = "fork"
)

// Statuses lists every status in the order a sync handles them.
var Statuses = []Status{Ported, Partial, Kept, Todo, Dropped, Fork}

// Actionable reports whether a change under this status may need work in
// the port, which its rule's targets name.
func (s Status) Actionable() bool { return s == Ported || s == Partial }

// Roots are the directories that hold the Node server's sources, which the
// map covers.
var Roots = []string{"server", "plugins", "shared"}

// Rule is one line of the map.
type Rule struct {
	Line    int
	Status  Status
	Pattern string
	Targets []string
	Note    string

	re *regexp.Regexp
}

// Map is a parsed map.txt.
type Map struct {
	Rules []*Rule
}

//go:embed map.txt
var mapFile string

//go:embed synced.txt
var syncedFile string

// Synced returns the upstream commit the Node code was last synced to.
func Synced() string { return strings.TrimSpace(syncedFile) }

// Default returns the map in map.txt.
func Default() (*Map, error) { return Parse(mapFile) }

// Parse reads a map in the format of map.txt.
func Parse(src string) (*Map, error) {
	m := &Map{}
	for i, line := range strings.Split(src, "\n") {
		line, note, _ := strings.Cut(line, "#")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 2 {
			return nil, fmt.Errorf("line %d: want <status> <pattern> [<target>...]", i+1)
		}
		status := Status(fields[0])
		if !slices.Contains(Statuses, status) {
			return nil, fmt.Errorf("line %d: unknown status %q", i+1, fields[0])
		}
		re, err := compile(fields[1])
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		m.Rules = append(m.Rules, &Rule{
			Line: i + 1, Status: status, Pattern: fields[1], Targets: fields[2:],
			Note: strings.TrimSpace(note), re: re,
		})
	}
	return m, nil
}

// testSuffix matches the ".test" and extension in a Node test's file name.
var testSuffix = regexp.MustCompile(`\.test(\.[a-z]+)$`)

// sourceExts are the extensions a tested file may have: a foo.test.ts can
// test foo.tsx.
var sourceExts = []string{".ts", ".tsx", ".js", ".jsx"}

// IsTest reports whether path is a Node test file.
func IsTest(path string) bool { return testSuffix.MatchString(path) }

// Lookup returns the rule that applies to path: the last rule that matches
// it, or, for a test file, the file it tests. It returns nil when no rule
// matches.
func (m *Map) Lookup(path string) *Rule {
	paths := candidates(path)
	for i := len(m.Rules) - 1; i >= 0; i-- {
		for _, p := range paths {
			if m.Rules[i].re.MatchString(p) {
				return m.Rules[i]
			}
		}
	}
	return nil
}

// candidates returns the paths whose rule applies to path: path itself, or,
// for a test file, the file it tests with any source extension.
func candidates(path string) []string {
	loc := testSuffix.FindStringSubmatchIndex(path)
	if loc == nil {
		return []string{path}
	}
	stem := path[:loc[0]]
	paths := []string{stem + path[loc[2]:loc[3]]}
	for _, ext := range sourceExts {
		if p := stem + ext; p != paths[0] {
			paths = append(paths, p)
		}
	}
	return paths
}

// compile turns a pattern into an anchored regular expression.
func compile(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	inBraces := false
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			if strings.HasPrefix(pattern[i:], "**/") {
				b.WriteString("(?:.*/)?")
				i += 2
			} else if strings.HasPrefix(pattern[i:], "**") {
				b.WriteString(".*")
				i++
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '{':
			if inBraces {
				return nil, fmt.Errorf("pattern %q: nested braces", pattern)
			}
			inBraces = true
			b.WriteString("(?:")
		case '}':
			if !inBraces {
				return nil, fmt.Errorf("pattern %q: unmatched }", pattern)
			}
			inBraces = false
			b.WriteString(")")
		case ',':
			if inBraces {
				b.WriteString("|")
			} else {
				b.WriteString(",")
			}
		default:
			// Quote the byte, not string(c), which would re-encode each
			// byte of a multibyte UTF-8 character as a rune.
			b.WriteString(regexp.QuoteMeta(pattern[i : i+1]))
		}
	}
	if inBraces {
		return nil, fmt.Errorf("pattern %q: unclosed {", pattern)
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}
