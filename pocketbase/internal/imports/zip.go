package imports

// This file is the reading side of server/utils/ZipHelper.ts.

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// importError is FileImportError: a fault of the imported file, which
// running the task again cannot fix.
func importError(msg string) error {
	return &api.Error{Status: http.StatusBadRequest, ID: "import_error", Message: msg}
}

// maxZipEntries is ImportValidation.maxZipEntries.
const maxZipEntries = 250_000

// zipLimits are ZipWalkOptions: the most entries the archive may have, and
// the most bytes that may be read from it in all. Zero is no limit.
type zipLimits struct {
	MaxEntries   int
	MaxTotalSize int64
}

// zipEntry is a ZipEntryHandle.
type zipEntry struct {
	Name  string
	IsDir bool
	file  *zip.File
	walk  *zipWalk
}

type zipWalk struct {
	limits zipLimits
	read   int64
}

// Read is readBuffer: the entry's content, which fails when it is over
// maxSize bytes, or would take the bytes read from the archive over its
// limit.
func (e *zipEntry) Read(maxSize int64) ([]byte, error) {
	remaining := int64(math.MaxInt64)
	if e.walk.limits.MaxTotalSize > 0 {
		remaining = e.walk.limits.MaxTotalSize - e.walk.read
	}
	limit := min(maxSize, remaining)
	tooLarge := func() error {
		if maxSize <= remaining {
			return api.ValidationError("%s is too large - the maximum size is %s", e.Name, files.HumanBytes(maxSize))
		}
		return importError("The archive is too large when uncompressed - the maximum is " + files.HumanBytes(e.walk.limits.MaxTotalSize))
	}
	if int64(e.file.UncompressedSize64) > limit {
		return nil, tooLarge()
	}
	rc, err := e.file.Open()
	if err != nil {
		return nil, archiveError(err)
	}
	defer rc.Close()
	content, err := io.ReadAll(io.LimitReader(rc, min(limit, math.MaxInt64-1)+1))
	if err != nil {
		return nil, archiveError(err)
	}
	if int64(len(content)) > limit {
		return nil, tooLarge()
	}
	e.walk.read += int64(len(content))
	return content, nil
}

// archiveError is toArchiveError: a file system error as it is, and any
// other as an invalid archive.
func archiveError(err error) error {
	var pathErr *os.PathError
	var apiErr *api.Error
	if errors.As(err, &pathErr) || errors.As(err, &apiErr) {
		return err
	}
	return importError("The file is not a valid zip archive")
}

// invalidEntryName is yauzl's validateFileName: backslashes, absolute paths
// and ".." segments are refused.
var invalidEntryName = regexp.MustCompile(`\\|^[a-zA-Z]:|^/|(^|/)\.\.(/|$)`)

// walkZip is ZipHelper.walk over the zip archive at path: onEntry gets
// each entry in turn, apart from those with invalid names.
func walkZip(path string, limits zipLimits, onEntry func(e *zipEntry) error) error {
	r, err := zip.OpenReader(path)
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return archiveError(err)
	}
	defer r.Close()
	if limits.MaxEntries > 0 && len(r.File) > limits.MaxEntries {
		return importError("The archive contains too many files - the maximum is " + groupThousands(limits.MaxEntries))
	}
	w := &zipWalk{limits: limits}
	for _, f := range r.File {
		if invalidEntryName.MatchString(f.Name) {
			continue
		}
		if err := onEntry(&zipEntry{Name: f.Name, IsDir: strings.HasSuffix(f.Name, "/"), file: f, walk: w}); err != nil {
			return err
		}
	}
	return nil
}

// zipNode is a ZipTreeNode. Title is the name, without its extension for a
// file, with the encodings of files.SerializeFilename decoded.
type zipNode struct {
	Name      string
	Title     string
	PathInZip string
	Children  []*zipNode
}

// zipTree is ZipHelper.toFileTree: the archive's files and folders as a
// tree, without macOS metadata and hidden files. onFile, when set, gets
// each file with its node.
func zipTree(path string, limits zipLimits, onFile func(n *zipNode, e *zipEntry) error) (*zipNode, error) {
	root := &zipNode{}
	byPath := map[string]*zipNode{}
	resolve := func(name string) *zipNode {
		current, pathSoFar := root, ""
		found := false
		for _, segment := range strings.Split(name, "/") {
			if segment == "" || segment == "." {
				continue
			}
			if segment == "__MACOSX" || strings.HasPrefix(segment, ".") {
				return nil
			}
			if pathSoFar == "" {
				pathSoFar = segment
			} else {
				pathSoFar += "/" + segment
			}
			next, ok := byPath[pathSoFar]
			if !ok {
				next = &zipNode{Name: segment, Title: nodeTitle(segment), PathInZip: pathSoFar}
				current.Children = append(current.Children, next)
				byPath[pathSoFar] = next

				// A folder's name has no extension: "v1.2/" is titled
				// "v1.2", as its "v1.2.md" is.
				if current != root {
					current.Title = files.DeserializeFilename(current.Name)
				}
			}
			current, found = next, true
		}
		if !found {
			return nil
		}
		return current
	}
	err := walkZip(path, limits, func(e *zipEntry) error {
		n := resolve(e.Name)
		if n == nil || e.IsDir || onFile == nil {
			return nil
		}
		return onFile(n, e)
	})
	return root, err
}

// nodeTitle is the title of a zip node named name.
func nodeTitle(name string) string {
	return files.DeserializeFilename(strings.TrimSuffix(name, path.Ext(name)))
}

// normalizeZipPath is an entry name as a pathInZip: its segments joined
// with "/", without empty and "." segments.
func normalizeZipPath(name string) string {
	var segments []string
	for _, s := range strings.Split(name, "/") {
		if s != "" && s != "." {
			segments = append(segments, s)
		}
	}
	return strings.Join(segments, "/")
}

// groupThousands formats n as toLocaleString does in English.
func groupThousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// withStoredFile copies the stored file at key to a temporary file and
// calls fn with its path (FileStorage.getFileHandle).
func withStoredFile(ctx context.Context, storage *files.Storage, key string, fn func(path string) error) error {
	f, err := os.CreateTemp("", "import-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = storage.CopyContext(ctx, key, f)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", key, err)
	}
	return fn(f.Name())
}
