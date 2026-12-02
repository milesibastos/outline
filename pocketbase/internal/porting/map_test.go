package porting

import (
	"io/fs"
	"os"
	"path/filepath"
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

// TestMap keeps map.txt in step with the tree: every Node file has a rule,
// every rule applies to some file, and every target exists.
func TestMap(t *testing.T) {
	root := repoRoot(t)
	m, err := Default()
	if err != nil {
		t.Fatal(err)
	}

	used := map[*Rule]bool{}
	for _, f := range sourceFiles(t, root, Roots...) {
		r := m.Lookup(f)
		if r == nil {
			t.Errorf("%s: no rule in map.txt; add one", f)
			continue
		}
		used[r] = true
	}
	for _, r := range m.Rules {
		if !used[r] {
			t.Errorf("map.txt:%d: %s applies to no file (renamed upstream, or overridden by later rules)", r.Line, r.Pattern)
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
