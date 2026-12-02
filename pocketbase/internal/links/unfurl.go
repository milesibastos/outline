package links

import (
	"database/sql"
	"errors"
	"maps"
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
	"github.com/milesibastos/outline/pocketbase/records"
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

	// providers unfurl external URLs, the first that knows one wins.
	providers []UnfurlProvider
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

	// z.url() trims the url before checking it, and passes on the trimmed one.
	raw = strings.TrimSpace(raw)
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

	// The schema refuses a mention without a documentId; an empty one is
	// refused by the route, after the authentication check.
	if mention && !b.Set("documentId") {
		return "", "", api.ValidationError("body: documentId required")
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
		if documentID == "" {
			return api.ValidationError("Document ID is required to unfurl a mention")
		}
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
		return api.OK(e, present.UnfurlDocument(doc, documentPath(doc)+anchor, summary, thumbnail, activity))
	}

	// External resources are unfurled with workspace credentials, which
	// guests may not use.
	if actor.IsGuest() {
		return e.NoContent(http.StatusNoContent)
	}
	unfurl, err := u.external(ctx, e.App, actor, raw)
	if err != nil {
		return err
	}
	if unfurl == nil {
		return e.NoContent(http.StatusNoContent)
	}

	// The unfurl is cached and shared by concurrent requests, and api.OK
	// adds the status fields to the map it is given, so it gets a copy.
	return api.OK(e, maps.Clone(unfurl))
}

func (u *unfurler) share(e *core.RequestEvent, actor *policy.Actor, shareID, raw, anchor string) error {
	teamID, err := u.shareTeamID(e, actor, shareID)
	if err != nil {
		return err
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
	shareURL := shares.CanonicalURL(u.cfg, p.Share, p.Team) + documentPath(p.Document) + anchor
	return api.OK(e, present.UnfurlDocument(p.Document, shareURL, summary, thumbnail, ""))
}

// shareTeamID is the team a share id is looked up in: none for a uuid, so
// shares of other teams can unfurl, and else the actor's or the request's.
func (u *unfurler) shareTeamID(e *core.RequestEvent, actor *policy.Actor, shareID string) (string, error) {
	if _, ok := urls.CanonicalUUID(shareID); ok {
		return "", nil
	}
	if actor != nil {
		return actor.TeamID(), nil
	}
	team, err := auth.TeamForRequest(e, u.cfg)
	if err != nil || team == nil {
		return "", err
	}
	return team.Id, nil
}

func documentPath(doc *core.Record) string {
	return urls.DocumentPath(doc.GetString("title"), doc.GetString("urlId"))
}

// mentionables are the mention types that unfurl: their collection and
// read policy.
var mentionables = map[string]struct {
	collection string
	canRead    func(*policy.Actor, *core.Record) bool
}{
	"user": {"users", func(a *policy.Actor, u *core.Record) bool { return policy.CanUser(a, "read", u) }},
	"group": {"groups", func(a *policy.Actor, g *core.Record) bool {
		return policy.CanGroup(a, "read", &policy.Group{Record: g})
	}},
}

func (u *unfurler) mention(e *core.RequestEvent, actor *policy.Actor, raw, documentID string) error {
	_, mentionType, modelID := parseMention(raw)
	kind, ok := mentionables[mentionType]
	if !ok {
		// The Node route sets no body for other mentions.
		return api.NotFoundError()
	}
	model, err := records.FindByPk(e.App, kind.collection, modelID, false)
	if err != nil {
		return err
	}
	if model == nil {
		return api.NotFoundError("Mentioned " + mentionType + " does not exist")
	}
	d, err := service.FindDocument(e.App, actor, documentID)
	if err != nil {
		return err
	}
	if d == nil {
		return api.NotFoundError("Document does not exist")
	}
	if !kind.canRead(actor, model) || !policy.CanDocument(actor, "read", d) {
		return api.AuthorizationError()
	}
	if mentionType == "group" {
		return u.group(e, model)
	}

	now := time.Now()
	lastActive := since(model.GetDateTime("lastActiveAt").Time(), now, "Never logged in", "Online now", "Online ")
	if d.Record.GetBool("insightsEnabled") && policy.CanDocument(actor, "listViews", d) {
		viewed, err := lastViewed(e.App, model, d.Record, now)
		if err != nil {
			return err
		}
		lastActive += " • " + viewed
	}
	var email any
	if policy.CanUser(actor, "readEmail", model) {
		email = model.GetString("email")
	}
	return api.OK(e, present.UnfurlMention(model, email, lastActive))
}

func (u *unfurler) group(e *core.RequestEvent, group *core.Record) error {
	// Group.memberCount counts members who are neither suspended nor
	// deleted, as present.Groups does.
	var memberCount int
	err := e.App.DB().Select("count(*)").From("group_users gu").
		InnerJoin("users u", dbx.NewExp("u.id = gu.userId AND u.suspendedAt = '' AND u.deletedAt = ''")).
		Where(dbx.HashExp{"gu.groupId": group.Id}).Row(&memberCount)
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
	return api.OK(e, present.UnfurlGroup(group, memberCount, users))
}

// since describes a moment as presentLastOnlineInfoFor and
// presentLastViewedInfoFor do: never, just now (within five minutes), or a
// prefixed time ago.
func since(at, now time.Time, never, justNow, prefix string) string {
	switch {
	case at.IsZero():
		return never
	case now.Sub(at) < 5*time.Minute:
		return justNow
	}
	return prefix + present.TimeAgo(at, now)
}

// lastViewed is presentLastViewedInfoFor: when the user last viewed the
// document.
func lastViewed(app core.App, user, doc *core.Record, now time.Time) (string, error) {
	view := &core.Record{}
	err := app.RecordQuery("views").
		AndWhere(dbx.HashExp{"userId": user.Id, "documentId": doc.Id}).
		OrderBy("updatedAt DESC").Limit(1).One(view)
	var at time.Time
	switch {
	case err == nil:
		at = view.GetDateTime("updatedAt").Time()
	case !errors.Is(err, sql.ErrNoRows):
		return "", err
	}
	return since(at, now, "Never viewed", "Viewed just now", "Viewed "), nil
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
