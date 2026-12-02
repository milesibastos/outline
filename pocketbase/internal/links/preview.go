package links

import (
	"context"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// The document previews of urls.unfurl: DocumentHelper.getAnchorContent,
// getPreviewImage and Document.getSummary, on a document's ProseMirror
// content.

// preview returns the summary and thumbnail of a document unfurl: the
// section under the anchor's heading or the document's summary, and its
// first large image, signed for readers of a public share.
func (u *unfurler) preview(ctx context.Context, app core.App, doc *core.Record, anchor string, signed bool) (summary, thumbnail string, err error) {
	var root pmNode
	if raw := doc.GetString("content"); raw != "" && raw != "null" {
		if err := json.Unmarshal([]byte(raw), &root); err != nil {
			return "", "", err
		}
	}
	if anchor != "" {
		if summary, err = u.sectionMarkdown(ctx, root, anchor); err != nil {
			return "", "", err
		}
	}
	if summary == "" {
		if summary, err = u.summary(ctx, doc); err != nil {
			return "", "", err
		}
	}
	thumbnail = previewImage(root)
	if thumbnail != "" && signed {
		thumbnail, err = u.signAttachments(app, thumbnail, doc.GetString("teamId"))
	}
	return summary, thumbnail, err
}

// summary is Document.getSummary: the stored summary, or a line of the
// document's plain text.
func (u *unfurler) summary(ctx context.Context, doc *core.Record) (string, error) {
	if s := doc.GetString("summary"); s != "" {
		return s, nil
	}
	text, err := u.content.ProsemirrorToPlainText(ctx, content.Data(doc.GetString("content")))
	if err != nil {
		return "", err
	}
	lines := slices.DeleteFunc(strings.Split(text, "\n"), func(s string) bool { return s == "" })
	i := 1
	if doc.GetInt("version") != 0 {
		i = 0
	}
	if i < len(lines) {
		return lines[i], nil
	}
	return "", nil
}

// pmNode is a ProseMirror node of a document's content.
type pmNode struct {
	Type    string          `json:"type"`
	Text    string          `json:"text,omitempty"`
	Attrs   map[string]any  `json:"attrs,omitempty"`
	Content []pmNode        `json:"content,omitempty"`
	Marks   json.RawMessage `json:"marks,omitempty"`
}

func (n pmNode) textContent() string {
	if n.Type == "text" {
		return n.Text
	}
	var b strings.Builder
	for _, c := range n.Content {
		b.WriteString(c.textContent())
	}
	return b.String()
}

// sectionMarkdown is DocumentHelper.getAnchorContent: the markdown of the
// top-level heading the anchor names and what follows it up to the next
// heading of the same or a higher level, or "" when there is none.
func (u *unfurler) sectionMarkdown(ctx context.Context, root pmNode, anchor string) (string, error) {
	id := strings.TrimPrefix(anchor, "#")
	if decoded, err := url.PathUnescape(id); err == nil {
		id = decoded
	}
	if id == "" {
		return "", nil
	}
	// Nested headings (eg. in tables) affect the numbering of duplicates,
	// so every heading is visited, but a section can only start at a
	// top-level one.
	var slugger urls.HeadingSlugger
	start := -1
	var walk func(n pmNode)
	walk = func(n pmNode) {
		for _, c := range n.Content {
			if c.Type == "heading" {
				slugger.Slug(c.textContent())
			}
			walk(c)
		}
	}
	for i, child := range root.Content {
		if child.Type == "heading" {
			if slugger.Slug(child.textContent()) == id {
				start = i
				break
			}
			continue
		}
		walk(child)
	}
	if start < 0 {
		return "", nil
	}
	level := headingLevel(root.Content[start])
	section := []pmNode{root.Content[start]}
	for _, child := range root.Content[start+1:] {
		if child.Type == "heading" && headingLevel(child) <= level {
			break
		}
		section = append(section, child)
	}
	data, err := json.Marshal(pmNode{Type: "doc", Content: section})
	if err != nil {
		return "", err
	}
	return u.content.ProsemirrorToMarkdown(ctx, data, "")
}

func headingLevel(n pmNode) float64 {
	level, _ := n.Attrs["level"].(float64)
	return level
}

// previewImage is DocumentHelper.getPreviewImage: the source of the first
// image larger than previewImageMinSize both ways.
func previewImage(n pmNode) string {
	if n.Type == "image" {
		src, _ := n.Attrs["src"].(string)
		width, wOK := n.Attrs["width"].(float64)
		height, hOK := n.Attrs["height"].(float64)
		if src != "" && wOK && hOK && width > previewImageMinSize && height > previewImageMinSize {
			return src
		}
	}
	for _, c := range n.Content {
		if src := previewImage(c); src != "" {
			return src
		}
	}
	return ""
}

// attachmentRedirect is attachmentRedirectRegex.
var attachmentRedirect = regexp.MustCompile(`(?i)/api/attachments\.redirect\?id=([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)

// signAttachments is TextHelper.attachmentsToSignedUrls: the redirect URLs
// of the team's attachments in text replaced by signed URLs, valid for an
// hour.
func (u *unfurler) signAttachments(app core.App, text, teamID string) (string, error) {
	var ids []any
	for _, m := range attachmentRedirect.FindAllStringSubmatch(text, -1) {
		ids = append(ids, strings.ToLower(m[1]))
	}
	if len(ids) == 0 {
		return text, nil
	}
	var attachments []*core.Record
	err := app.RecordQuery("attachments").
		AndWhere(dbx.In("id", ids...)).AndWhere(dbx.HashExp{"teamId": teamID}).
		All(&attachments)
	if err != nil {
		return "", err
	}
	for _, a := range attachments {
		signed, err := u.files.SignedURL(a.GetString("key"), time.Hour)
		if err != nil {
			return "", err
		}
		text = strings.ReplaceAll(text, "/api/attachments.redirect?id="+a.Id, signed)
	}
	return text, nil
}
