package present

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/records"
)

// SignedURLExpiry is how long the attachment URLs in public content work
// (signedUrls: Hour.seconds).
const SignedURLExpiry = time.Hour

// PublicOptions present a document or collection to a viewer of a share
// who cannot read it (the isPublic option).
type PublicOptions struct {
	// ShareID is the root share's id, under which internal links move.
	ShareID string

	// IncludeUpdatedAt keeps updatedAt (share.showLastUpdated).
	IncludeUpdatedAt bool

	// SignURL signs a storage key for SignedURLExpiry, so attachments load
	// without a session.
	SignURL func(key string) (string, error)

	// BacklinkIDs are included as backlinkIds when set: the documents of
	// the shared tree that link to the document.
	BacklinkIDs []string
}

// PublicDocument is presentDocument with isPublic: the fields a share
// shows, with content prepared by publicData. Fields that only members
// see are left out.
func (p *Presenter) PublicDocument(ctx context.Context, d *core.Record, opts PublicOptions) (map[string]any, error) {
	data, err := content.DocumentData(ctx, p.Content, records.JSON(d, "content"), d.GetString("state"), d.GetString("text"))
	if err != nil {
		return nil, err
	}
	if data, err = p.publicData(data, d.GetString("teamId"), opts, "comment"); err != nil {
		return nil, err
	}
	path := documentPath(d)
	res := map[string]any{
		"id":               d.Id,
		"url":              path,
		"path":             path,
		"urlId":            d.GetString("urlId"),
		"title":            d.GetString("title"),
		"icon":             Nullable(d.GetString("icon")),
		"color":            Nullable(d.GetString("color")),
		"tasks":            map[string]int{"completed": 0, "total": 0},
		"language":         Nullable(d.GetString("language")),
		"createdAt":        Time(d.GetDateTime("createdAt")),
		"publishedAt":      Time(d.GetDateTime("publishedAt")),
		"archivedAt":       Time(d.GetDateTime("archivedAt")),
		"deprecatedReason": Nullable(d.GetString("deprecatedReason")),
		"deletedAt":        Time(d.GetDateTime("deletedAt")),
		"collaboratorIds":  []string{},
		"ownerIds":         []string{},
		"revision":         d.GetInt("revisionCount"),
		"stateGeneration":  d.GetInt("stateGeneration"),
		"fullWidth":        d.GetBool("fullWidth"),
		"preferences":      JSON(d, "preferences"),
	}
	if opts.IncludeUpdatedAt {
		res["updatedAt"] = Time(d.GetDateTime("updatedAt"))
	}
	if opts.BacklinkIDs != nil {
		res["backlinkIds"] = opts.BacklinkIDs
	}
	if p.asData() {
		res["data"] = data
	}
	if !p.asData() {
		if res["text"], err = p.Content.ProsemirrorToMarkdown(ctx, data, content.MarkdownOptions{}); err != nil {
			return nil, err
		}
	}
	views, err := p.lastViews([]string{d.Id})
	if err != nil {
		return nil, err
	}
	if at, ok := views[d.Id]; ok {
		res["lastViewedAt"] = at
	}
	if s := d.GetString("summary"); s != "" {
		res["summary"] = s
	}
	return res, nil
}

// PublicCollection is presentCollection with isPublic.
func (p *Presenter) PublicCollection(ctx context.Context, c *core.Record, opts PublicOptions) (map[string]any, error) {
	res := map[string]any{
		"id":        c.Id,
		"url":       collectionPath(c),
		"urlId":     c.GetString("urlId"),
		"name":      c.GetString("name"),
		"sort":      JSON(c, "sort"),
		"icon":      Nullable(c.GetString("icon")),
		"color":     Nullable(c.GetString("color")),
		"createdAt": Time(c.GetDateTime("createdAt")),
	}
	if opts.IncludeUpdatedAt {
		res["updatedAt"] = Time(c.GetDateTime("updatedAt"))
	}
	if p.asData() {
		data, err := p.collectionData(ctx, c)
		if err != nil {
			return nil, err
		}
		if res["data"], err = p.publicData(data.(content.Data), c.GetString("teamId"), opts); err != nil {
			return nil, err
		}
	} else {
		res["description"] = Nullable(c.GetString("description"))
	}
	return res, nil
}

