package pgimport

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// filesRoot resolves Outline's local file storage folder, following a
// symbolic link, as filepath.WalkDir would not, and checks that it is a
// folder.
func filesRoot(dir string) (string, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder", dir)
	}
	return resolved, nil
}

// copyFiles copies every file under dir, Outline's local file storage, into
// PocketBase's filesystem under prefix. Outline's local storage keeps each
// file at its storage key relative to dir, so the relative path is the key.
// Files of attachments keep the attachment's content type.
//
// The records are already in when it runs, so a file or folder that cannot
// be copied does not stop it: it is returned in failed, and the rest are
// copied.
func copyFiles(app core.App, dir, prefix string) (copied int, failed []string, err error) {
	contentTypes, err := attachmentContentTypes(app)
	if err != nil {
		return 0, nil, err
	}
	storage := files.NewStorage(app, prefix)
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == dir {
				return err
			}
			failed = append(failed, err.Error())
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if err := copyFile(storage, path, key, contentTypes[key]); err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", key, err))
			return nil
		}
		copied++
		return nil
	})
	return copied, failed, err
}

func copyFile(storage *files.Storage, path, key, contentType string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return storage.StoreReader(key, f, contentType)
}

func attachmentContentTypes(app core.App) (map[string]string, error) {
	var rows []struct {
		Key         string `db:"key"`
		ContentType string `db:"contentType"`
	}
	if err := app.DB().NewQuery("SELECT key, contentType FROM attachments").All(&rows); err != nil {
		return nil, err
	}
	types := make(map[string]string, len(rows))
	for _, r := range rows {
		types[r.Key] = r.ContentType
	}
	return types, nil
}

// missingFiles returns the attachment keys with no file under prefix in
// PocketBase's filesystem. A key that is not a valid storage key counts as
// missing; other storage errors are returned.
func missingFiles(app core.App, prefix string) ([]string, error) {
	var keys []string
	if err := app.DB().NewQuery("SELECT key FROM attachments ORDER BY key").Column(&keys); err != nil {
		return nil, err
	}
	storage := files.NewStorage(app, prefix)
	var missing []string
	for _, key := range keys {
		ok, err := storage.Exists(key)
		if err != nil && !errors.Is(err, files.ErrInvalidKey) {
			return nil, fmt.Errorf("attachment %s: %w", key, err)
		}
		if !ok {
			missing = append(missing, key)
		}
	}
	return missing, nil
}
