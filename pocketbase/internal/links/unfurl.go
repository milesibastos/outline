package links

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/shares"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// maxAvatarDisplay is MAX_AVATAR_DISPLAY: the group members an unfurl shows.
const maxAvatarDisplay = 6

// previewImageMinSize is the smallest width and height of a preview image.
const previewImageMinSize = 100

// unfurler serves urls.unfurl, for signed-in users and, for public share
// URLs, anonymous ones.
type unfurler struct {
	cfg     auth.Config
	files   files.Config
	content content.Converter
}

// mentionURL matches the mention:// URLs of parseMentionUrl: an optional
// mention id, the type and the model id (a uuid, a date or a datetime).
var (
	mentionURL3 = regexp.MustCompile(`^mention://([a-z0-9-]+)/([a-z_]+)/([a-z0-9-]+(?:T\d{2}:\d{2})?)$`)
	mentionURL2 = regexp.MustCompile(`^mention://([a-z_]+)/([a-z0-9-]+(?:T\d{2}:\d{2})?)$`)
)

var mentionTypes = []string{"user", "document", "collection", "group", "issue", "pull_request", "project", "url", "date"}

// parseMention is parseMentionUrl.
func parseMention(raw string) (id, mentionType, modelID string) {
	if m := mentionURL3.FindStringSubmatch(raw); m != nil {
		return m[1], m[2], m[3]
	}
	if m := mentionURL2.FindStringSubmatch(raw); m != nil {
		return "", m[1], m[2]
	}
	return "", "", ""
}

// isValidMention is ValidateURL.isValidMentionUrl.
func isValidMention(raw string) bool {
	if !isURL(raw) {
		return false
	}
	id, mentionType, modelID := parseMention(raw)
	_, idOK := urls.CanonicalUUID(id)
	_, modelOK := urls.CanonicalUUID(modelID)
	return (id == "" || idOK) && slices.Contains(mentionTypes, mentionType) && modelOK
}

// pathSegment is the segment after name in raw's path, as parseShareIdFromUrl
// and parseDocumentSlug read it.
func pathSegment(raw, name string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	parts := strings.Split(u.EscapedPath(), "/")
	if i := slices.Index(parts, name); i >= 0 && i+1 < len(parts) {
		return parts[i+1]
	}
	return ""
}

// shareIDFromURL is parseShareIdFromUrl: the id after /s/, without a
// trailing format such as ".md".
func shareIDFromURL(raw string) string {
	id, _, _ := strings.Cut(pathSegment(raw, "s"), ".")
	return id
}

// readUnfurl validates urls.unfurl's body (UrlsUnfurlSchema).
func readUnfurl(b api.Body) (raw, documentID string, err error) {
	if raw, err = b.Required("url"); err != nil {
		return "", "", err
	}
	if u, err := url.Parse(raw); err != nil || u.Scheme == "" {
		return "", "", api.ValidationError("url: Invalid URL")
	}
	mention := strings.HasPrefix(strings.ToLower(raw), "mention:")
	if mention && !isValidMention(raw) || !mention && !isURL(raw) {
		return "", "", api.ValidationError("url: Must be a valid url")
	}
	if documentID, err = b.String("documentId"); err != nil {
		return "", "", err
	}
	if uuid, slug := urls.ParseID(documentID); documentID != "" && uuid == "" && slug == "" {
		return "", "", api.ValidationError("documentId: must be uuid or url slug")
	}
	if mention && documentID == "" {
		if !b.Set("documentId") {
			return "", "", api.ValidationError("body: documentId required")
		}
		return "", "", api.ValidationError("Document ID is required to unfurl a mention")
	}
	return raw, documentID, nil
}

