// Command upstream lists the Node files that changed in a range of upstream
// Outline (github.com/outline/outline) commits, grouped by where each one is
// ported in this repository, so a sync knows what to reapply in Go. The
// mapping is internal/porting/map.txt; see that package for its format.
//
// Fetch upstream, then run it from the module before merging:
//
//	git remote add upstream https://github.com/outline/outline   # once
//	git fetch upstream
//	go run ./cmd/upstream                       # <internal/porting/synced.txt>..upstream/main
//	go run ./cmd/upstream v1.2.0..v1.3.0        # any git diff range
//	go run ./cmd/upstream A..B server/models    # other paths than server, plugins and shared
//
// The report lists, in order: files whose port must be updated (ported),
// files whose port may need it (partial), files that no rule maps (add a
// rule to map.txt), and, as counts per rule, files that need nothing in Go
// (kept, todo, dropped, fork). -v lists those files too. Changed Node tests are
// marked "test": mirror them in the port's Go tests.
//
// A sync then merges upstream/main into its branch, reapplies the ported
// changes in Go and writes the upstream commit to internal/porting/synced.txt.
// After the merge, "go test ./internal/porting" checks that map.txt still
// covers every Node file and that no rule points at a renamed one.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/milesibastos/outline/pocketbase/internal/porting"
)

func main() {
	dir := flag.String("C", "", "repository to read (default: the one holding the current directory)")
	verbose := flag.Bool("v", false, "list the files of kept, todo, dropped and fork rules too")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: upstream [-C dir] [-v] [<range> [<path>...]]")
		flag.PrintDefaults()
	}
	flag.Parse()

	// flag stops at the first argument, so a later -v would be a path that
	// matches nothing and the report would be empty.
	for _, arg := range flag.Args() {
		if strings.HasPrefix(arg, "-") {
			fmt.Fprintf(os.Stderr, "upstream: %s: flags go before the range and paths\n", arg)
			flag.Usage()
			os.Exit(2)
		}
	}
	if err := run(os.Stdout, *dir, *verbose, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "upstream:", err)
		os.Exit(1)
	}
}

func run(w io.Writer, dir string, verbose bool, args []string) error {
	m, err := porting.Default()
	if err != nil {
		return err
	}
	if dir == "" {
		if dir, err = git(".", "rev-parse", "--show-toplevel"); err != nil {
			return err
		}
	}
	var rng string
	if len(args) > 0 {
		rng, args = args[0], args[1:]
		if !isRange(rng) {
			return fmt.Errorf("%s is not a range such as A..B: a single commit would be diffed against the working tree; give the range before any path", rng)
		}
	} else {
		// The synced commit only exists here once upstream is fetched, as
		// sync branches are squash merged.
		synced := porting.Synced()
		for _, rev := range []string{"upstream/main", synced} {
			if _, err := git(dir, "rev-parse", "--verify", "--quiet", rev+"^{commit}"); err != nil {
				return fmt.Errorf("%w\nfetch upstream first:\n\tgit remote add upstream https://github.com/outline/outline\n\tgit fetch upstream", err)
			}
		}
		rng = synced + "..upstream/main"
	}
	if len(args) == 0 {
		args = porting.Roots
	}
	out, err := git(dir, append([]string{"diff", "--name-status", "-z", "-M", rng, "--"}, args...)...)
	if err != nil {
		return err
	}
	changes := parseNameStatus(out)
	fmt.Fprintf(w, "Upstream changes in %s: %d Node files\n", rng, len(changes))
	report(w, m, changes, verbose)
	return nil
}

// isRange reports whether rev names a range of commits (A..B, A...B, A^!
// or A^-) rather than a single commit, which git diff would compare with
// the working tree.
func isRange(rev string) bool {
	return strings.Contains(rev, "..") || strings.HasSuffix(rev, "^!") || strings.Contains(rev, "^-")
}

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

// change is one entry of git diff --name-status.
type change struct {
	kind string // A, M, D, R...
	path string // the path upstream had before the change, for renames
	to   string // the new path of a rename or copy
}

func (c change) String() string {
	s := c.kind + " " + c.path
	if c.to != "" {
		s += " -> " + c.to
	}
	if porting.IsTest(c.path) {
		s += "  (test)"
	}
	return s
}

// parseNameStatus parses the output of git diff --name-status -z: a status,
// then one path, or two for a rename or copy, each ending in a NUL. Unlike
// the line format, -z leaves paths with special characters unquoted.
func parseNameStatus(out string) []change {
	f := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	var changes []change
	for i := 0; i+1 < len(f); i += 2 {
		if f[i] == "" {
			break
		}
		c := change{kind: f[i][:1], path: f[i+1]}
		if (c.kind == "R" || c.kind == "C") && i+2 < len(f) {
			c.to = f[i+2]
			i++
		}
		changes = append(changes, c)
	}
	return changes
}

// section is one part of the report: the rules of a status, or the files
// no rule maps (status "").
type section struct {
	status porting.Status
	title  string
}

// sections are the report's parts, in the order a sync handles them.
var sections = []section{
	{porting.Ported, "Reapply in the port (ported)"},
	{porting.Partial, "Check whether the change touches the ported part (partial)"},
	{"", "No rule in internal/porting/map.txt: add one"},
	{porting.Kept, "Kept in JavaScript: the merge brings it; build and test the targets (kept)"},
	{porting.Todo, "Not ported yet: nothing to reapply (todo)"},
	{porting.Dropped, "No port by design (dropped)"},
	{porting.Fork, "Only in this fork (fork)"},
}

// report prints the changes grouped by section and rule. A rename is
// looked up by its old path, which is the one map.txt names, unless no rule
// maps it or its new path falls under a ported or partial rule and the old
// one does not. Files are listed for the sections that may need work, and
// counted per rule for the others unless verbose.
func report(w io.Writer, m *porting.Map, changes []change, verbose bool) {
	byRule := map[*porting.Rule][]change{}
	var unmapped []change
	for _, c := range changes {
		r := m.Lookup(c.path)
		if c.to != "" {
			to := m.Lookup(c.to)
			if r == nil || (to != nil && to.Status.Actionable() && !r.Status.Actionable()) {
				r = to
			}
		}
		if r == nil {
			unmapped = append(unmapped, c)
			continue
		}
		byRule[r] = append(byRule[r], c)
	}

	for _, sec := range sections {
		if sec.status == "" {
			if len(unmapped) > 0 {
				fmt.Fprintf(w, "\n## %s\n\n", sec.title)
				for _, c := range unmapped {
					fmt.Fprintf(w, "  %s\n", c)
				}
			}
			continue
		}
		header := false
		for _, r := range m.Rules {
			files := byRule[r]
			if r.Status != sec.status || len(files) == 0 {
				continue
			}
			if !header {
				fmt.Fprintf(w, "\n## %s\n", sec.title)
				header = true
			}
			fmt.Fprintf(w, "\n%s  [map.txt:%d]\n", r.Pattern, r.Line)
			if len(r.Targets) > 0 {
				fmt.Fprintf(w, "  port: %s\n", strings.Join(r.Targets, " "))
			}
			if r.Note != "" {
				fmt.Fprintf(w, "  note: %s\n", r.Note)
			}
			if !verbose && !sec.status.Actionable() {
				fmt.Fprintf(w, "  %d files\n", len(files))
				continue
			}
			for _, c := range files {
				fmt.Fprintf(w, "  %s\n", c)
			}
		}
	}
}
