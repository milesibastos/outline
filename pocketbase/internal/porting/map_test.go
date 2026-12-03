package porting

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// repoRoot is the repository root, three levels above this package.
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "server")); err != nil {
		t.Skip("the Node sources are not next to the Go module")
	}
	return root
}

// sourceFiles lists the files under dirs, as slash paths from root.
func sourceFiles(t *testing.T, root string, dirs ...string) []string {
	t.Helper()
	var files []string
	for _, dir := range dirs {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == "node_modules" || d.Name() == "build") {
				return filepath.SkipDir
			}
			if !d.IsDir() {
				rel, _ := filepath.Rel(root, path)
				files = append(files, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// alternatives returns, for each alternative of each {a,b} group in pattern,
// the pattern with that group replaced by the alternative. It returns nil for
// a pattern without braces.
func alternatives(pattern string) []string {
	var out []string
	for i := 0; i < len(pattern); i++ {
		if pattern[i] != '{' {
			continue
		}
		end := i + strings.IndexByte(pattern[i:], '}')
		for _, alt := range strings.Split(pattern[i+1:end], ",") {
			out = append(out, pattern[:i]+alt+pattern[end+1:])
		}
		i = end
	}
	return out
}

// TestMap keeps map.txt in step with the tree: every Node file has a rule,
// every rule but a broad todo default, and every {a,b} alternative of it,
// applies to some file, and every target exists.
func TestMap(t *testing.T) {
	root := repoRoot(t)
	m, err := Default()
	if err != nil {
		t.Fatal(err)
	}

	used := map[*Rule][]string{}
	for _, f := range sourceFiles(t, root, Roots...) {
		r := m.Lookup(f)
		if r == nil {
			t.Errorf("%s: no rule in map.txt; add one", f)
			continue
		}
		used[r] = append(used[r], candidates(f)...)
	}
	for _, r := range m.Rules {
		// A broad todo default (a top-level dir/**) may be left with nothing
		// to do once every file is triaged: it waits for new upstream files.
		// A todo rule for a subdirectory is still checked.
		if dir, ok := strings.CutSuffix(r.Pattern, "/**"); ok && r.Status == Todo && !strings.Contains(dir, "/") {
			continue
		}
		if len(used[r]) == 0 {
			t.Errorf("map.txt:%d: %s applies to no file (renamed upstream, or overridden by later rules)", r.Line, r.Pattern)
		}
		for _, alt := range alternatives(r.Pattern) {
			re, err := compile(alt)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(used[r], re.MatchString) {
				t.Errorf("map.txt:%d: %s in %s applies to no file (renamed upstream, or overridden by later rules)", r.Line, alt, r.Pattern)
			}
		}
		for _, target := range r.Targets {
			if _, err := os.Stat(filepath.Join(root, target)); err != nil {
				t.Errorf("map.txt:%d: target %s does not exist", r.Line, target)
			}
		}
		if r.Status.Actionable() && len(r.Targets) == 0 {
			t.Errorf("map.txt:%d: a %s rule needs a target", r.Line, r.Status)
		}
	}
}
