package present

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/cache"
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
	src, err := p.shareSource(ctx, d, c)
	if err != nil {
		return "", err
	}
	signed, err := p.signAttachments(content.AttachmentIDs(src.data), src.teamID, sign)
	if err != nil {
		return "", err
	}
	data, err := content.Public(src.data, content.PublicOptions{SignedURLs: signed})
	if err != nil {
		return "", err
	}
	text, err := p.Content.ProsemirrorToMarkdown(ctx, data, content.MarkdownOptions{CommonMark: true})
	if err != nil {
		return "", err
	}

	// The heading is written here rather than by the converter, which leaves
	// out an empty title that toMarkdown still heads the markdown with.
	title := src.title
	if isEmojiIcon(src.icon) {
		title = src.icon + " " + title
	}
	return "# " + title + "\n\n" + text, nil
}

// StaticHTML is renderShareContent for a share page that a bot reads: the
// document, or else the collection, as the static HTML article under its
// title, cached for its latest version for an hour, with the team's
// attachments signed by sign on each call.
func (p *Presenter) StaticHTML(ctx context.Context, d, c *core.Record, sign func(key string) (string, error)) (string, error) {
	model := cmp.Or(d, c)
	key := "share-content:" + model.Id + ":" + model.GetString("updatedAt")
	latest := "share-content-latest:" + model.Id

	// Concurrent requests for the key share the render, so it is not
	// canceled with the request that starts it. The sidecar client's
	// timeout bounds it.
	fillCtx := context.WithoutCancel(ctx)
	html, _, err := cache.GetOrSet(cache.Default, key, time.Hour, func() (string, bool, error) {
		src, err := p.shareSource(fillCtx, d, c)
		if err != nil {
			return "", false, err
		}
		html, err := p.Content.ProsemirrorToStaticHTML(fillCtx, src.data, content.HTMLOptions{Title: src.title, HeadingPrefix: src.headingPrefix})
		if err != nil || html == "" {
			return html, false, err
		}

		// The cache is in process memory, which Redis's eviction does not
		// bound, so the render of an older version is dropped once a newer
		// one is cached rather than kept for its hour.
		if prev, ok := cache.Default.Get(latest); ok && prev != key {
			if prevKey, ok := prev.(string); ok {
				cache.Default.Remove(prevKey)
			}
		}
		cache.Default.Set(latest, key, time.Hour)
		return html, true, nil
	})
	if err != nil {
		return "", err
	}
	return p.SignText(html, model.GetString("teamId"), sign)
}

// SignText is TextHelper.attachmentsToSignedUrls: the redirect URLs of the
// team's attachments in text replaced by their URLs signed by sign.
func (p *Presenter) SignText(text, teamID string, sign func(key string) (string, error)) (string, error) {
	signed, err := p.signAttachments(content.TextAttachmentIDs(text), teamID, sign)
	if err != nil {
		return "", err
	}
	return content.SignTextAttachments(text, signed), nil
}

// shareSource is what a share page renders of the document, or else the
// collection: its content (DocumentHelper.toProsemirror), title, icon,
// team and, for a document, heading prefix preference.
type shareSource struct {
	data                               content.Data
	title, icon, teamID, headingPrefix string
}

func (p *Presenter) shareSource(ctx context.Context, d, c *core.Record) (*shareSource, error) {
	if p.Content == nil {
		return nil, errors.New("present: no content converter")
	}
	if d == nil {
		raw, err := p.collectionData(ctx, c)
		if err != nil {
			return nil, err
		}
		return &shareSource{data: raw.(content.Data), title: c.GetString("name"), icon: c.GetString("icon"), teamID: c.GetString("teamId")}, nil
	}
	data, err := content.DocumentData(ctx, p.Content, records.JSON(d, "content"), d.GetString("state"), d.GetString("text"))
	if err != nil {
		return nil, err
	}
	return &shareSource{data: data, title: d.GetString("title"), icon: d.GetString("icon"), teamID: d.GetString("teamId"), headingPrefix: HeadingPrefix(d)}, nil
}

// HeadingPrefix is the document's headingPrefix preference, "" for none.
func HeadingPrefix(d *core.Record) string {
	prefs := map[string]any{}
	_ = d.UnmarshalJSONField("preferences", &prefs)
	prefix, _ := prefs["headingPrefix"].(string)
	return prefix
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
