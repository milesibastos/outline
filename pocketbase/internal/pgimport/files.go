package pgimport

import (
	"io/fs"
	"os"
	"path/filepath"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// copyFiles copies every file under dir, Outline's local file storage, into
// PocketBase's filesystem under prefix. Outline's local storage keeps each
// file at its storage key relative to dir, so the relative path is the key.
// Files of attachments keep the attachment's content type.
func copyFiles(app core.App, dir, prefix string) (int, error) {
	contentTypes, err := attachmentContentTypes(app)
	if err != nil {
		return 0, err
	}
	storage := files.NewStorage(app, prefix)
	copied := 0
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := storage.StoreReader(key, f, contentTypes[key]); err != nil {
			return err
		}
		copied++
		return nil
	})
	return copied, err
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
// PocketBase's filesystem.
func missingFiles(app core.App, prefix string) ([]string, error) {
	var keys []string
	if err := app.DB().NewQuery("SELECT key FROM attachments ORDER BY key").Column(&keys); err != nil {
		return nil, err
	}
	storage := files.NewStorage(app, prefix)
	var missing []string
	for _, key := range keys {
		ok, err := storage.Exists(key)
		if err != nil || !ok {
			missing = append(missing, key)
		}
	}
	return missing, nil
}
