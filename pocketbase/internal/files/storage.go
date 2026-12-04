package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/filesystem"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/filesystem/blob"
)

// ErrInvalidKey is returned for keys that are empty, absolute or contain
// "." or ".." segments.
var ErrInvalidKey = errors.New("invalid file key")

// Storage stores Outline's files, addressed by Outline storage keys, in
// PocketBase's filesystem. It is the Go counterpart of BaseStorage in the Node
// server: PocketBase's own storage settings decide whether files land on the
// local disk (pb_data/storage) or in S3, so there are no separate Local and S3
// implementations.
type Storage struct {
	app    core.App
	prefix string
}

// NewStorage returns a Storage that keeps files under prefix in app's
// filesystem.
func NewStorage(app core.App, prefix string) *Storage {
	return &Storage{app: app, prefix: prefix}
}

func (s *Storage) path(key string) (string, error) {
	if !validKey(key) {
		return "", fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	if s.prefix == "" {
		return key, nil
	}
	return s.prefix + "/" + key, nil
}

// withFS opens PocketBase's filesystem for the duration of fn.
func (s *Storage) withFS(key string, fn func(fs *filesystem.System, path string) error) error {
	path, err := s.path(key)
	if err != nil {
		return err
	}
	fs, err := s.app.NewFilesystem()
	if err != nil {
		return err
	}
	defer fs.Close()
	return fn(fs, path)
}

// Store writes content to key.
func (s *Storage) Store(key string, content []byte) error {
	return s.withFS(key, func(fs *filesystem.System, path string) error {
		return fs.Upload(content, path)
	})
}

// StoreReader streams r to key. When reading r fails, the write is aborted
// and any file already at key is kept.
func (s *Storage) StoreReader(key string, r io.Reader, contentType string) error {
	return s.withFS(key, func(fs *filesystem.System, path string) error {
		// Closing a writer commits what was written so far; cancelling its
		// context first makes the drivers discard it instead.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fs.SetContext(ctx)

		w, err := fs.NewWriter(path, &blob.WriterOptions{ContentType: contentType})
		if err != nil {
			return err
		}
		if _, err := io.Copy(w, r); err != nil {
			cancel()
			_ = w.Close()
			return err
		}
		return w.Close()
	})
}

// StoreMultipart writes an uploaded multipart file to key.
func (s *Storage) StoreMultipart(key string, fh *multipart.FileHeader) error {
	return s.withFS(key, func(fs *filesystem.System, path string) error {
		return fs.UploadMultipart(fh, path)
	})
}

// Read returns the whole file at key.
func (s *Storage) Read(key string) ([]byte, error) {
	var b bytes.Buffer
	if err := s.Copy(key, &b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Copy streams the file at key to w. A missing file is
// filesystem.ErrNotFound.
func (s *Storage) Copy(key string, w io.Writer) error {
	return s.CopyContext(context.Background(), key, w)
}

// CopyContext is Copy that stops reading the file once ctx is done, such as
// when the client of an export disconnects.
func (s *Storage) CopyContext(ctx context.Context, key string, w io.Writer) error {
	return s.withFS(key, func(fs *filesystem.System, path string) error {
		fs.SetContext(ctx)
		r, err := fs.GetReader(path)
		if err != nil {
			return err
		}
		defer r.Close()
		if _, err := io.Copy(w, r); err != nil {
			return err
		}
		return ctx.Err()
	})
}

// ErrTooLarge is returned by ReadAtMost for a file over its limit.
var ErrTooLarge = errors.New("file is too large")

// ReadAtMost returns the whole file at key, reading no more than limit
// bytes of it: a larger file is ErrTooLarge.
func (s *Storage) ReadAtMost(ctx context.Context, key string, limit int64) ([]byte, error) {
	var b bytes.Buffer
	err := s.withFS(key, func(fs *filesystem.System, path string) error {
		fs.SetContext(ctx)
		r, err := fs.GetReader(path)
		if err != nil {
			return err
		}
		defer r.Close()
		if _, err := io.Copy(&b, io.LimitReader(r, limit+1)); err != nil {
			return err
		}
		if int64(b.Len()) > limit {
			return ErrTooLarge
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Exists reports whether a file is stored at key.
func (s *Storage) Exists(key string) (bool, error) {
	var exists bool
	err := s.withFS(key, func(fs *filesystem.System, path string) (err error) {
		exists, err = fs.Exists(path)
		return err
	})
	return exists, err
}

// Size returns the size in bytes of the file at key.
func (s *Storage) Size(key string) (int64, error) {
	var size int64
	err := s.withFS(key, func(fs *filesystem.System, path string) error {
		attrs, err := fs.Attributes(path)
		if err != nil {
			return err
		}
		size = attrs.Size
		return nil
	})
	return size, err
}

// Move moves the file at from to to.
func (s *Storage) Move(from, to string) error {
	toPath, err := s.path(to)
	if err != nil {
		return err
	}
	return s.withFS(from, func(fs *filesystem.System, fromPath string) error {
		if err := fs.Copy(fromPath, toPath); err != nil {
			return err
		}
		return fs.Delete(fromPath)
	})
}

// Delete removes the file at key. A missing file is not an error.
func (s *Storage) Delete(key string) error {
	return s.withFS(key, func(fs *filesystem.System, path string) error {
		err := fs.Delete(path)
		if errors.Is(err, filesystem.ErrNotFound) {
			return nil
		}
		return err
	})
}

// Serve writes the file at key to res, honouring Range and conditional
// request headers. Headers already set on res are kept.
func (s *Storage) Serve(res http.ResponseWriter, req *http.Request, key, name string) error {
	return s.withFS(key, func(fs *filesystem.System, path string) error {
		return fs.Serve(res, req, path, name)
	})
}
