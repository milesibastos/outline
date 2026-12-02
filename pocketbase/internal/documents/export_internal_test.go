package documents

import (
	"context"
	"net/url"
	"regexp"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// markdownRecorder is the stub sidecar, keeping the content it is asked to
// write as markdown.
type markdownRecorder struct {
	content.Stub
	converted []content.Data
}

func (m *markdownRecorder) ProsemirrorToMarkdown(ctx context.Context, data content.Data, opts content.MarkdownOptions) (string, error) {
	m.converted = append(m.converted, data)
	return m.Stub.ProsemirrorToMarkdown(ctx, data, opts)
}

func TestExportMarkdownSignsAttachmentURLs(t *testing.T) {
	const id = "0b4f1c1e-0000-4000-8000-0000000000a2"
	conv := &markdownRecorder{}
	cfg := files.Config{SecretKey: "secret", URL: "https://outline.test"}
	h := &handlers{deps: service.Deps{Content: conv, Files: &cfg}}

	a := core.NewRecord(core.NewBaseCollection("attachments"))
	a.Id = id
	a.Set("key", "uploads/u/"+id+"/notes.pdf")
	d := core.NewRecord(core.NewBaseCollection("documents"))
	data := content.Data(`{"type":"doc","content":[{"type":"attachment","attrs":{"href":"` + files.RedirectURL(id) + `"}}]}`)

	md, err := h.exportMarkdown(&service.Request{Ctx: context.Background()}, d, data, []*core.Record{a}, signedURLsExpiry(60))
	if err != nil {
		t.Fatal(err)
	}

	// An untitled document keeps its heading, as in Node.
	if md != "# \n\n" {
		t.Fatalf("unexpected markdown %q", md)
	}

	// The attachment's href is a files.get URL signed for its key.
	if len(conv.converted) != 1 {
		t.Fatalf("expected one conversion, got %d", len(conv.converted))
	}
	m := regexp.MustCompile(`"href":"https://outline\.test/api/files\.get\?sig=([^"]+)"`).FindStringSubmatch(string(conv.converted[0]))
	if m == nil {
		t.Fatalf("expected a signed href in %s", conv.converted[0])
	}
	sig, err := url.QueryUnescape(m[1])
	if err != nil {
		t.Fatal(err)
	}
	if key, err := cfg.VerifyDownload(sig); err != nil || key != a.GetString("key") {
		t.Fatalf("signature for %q, err %v", key, err)
	}
}

func TestSignedURLsExpiry(t *testing.T) {
	for _, c := range []struct {
		seconds float64
		want    time.Duration
	}{
		{0, 0},
		{-5, 0},
		{0.5, time.Second},
		{60, time.Minute},
		{90.5, 90*time.Second + 500*time.Millisecond},
	} {
		if got := signedURLsExpiry(c.seconds); got != c.want {
			t.Errorf("signedURLsExpiry(%v) = %v, want %v", c.seconds, got, c.want)
		}
	}

	// Numbers too large for a duration do not overflow into the past.
	if got := signedURLsExpiry(1e300); got <= 0 {
		t.Fatalf("signedURLsExpiry(1e300) = %v", got)
	}
}
