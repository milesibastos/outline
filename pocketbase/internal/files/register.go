// Package files ports Outline's file storage (server/storage/files and the
// attachments and files API routes) to PocketBase.
//
// Files are stored in PocketBase's filesystem under their Outline storage
// keys, so PocketBase's storage settings (local disk or S3) apply to them.
// Attachment metadata stays in the "attachments" collection, and the
// attachments.* and files.* endpoints keep the request and response shapes of
// the Node server so the existing web client can upload and download files.
package files

import (
	"errors"
	"os"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// Register wires Outline's file storage into app, configured from the
// environment. See RegisterWithConfig.
func Register(app core.App) *Storage {
	return RegisterWithConfig(app, ConfigFromEnv())
}

// RegisterWithConfig wires Outline's file storage into app:
//
//   - the attachments.list, attachments.create, attachments.delete,
//     attachments.redirect, files.create and files.get endpoints;
//   - removal of an attachment's file when its record is deleted;
//   - an hourly job that deletes expired attachments (imports expire after
//     24 hours), like CleanupExpiredAttachmentsTask.
//
// It returns the Storage so other ported features (exports, imports, avatars)
// can store files by key.
func RegisterWithConfig(app core.App, cfg Config) *Storage {
	cfg.withDefaults()
	storage := NewStorage(app, cfg.KeyPrefix)
	h := &handlers{app: app, cfg: cfg, storage: storage}

	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		if cfg.SecretKey == "" {
			se.App.Logger().Warn("SECRET_KEY is not set: attachment uploads and signed downloads will fail")
		}
		if os.Getenv("AWS_S3_UPLOAD_METHOD") == "put" {
			se.App.Logger().Warn(`AWS_S3_UPLOAD_METHOD="put" is not supported with PocketBase storage; uploads use "post"`)
		}
		// The web client reads the CSRF token from this cookie and sends it
		// with every change it makes through a session cookie.
		se.Router.Bind(api.AttachCSRFToken(cfg.SecretKey))
		h.bind(se.Router)
		return se.Next()
	})

	app.OnRecordAfterDeleteSuccess(attachmentsCollection).BindFunc(func(e *core.RecordEvent) error {
		key := e.Record.GetString("key")
		if err := storage.Delete(key); err != nil && !errors.Is(err, ErrInvalidKey) {
			e.App.Logger().Warn("Failed to delete attachment file", "key", key, "error", err)
		}
		return e.Next()
	})

	app.Cron().MustAdd("outlineCleanupExpiredAttachments", "15 * * * *", func() {
		if n, err := DeleteExpiredAttachments(app, time.Now(), 1000); err != nil {
			app.Logger().Error("Failed to delete expired attachments", "error", err, "deleted", n)
		}
	})

	return storage
}

// DeleteExpiredAttachments deletes up to limit attachments whose expiresAt is
// before now, along with their files, and returns how many it deleted.
func DeleteExpiredAttachments(app core.App, now time.Time, limit int) (int, error) {
	cutoff, err := types.ParseDateTime(now)
	if err != nil {
		return 0, err
	}
	var expired []*core.Record
	err = app.RecordQuery(attachmentsCollection).
		AndWhere(dbx.NewExp("[[expiresAt]] != '' AND [[expiresAt]] < {:now}", dbx.Params{"now": cutoff.String()})).
		Limit(int64(limit)).
		All(&expired)
	if err != nil {
		return 0, err
	}
	deleted := 0
	for _, rec := range expired {
		if err := app.Delete(rec); err != nil {
			return deleted, err
		}
		deleted++
	}
	return deleted, nil
}
