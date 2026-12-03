package files_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// Ports server/models/helpers/AttachmentHelper.test.ts.
func TestAttachmentHelper(t *testing.T) {
	t.Run("presetToAcl", func(t *testing.T) {
		t.Run("uses a private attachment ACL when S3 object ACLs are disabled", func(t *testing.T) {
			c := files.Config{DefaultACL: ""}
			c.WithDefaults()
			if c.ACL(files.PresetDocumentAttachment) != "private" || c.ACL(files.PresetAvatar) != "public-read" {
				t.Fatalf("ACLs %q, %q", c.ACL(files.PresetDocumentAttachment), c.ACL(files.PresetAvatar))
			}
		})
		t.Run("uses a configured attachment ACL", func(t *testing.T) {
			c := files.Config{DefaultACL: "public-read"}
			c.WithDefaults()
			if acl := c.ACL(files.PresetDocumentAttachment); acl != "public-read" {
				t.Fatalf("ACL %q", acl)
			}
		})
	})

	t.Run("getKey", func(t *testing.T) {
		t.Run("should return the correct key for a private attachment", func(t *testing.T) {
			if key := files.AttachmentKey("123", "test.png", "456"); key != "uploads/456/123/test.png" {
				t.Fatalf("key %q", key)
			}
		})
		t.Run("should return the correct key for a long file name", func(t *testing.T) {
			// Names are cut to fit PocketBase's temporary file names, which
			// add a suffix to the 255 bytes Node allows.
			want := "uploads/456/123/" + strings.Repeat("a", 255-len(".0123456789abcdef.tmp"))
			if key := files.AttachmentKey("123", strings.Repeat("a", 300), "456"); key != want {
				t.Fatalf("key %q", key)
			}
		})
		t.Run("should remove invalid characters from the key", func(t *testing.T) {
			// Unlike Node's "test/one.png", the name stays one segment, so it
			// cannot add directories to the key.
			if key := files.AttachmentKey("123", "test/../one.png", "456"); key != "uploads/456/123/test..one.png" {
				t.Fatalf("key %q", key)
			}
		})
	})

	// Node's cases that destroy the storage stream when the export is
	// aborted while it streams or opens are Storage.CopyContext's context
	// and deferred Close here.
	t.Run("addToArchive", func(t *testing.T) {
		e := newEnv(t)
		attachments, err := e.app.FindCachedCollectionByNameOrId("attachments")
		if err != nil {
			t.Fatal(err)
		}
		png := core.NewRecord(attachments)
		png.Set("key", "uploads/u/a/image.png")
		png.Set("contentType", "image/png")
		if err := e.storage.Store(png.GetString("key"), []byte("image-data")); err != nil {
			t.Fatal(err)
		}

		t.Run("should stream the attachment into the archive", func(t *testing.T) {
			var buf bytes.Buffer
			z := files.NewArchive(context.Background(), &buf, e.storage, e.app.Logger())
			if err := z.Attachment(png, "image.png"); err != nil {
				t.Fatal(err)
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			r, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
			if err != nil {
				t.Fatal(err)
			}
			if len(r.File) != 1 || r.File[0].Name != "image.png" {
				t.Fatalf("unexpected entries %v", r.File)
			}
			rc, err := r.File[0].Open()
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			if data, _ := io.ReadAll(rc); string(data) != "image-data" {
				t.Fatalf("entry is %q", data)
			}
		})
		t.Run("should not read from storage when the signal has already aborted", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			var buf bytes.Buffer
			if err := files.NewArchive(ctx, &buf, e.storage, e.app.Logger()).Attachment(png, "image.png"); !errors.Is(err, context.Canceled) || buf.Len() != 0 {
				t.Fatalf("err %v, %d bytes written", err, buf.Len())
			}
		})
	})
}