func (u *unfurler) serve(e *core.RequestEvent) error {
	b, err := api.ReadBody(e)
	if err != nil {
		return err
	}
	raw, documentID, err := readUnfurl(b)
	if err != nil {
		return err
	}
	parsed, _ := url.Parse(raw)
	anchor := ""
	if parsed.Fragment != "" {
		anchor = "#" + parsed.EscapedFragment()
	}
	ctx := e.Request.Context()

	var actor *policy.Actor
	if user, team := auth.CurrentUser(e); user != nil {
		actor = policy.NewActor(user, team)
	}
	// A url may point at this installation without matching the URL
	// setting when the team is on a custom domain or hosted subdomain.
	isTeamURL := urls.IsInternal(u.cfg.URL, raw) || actor != nil && auth.IsTeamURL(u.cfg, actor.Team, raw)

	// Public share URLs, which need no session.
	if isTeamURL {
		if shareID := shareIDFromURL(raw); shareID != "" {
			return u.share(e, actor, shareID, raw, anchor)
		}
	}

	if actor == nil {
		return api.AuthenticationError("Authentication required")
	}
	if parsed.Scheme == "mention" {
		return u.mention(e, actor, raw, documentID)
	}

	// Internal documents.
	if isTeamURL {
		slug := pathSegment(raw, "doc")
		if slug == "" {
			return e.NoContent(http.StatusNoContent)
		}
		d, err := service.FindDocument(e.App, actor, slug)
		if err != nil {
			return err
		}
		if d == nil || !policy.CanDocument(actor, "read", d) {
			return e.NoContent(http.StatusNoContent)
		}
		doc := d.Record
		summary, thumbnail, err := u.preview(ctx, e.App, doc, anchor, false)
		if err != nil {
			return err
		}
		activity, err := lastActivity(e.App, doc, actor.User)
		if err != nil {
			return err
		}
		docURL := urls.DocumentPath(doc.GetString("title"), doc.GetString("urlId")) + anchor
		return api.OK(e, present.UnfurlDocument(doc, docURL, summary, thumbnail, activity))
	}

	// External resources are unfurled by plugins, none of which the Go
	// server has yet.
	return e.NoContent(http.StatusNoContent)
}

func (u *unfurler) share(e *core.RequestEvent, actor *policy.Actor, shareID, raw, anchor string) error {
	// teamId is only passed for slugs, so shares of other teams can unfurl.
	teamID := ""
	if _, ok := urls.CanonicalUUID(shareID); !ok {
		if actor != nil {
			teamID = actor.TeamID()
		} else {
			var err error
			if teamID, err = auth.TeamIDForRequest(e, u.cfg); err != nil {
				return err
			}
		}
	}
	p, err := shares.LoadPublic(e.App, shareID, teamID, pathSegment(raw, "doc"))
	if err != nil {
		return err
	}
	if p.Document == nil {
		return e.NoContent(http.StatusNoContent)
	}
	// The share page signs this document's attachments, so this adds no
	// access.
	summary, thumbnail, err := u.preview(e.Request.Context(), e.App, p.Document, anchor, true)
	if err != nil {
		return err
	}
	path := strings.TrimPrefix(urls.DocumentPath(p.Document.GetString("title"), p.Document.GetString("urlId")), "/doc/")
	shareURL := shares.CanonicalURL(u.cfg, p.Share, p.Team) + "/doc/" + path + anchor
	return api.OK(e, present.UnfurlDocument(p.Document, shareURL, summary, thumbnail, ""))
}

