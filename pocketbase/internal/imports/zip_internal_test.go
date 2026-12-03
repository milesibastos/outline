package imports

// Mirrors the toFileTree and walk tests of server/utils/ZipHelper.test.ts.
// Archives held in memory are written to files first.

import (
	"archive/zip"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// writeZip writes the entries, in order, to a zip file and returns its path.
func writeZip(t *testing.T, entries ...[2]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for _, e := range entries {
		fw, err := w.Create(e[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte(e[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// expectImportError fails unless err is an import error with the message.
func expectImportError(t *testing.T, err error, message string) {
	t.Helper()
	var apiErr *api.Error
	if !errors.As(err, &apiErr) || apiErr.ID != "import_error" || !strings.Contains(apiErr.Message, message) {
		t.Fatalf("err = %v, want an import error with %q", err, message)
	}
}

func childNames(n *zipNode) []string {
	var names []string
	for _, c := range n.Children {
		names = append(names, c.Name)
	}
	return names
}

func TestZipTreeBuildsANestedTreeWithNormalizedPaths(t *testing.T) {
	root, err := zipTree(writeZip(t, [2]string{"Collection/sub/page.md", "# hi"}, [2]string{"Collection/other.md", "other"}), zipLimits{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(root.Children) != 1 || root.Children[0].Name != "Collection" || root.Children[0].PathInZip != "Collection" {
		t.Fatalf("root = %v", childNames(root))
	}
	collection := root.Children[0]
	names := childNames(collection)
	slices.Sort(names)
	if !slices.Equal(names, []string{"other.md", "sub"}) {
		t.Fatalf("children = %v", names)
	}
	sub := collection.Children[slices.IndexFunc(collection.Children, func(n *zipNode) bool { return n.Name == "sub" })]
	if sub.Children[0].PathInZip != "Collection/sub/page.md" {
		t.Fatalf("pathInZip = %q", sub.Children[0].PathInZip)
	}
}

func TestZipTreeNormalizesDotSlashEntries(t *testing.T) {
	root, err := zipTree(writeZip(t, [2]string{"./Collection/page.md", "body"}), zipLimits{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(root.Children) != 1 || root.Children[0].Name != "Collection" || root.Children[0].Children[0].PathInZip != "Collection/page.md" {
		t.Fatalf("root = %v", childNames(root))
	}
}

func TestZipTreeFiltersMacOSMetadataAndDotfiles(t *testing.T) {
	root, err := zipTree(writeZip(t,
		[2]string{"__MACOSX/Collection/page.md", "junk"},
		[2]string{"Collection/.DS_Store", "junk"},
		[2]string{"Collection/page.md", "body"},
	), zipLimits{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(root.Children) != 1 || !slices.Equal(childNames(root.Children[0]), []string{"page.md"}) {
		t.Fatalf("root = %v", childNames(root))
	}
}

func TestZipTreeCallsOnFileWithAReadableEntry(t *testing.T) {
	seen := map[string]string{}
	_, err := zipTree(writeZip(t, [2]string{"Collection/page.md", "hello world"}, [2]string{"Collection/image.png", "binary"}), zipLimits{},
		func(n *zipNode, e *zipEntry) error {
			if !strings.HasSuffix(n.Name, ".md") {
				return nil
			}
			data, err := e.Read(100)
			seen[n.PathInZip] = string(data)
			return err
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen["Collection/page.md"] != "hello world" {
		t.Fatalf("seen = %v", seen)
	}
}

func TestZipTreeRejectsReadsOverTheMaxSize(t *testing.T) {
	_, err := zipTree(writeZip(t, [2]string{"Collection/page.md", "hello world"}), zipLimits{}, func(_ *zipNode, e *zipEntry) error {
		_, err := e.Read(10)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "Collection/page.md is too large") {
		t.Fatalf("err = %v", err)
	}
}

func TestZipWalkReadsEveryFile(t *testing.T) {
	contents := map[string]string{}
	err := walkZip(writeZip(t, [2]string{"Collection/page.md", "hello world"}, [2]string{"Collection/image.png", "binary"}), zipLimits{},
		func(e *zipEntry) error {
			data, err := e.Read(1024)
			contents[e.Name] = string(data)
			return err
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(contents) != 2 || contents["Collection/page.md"] != "hello world" || contents["Collection/image.png"] != "binary" {
		t.Fatalf("contents = %v", contents)
	}
}

func TestZipWalkRejectsAnArchiveWithTooManyEntries(t *testing.T) {
	called := false
	err := walkZip(writeZip(t, [2]string{"a.md", "a"}, [2]string{"b.md", "b"}, [2]string{"c.md", "c"}), zipLimits{MaxEntries: 2},
		func(*zipEntry) error { called = true; return nil })
	expectImportError(t, err, "The archive contains too many files - the maximum is 2")
	if called {
		t.Fatal("onEntry was called")
	}
}

func TestZipWalkRejectsReadsOverTheTotalSize(t *testing.T) {
	err := walkZip(writeZip(t, [2]string{"a.md", strings.Repeat("x", 600)}, [2]string{"b.md", strings.Repeat("x", 600)}), zipLimits{MaxTotalSize: 1024},
		func(e *zipEntry) error {
			_, err := e.Read(1024)
			return err
		})
	expectImportError(t, err, "too large when uncompressed")
}

func TestZipWalkDoesNotCountSkippedEntries(t *testing.T) {
	err := walkZip(writeZip(t, [2]string{"a.md", strings.Repeat("x", 600)}, [2]string{"b.png", strings.Repeat("x", 600)}), zipLimits{MaxTotalSize: 1024},
		func(e *zipEntry) error {
			if !strings.HasSuffix(e.Name, ".md") {
				return nil
			}
			_, err := e.Read(1024)
			return err
		})
	if err != nil {
		t.Fatal(err)
	}
}

func TestZipWalkRejectsAFileThatIsNotAZip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.zip")
	if err := os.WriteFile(path, []byte("not a zip file"), 0o600); err != nil {
		t.Fatal(err)
	}
	expectImportError(t, walkZip(path, zipLimits{}, func(*zipEntry) error { return nil }), "The file is not a valid zip archive")
}

func TestZipWalkRejectsCorruptCompressedData(t *testing.T) {
	path := writeZip(t, [2]string{"page.md", strings.Repeat("hello world ", 100)})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// An invalid deflate block type follows the local header of the entry.
	data[30+len("page.md")] = 0xff
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	err = walkZip(path, zipLimits{}, func(e *zipEntry) error {
		_, err := e.Read(4096)
		return err
	})
	expectImportError(t, err, "The file is not a valid zip archive")
}

func TestZipWalkKeepsFileSystemErrors(t *testing.T) {
	err := walkZip("/does/not/exist.zip", zipLimits{}, func(*zipEntry) error { return nil })
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v", err)
	}
}
