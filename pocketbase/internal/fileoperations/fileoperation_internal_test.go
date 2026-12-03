package fileoperations

import (
	"path"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Ports the getExportKey cases of server/models/FileOperation.test.ts.
// createExport is tested through collections.export and export_all
// (collections.TestFileOperationCreateExport). findByPk's cases test
// Sequelize options (a where that overrides the id, rejectOnEmpty) that
// the Go lookups by id do not have.
func TestFileOperationGetExportKey(t *testing.T) {
	t.Run("should write to the uploads bucket", func(t *testing.T) {
		teamID := uuid.NewString()
		key := exportKey("My Collection", teamID, "outline-markdown")
		if !regexp.MustCompile(`^uploads/` + teamID + `/[^/]+/My Collection-export\.markdown\.zip$`).MatchString(key) {
			t.Fatalf("unexpected key %q", key)
		}
	})
	t.Run("should truncate a long name", func(t *testing.T) {
		key := exportKey(strings.Repeat("a", 255), uuid.NewString(), "outline-markdown")
		if len(key) > 255 || !strings.HasSuffix(key, "/"+strings.Repeat("a", 100)+"-export.markdown.zip") {
			t.Fatalf("unexpected key %q", key)
		}
	})
	t.Run("should not allow the name to traverse to another bucket", func(t *testing.T) {
		key := exportKey("../../../public/"+uuid.NewString()+"/"+uuid.NewString()+"/x", uuid.NewString(), "outline-markdown")
		if len(strings.Split(key, "/")) != 4 || !strings.HasPrefix(path.Clean(key), "uploads/") {
			t.Fatalf("unexpected key %q", key)
		}
	})
}
