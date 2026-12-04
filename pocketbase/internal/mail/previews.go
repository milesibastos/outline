package mail

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/cache"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Renderer converts content and renders it for emails: the sidecar.
type Renderer interface {
	content.Converter
	content.Snippets
}

// Previews renders the document content that notification emails show:
// comments, the start of a published document, a mention and its context,
// or the changes of an update. The sidecar renders it and inlines its CSS.
type Previews struct {
	Content Renderer
	// SignURL signs an attachment's storage key, so its images load in
	// the email.
	SignURL func(key string, expiresIn time.Duration) (string, error)
}

// UsePreviews makes the app's mailer render document content with p.
// Without it, notification emails go without previews, and the emails
// that need content converted (a comment's subject) fail.
func UsePreviews(app core.App, p Previews) error {
	m, err := mailerOf(app)
	if err != nil {
		return err
	}
	m.previews = p
	return nil
}

// errNoConverter is the error of an email that needs content converted
// without Previews.
var errNoConverter = errors.New("mail: UsePreviews was not called, content cannot be converted")

const (
	// signedURLExpiry is how long attachment links in an email work
	// (signedUrls: 4 * Day.seconds).
	signedURLExpiry = 4 * 24 * time.Hour

	// snippetTTL is how long rendered content is kept for the other
	// recipients of the same change.
	snippetTTL = 30 * time.Second
)

// previewsOn reports whether the email may show the team's content: the
// previewsInEmails preference, and a sidecar to render it.
func (c *Context) previewsOn(team *core.Record) bool {
	return c.previews.Content != nil && team != nil && policy.TeamPreference(team, "previewsInEmails") != false
}

// snippet renders s, with the attachments of the team signed.
func (c *Context) snippet(teamID string, s content.EmailSnippet) (string, error) {
	html, err := c.previews.Content.EmailSnippet(c.ctx, s)
	if err != nil || html == "" || c.previews.SignURL == nil {
		return html, err
	}
	p := &present.Presenter{App: c.App}
	return p.SignText(html, teamID, func(key string) (string, error) {
		return c.previews.SignURL(key, signedURLExpiry)
	})
}

// htmlForData is BaseEmail.htmlForData, once previewsOn: s (content, or
// the leading or mention snippet of it) as email HTML, with user mentions
// named as the users are now.
func (c *Context) htmlForData(team *core.Record, s content.EmailSnippet) (string, error) {
	data, err := processMentions(c.App, s.Content, team.Id)
	if err != nil {
		return "", err
	}
	s.Content = data
	return c.snippet(team.Id, s)
}

// cachedHTML is CacheHelper.getDataOrSet(key, fill): the recipients of
// one change share the HTML rendered for the first, or that there is none.
func cachedHTML(key string, fill func() (string, error)) (string, error) {
	html, _, err := cache.GetOrSet(cache.Default, key, snippetTTL, func() (string, bool, error) {
		html, err := fill()
		return html, err == nil, err
	})
	return html, err
}

// diffSnippet is diffSnippet with signedUrls: the changes of rev from the
// revision before it, with links relative to baseURL, or "" for a first
// revision. document, when not nil, gives the heading prefix.
func (c *Context) diffSnippet(teamID string, rev, document *core.Record, baseURL string) (string, error) {
	before, err := c.revisionBefore(rev)
	if err != nil || before == nil {
		return "", err
	}
	s := content.EmailSnippet{Kind: content.SnippetDiff, BaseURL: baseURL}
	if document != nil {
		s.HeadingPrefix = documentHeadingPrefix(document)
	}
	if s.Before, err = c.revisionData(before); err != nil {
		return "", err
	}
	if s.Content, err = c.revisionData(rev); err != nil {
		return "", err
	}
	return c.snippet(teamID, s)
}

// processMentions is ProsemirrorHelper.processMentions: user mentions are
// labelled with the user's current name, or "Unknown" for a user not in
// the team.
func processMentions(app core.App, data content.Data, teamID string) (content.Data, error) {
	// Numbers are kept as written, as content.Apply does.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	var mentions []map[string]any
	var ids []string
	var walk func(n map[string]any)
	walk = func(n map[string]any) {
		attrs, _ := n["attrs"].(map[string]any)
		if id, _ := attrs["modelId"].(string); n["type"] == "mention" && attrs["type"] == "user" && id != "" {
			mentions = append(mentions, attrs)
			ids = append(ids, id)
		}
		children, _ := n["content"].([]any)
		for _, child := range children {
			if node, ok := child.(map[string]any); ok {
				walk(node)
			}
		}
	}
	walk(doc)
	if len(mentions) == 0 {
		return data, nil
	}

	var users []*core.Record
	err := app.RecordQuery("users").Select("id", "name").
		AndWhere(dbx.In("id", list.ToInterfaceSlice(list.ToUniqueStringSlice(ids))...)).
		AndWhere(dbx.HashExp{"teamId": teamID, "deletedAt": ""}).
		All(&users)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(users))
	for _, u := range users {
		names[u.Id] = u.GetString("name")
	}
	for i, attrs := range mentions {
		name := names[ids[i]]
		if name == "" {
			name = "Unknown"
		}
		attrs["label"] = name
	}
	return json.Marshal(doc)
}

// documentHeadingPrefix is the document's headingPrefix preference.
func documentHeadingPrefix(document *core.Record) string {
	var prefs map[string]any
	_ = document.UnmarshalJSONField("preferences", &prefs)
	prefix, _ := prefs["headingPrefix"].(string)
	return prefix
}

// The revisions package sends emails through this one, so its lookups are
// repeated here.

// revisionData is DocumentHelper.toJSON of a revision: its content, or its
// markdown text parsed.
func (c *Context) revisionData(rev *core.Record) (content.Data, error) {
	return content.DocumentData(c.ctx, c.previews.Content, records.JSON(rev, "content"), "", rev.GetString("text"))
}

// findRevision is Revision.findByPk, or nil.
func (c *Context) findRevision(id string) (*core.Record, error) {
	return c.find("revisions", id, false)
}

// revisionBefore is revision.before(): the document's revision before rev,
// or nil.
func (c *Context) revisionBefore(rev *core.Record) (*core.Record, error) {
	before := &core.Record{}
	err := c.App.RecordQuery("revisions").
		AndWhere(dbx.HashExp{"documentId": rev.GetString("documentId"), "deletedAt": ""}).
		AndWhere(dbx.NewExp("[[createdAt]] < {:at}", dbx.Params{"at": rev.GetDateTime("createdAt").String()})).
		OrderBy("createdAt DESC").Limit(1).One(before)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return before, err
}
