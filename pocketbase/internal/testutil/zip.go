package testutil

import (
	"archive/zip"
	"bytes"
	"io"
	"maps"
	"slices"
	"testing"
)

// Unzip returns the entries of a zip response by name.
func Unzip(t *testing.T, res Response) map[string]string {
	t.Helper()
	if ct := res.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("expected a zip, got %q: %s", ct, res.Body.String())
	}
	z, err := zip.NewReader(bytes.NewReader(res.Body.Bytes()), int64(res.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, file := range z.File {
		r, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil {
			t.Fatal(err)
		}
		out[file.Name] = string(b)
	}
	return out
}

// EntryNames returns the sorted names of zip entries.
func EntryNames(entries map[string]string) []string { return slices.Sorted(maps.Keys(entries)) }
