package documents

import (
	"bytes"
	"context"
	"encoding/base64"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Ports the inlineImage cases of server/models/helpers/HTMLHelper.test.ts.
// inlineCSS is the sidecar's (server/sidecar/emails.ts), where its Node
// tests run.
func TestHTMLHelperInlineImage(t *testing.T) {
	const id = "0b4f1c1e-0000-4000-8000-0000000000b1"
	app := testutil.App(t)
	storage := files.NewStorage(app, "")
	redirect := files.RedirectURL(id)
	image := `<p><img src="` + redirect + `"></p>`
	small := []byte("small image")

	// attachment stores data as the attachment's file.
	attachment := func(t *testing.T, contentType string, data []byte) *core.Record {
		t.Helper()
		a := core.NewRecord(core.NewBaseCollection("attachments"))
		a.Id = id
		a.Set("key", "uploads/u/"+id+"/file")
		a.Set("contentType", contentType)
		a.Set("size", len(data))
		if err := storage.Store(a.GetString("key"), data); err != nil {
			t.Fatal(err)
		}
		return a
	}
	inline := func(t *testing.T, html string, a *core.Record, inlined int) (string, bool) {
		t.Helper()
		uri, _, ok := inlineImage(context.Background(), storage, html, a, inlined)
		return uri, ok
	}

	t.Run("should inline a small single-referenced image as a data URI", func(t *testing.T) {
		uri, ok := inline(t, image, attachment(t, "image/png", small), 0)
		if want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(small); !ok || uri != want {
			t.Fatalf("uri %q, %v", uri, ok)
		}
	})
	t.Run("should not inline non-image attachments", func(t *testing.T) {
		if _, ok := inline(t, `<a href="`+redirect+`">file</a>`, attachment(t, "application/pdf", small), 0); ok {
			t.Fatal("inlined a pdf")
		}
	})
	t.Run("should not inline images larger than the maximum size", func(t *testing.T) {
		large := bytes.Repeat([]byte{0}, maxInlineImageSize+1)
		if _, ok := inline(t, image, attachment(t, "image/png", large), 0); ok {
			t.Fatal("inlined a large image")
		}

		// Node checks the buffer: a file larger than its recorded size.
		a := attachment(t, "image/png", large)
		a.Set("size", len(small))
		if _, ok := inline(t, image, a, 0); ok {
			t.Fatal("inlined an image whose file is larger than its recorded size")
		}
	})
	t.Run("should not inline images referenced more than once", func(t *testing.T) {
		if _, ok := inline(t, `<p><img src="`+redirect+`"><img src="`+redirect+`"></p>`, attachment(t, "image/png", small), 0); ok {
			t.Fatal("inlined an image referenced twice")
		}
	})
	t.Run("should not inline images past the total size limit", func(t *testing.T) {
		a := attachment(t, "image/png", small)
		if _, ok := inline(t, image, a, maxTotalInlineImageSize-len(small)); !ok {
			t.Fatal("expected an image that fits the total to be inlined")
		}
		if _, ok := inline(t, image, a, maxTotalInlineImageSize-len(small)+1); ok {
			t.Fatal("inlined an image past the total")
		}
	})
	t.Run("should not inline an empty buffer", func(t *testing.T) {
		// The record says the image has bytes, but its file is empty.
		a := attachment(t, "image/png", nil)
		a.Set("size", 10)
		if _, ok := inline(t, image, a, 0); ok {
			t.Fatal("inlined an empty image")
		}
	})
}