// publicData is DocumentHelper.toJSON with signedUrls, internalUrlBase and
// removeMarks: the team's attachments get signed URLs and internal links
// stay inside the share.
func (p *Presenter) publicData(data content.Data, teamID string, opts PublicOptions, removeMarks ...string) (content.Data, error) {
	signed, err := p.signAttachments(content.AttachmentIDs(data), teamID, opts.SignURL)
	if err != nil {
		return nil, err
	}
	return content.Public(data, content.PublicOptions{
		SignedURLs:      signed,
		InternalURLBase: "/s/" + opts.ShareID,
		RemoveMarks:     removeMarks,
	})
}

// signAttachments returns signed URLs for the team's attachments among ids.
func (p *Presenter) signAttachments(ids []string, teamID string, sign func(string) (string, error)) (map[string]string, error) {
	if len(ids) == 0 || sign == nil {
		return nil, nil
	}
	var attachments []*core.Record
	err := p.App.RecordQuery("attachments").
		AndWhere(dbx.In("id", list.ToInterfaceSlice(list.ToUniqueStringSlice(ids))...)).
		AndWhere(dbx.HashExp{"teamId": teamID}).
		All(&attachments)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(attachments))
	for _, a := range attachments {
		if out[a.Id], err = sign(a.GetString("key")); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// PublicMarkdown is DocumentHelper.toMarkdown with includeTitle, signedUrls
// and commonMark for a share page: the document, or else the collection, as
// CommonMark under its title (after its emoji icon), with the team's
// attachments signed by sign.
func (p *Presenter) PublicMarkdown(ctx context.Context, d, c *core.Record, sign func(key string) (string, error)) (string, error) {
	if p.Content == nil {
		return "", errors.New("present: no content converter")
	}
	var data content.Data
	var title, icon, teamID string
	if d != nil {
		var err error
		if data, err = content.DocumentData(ctx, p.Content, records.JSON(d, "content"), d.GetString("state"), d.GetString("text")); err != nil {
			return "", err
		}
		title, icon, teamID = d.GetString("title"), d.GetString("icon"), d.GetString("teamId")
	} else {
		raw, err := p.collectionData(ctx, c)
		if err != nil {
			return "", err
		}
		data, title, icon, teamID = raw.(content.Data), c.GetString("name"), c.GetString("icon"), c.GetString("teamId")
	}
	signed, err := p.signAttachments(content.AttachmentIDs(data), teamID, sign)
	if err != nil {
		return "", err
	}
	if data, err = content.Public(data, content.PublicOptions{SignedURLs: signed}); err != nil {
		return "", err
	}
	text, err := p.Content.ProsemirrorToMarkdown(ctx, data, content.MarkdownOptions{CommonMark: true})
	if err != nil {
		return "", err
	}

	// The heading is written here rather than by the converter, which leaves
	// out an empty title that toMarkdown still heads the markdown with.
	if isEmojiIcon(icon) {
		title = icon + " " + title
	}
	return "# " + title + "\n\n" + text, nil
}

// Summary is Document.getSummary: the document's summary, or else the first
// line of its text, after the title line for a document from before
// versions. It is "" when the text cannot be converted.
func (p *Presenter) Summary(ctx context.Context, d *core.Record) string {
	if v := d.GetString("summary"); v != "" {
		return v
	}
	if p.Content == nil {
		return ""
	}
	data, err := content.DocumentData(ctx, p.Content, records.JSON(d, "content"), d.GetString("state"), d.GetString("text"))
	if err != nil {
		return ""
	}
	text, err := p.Content.ProsemirrorToPlainText(ctx, data)
	if err != nil {
		return ""
	}
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	i := 1
	if d.GetInt("version") != 0 {
		i = 0
	}
	if i < len(lines) {
		return lines[i]
	}
	return ""
}