func (u *unfurler) mention(e *core.RequestEvent, actor *policy.Actor, raw, documentID string) error {
	_, mentionType, modelID := parseMention(raw)
	var model *core.Record
	var err error
	switch mentionType {
	case "user":
		model, err = findLive(e.App, "users", modelID)
		if err == nil && model == nil {
			return &api.Error{Status: http.StatusNotFound, ID: "not_found", Message: "Mentioned user does not exist"}
		}
	case "group":
		model, err = findLive(e.App, "groups", modelID)
		if err == nil && model == nil {
			return &api.Error{Status: http.StatusNotFound, ID: "not_found", Message: "Mentioned group does not exist"}
		}
	default:
		// The Node route sets no body for other mentions.
		return api.NotFoundError()
	}
	if err != nil {
		return err
	}
	d, err := service.FindDocument(e.App, actor, documentID)
	if err != nil {
		return err
	}
	if d == nil {
		return &api.Error{Status: http.StatusNotFound, ID: "not_found", Message: "Document does not exist"}
	}
	readable := policy.CanReadUser(actor, model)
	if mentionType == "group" {
		readable = policy.CanReadGroup(actor, model)
	}
	if !readable || !policy.CanDocument(actor, "read", d) {
		return api.AuthorizationError()
	}

	if mentionType == "group" {
		return u.group(e, model)
	}
	now := time.Now()
	lastActive := lastOnline(model, now)
	if d.Record.GetBool("insightsEnabled") && policy.CanDocument(actor, "listViews", d) {
		viewed, err := lastViewed(e.App, model, d.Record, now)
		if err != nil {
			return err
		}
		lastActive += " • " + viewed
	}
	var email any
	if policy.CanReadUserEmail(actor, model) {
		email = model.GetString("email")
	}
	return api.OK(e, present.UnfurlMention(model, email, lastActive))
}

func (u *unfurler) group(e *core.RequestEvent, group *core.Record) error {
	memberCount, err := e.App.CountRecords("group_users", dbx.HashExp{"groupId": group.Id})
	if err != nil {
		return err
	}
	var users []*core.Record
	err = e.App.RecordQuery("users").
		InnerJoin("group_users gu", dbx.NewExp("gu.userId = users.id")).
		AndWhere(dbx.HashExp{"gu.groupId": group.Id, "users.deletedAt": ""}).
		Limit(maxAvatarDisplay).All(&users)
	if err != nil {
		return err
	}
	return api.OK(e, present.UnfurlGroup(group, int(memberCount), users))
}

// findLive returns the record with id, or nil when it is missing or
// deleted (a paranoid findByPk).
func findLive(app core.App, collection, id string) (*core.Record, error) {
	rec, err := app.FindRecordById(collection, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !rec.GetDateTime("deletedAt").IsZero() {
		return nil, nil
	}
	return rec, err
}

// lastOnline is presentLastOnlineInfoFor.
func lastOnline(user *core.Record, now time.Time) string {
	at := user.GetDateTime("lastActiveAt").Time()
	switch {
	case at.IsZero():
		return "Never logged in"
	case now.Sub(at) < 5*time.Minute:
		return "Online now"
	}
	return "Online " + present.TimeAgo(at, now)
}

// lastViewed is presentLastViewedInfoFor: when the user last viewed the
// document.
func lastViewed(app core.App, user, doc *core.Record, now time.Time) (string, error) {
	view := &core.Record{}
	err := app.RecordQuery("views").
		AndWhere(dbx.HashExp{"userId": user.Id, "documentId": doc.Id}).
		OrderBy("updatedAt DESC").Limit(1).One(view)
	if errors.Is(err, sql.ErrNoRows) {
		return "Never viewed", nil
	}
	if err != nil {
		return "", err
	}
	at := view.GetDateTime("updatedAt").Time()
	if now.Sub(at) < 5*time.Minute {
		return "Viewed just now", nil
	}
	return "Viewed " + present.TimeAgo(at, now), nil
}

// lastActivity is presentLastActivityInfoFor: who last changed the
// document, from the viewer's point of view.
func lastActivity(app core.App, doc, viewer *core.Record) (string, error) {
	at, field, verb := doc.GetDateTime("createdAt"), "createdById", "created"
	if updated := doc.GetDateTime("updatedAt"); !updated.Equal(at) {
		at, field, verb = updated, "lastModifiedById", "updated"
	}
	ago := present.TimeAgo(at.Time(), time.Now())
	userID := doc.GetString(field)
	if userID == viewer.Id {
		return "You " + verb + " " + ago, nil
	}
	name := ""
	if user, err := app.FindRecordById("users", userID); err == nil {
		name = user.GetString("name")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return name + " " + verb + " " + ago, nil
}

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
