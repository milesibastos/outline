package files_test

import (
	"strings"
	"testing"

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
			// Names are cut a little shorter than Node's 255 bytes, to fit
			// PocketBase's temporary file names (TestAttachmentKey).
			key := files.AttachmentKey("123", strings.Repeat("a", 300), "456")
			name, ok := strings.CutPrefix(key, "uploads/456/123/")
			if !ok || len(name) > 255 || len(name) < 200 || strings.Trim(name, "a") != "" {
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

	// addToArchive's cases are in TestArchive.
}
