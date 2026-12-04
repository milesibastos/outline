package mail

import (
	"strconv"
	"strings"
	"unicode/utf16"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Notifications that show document content: comments, mentions, and
// published or updated documents, ports of server/emails/templates. The
// content is rendered by the sidecar (see Previews) when the team allows it.

func init() {
	register(
		&CommentCreatedEmail{}, &CommentMentionedEmail{}, &CommentResolvedEmail{}, &GroupCommentMentionedEmail{},
		&DocumentMentionedEmail{}, &GroupDocumentMentionedEmail{}, &DocumentPublishedOrUpdatedEmail{},
		&ShareDocumentUpdatedEmail{},
	)
}

// contentBody is the body these templates share: the heading, the intro
// paragraph, the rendered content in a Diff box when there is any, then
// the rest (the button).
func contentBody(heading, intro HTML, html string, rest ...HTML) HTML {
	parts := []HTML{Heading(heading), intro}
	if html != "" {
		parts = append(parts, EmptySpace(20), Diff(html), EmptySpace(20))
	}
	return Join(append(parts, rest...)...)
}

// documentUnsubscribe is the footer link of SubscriptionHelper.unsubscribeUrl.
func (c *Context) documentUnsubscribe(userID, documentID string) []Action {
	return []Action{{
		URL:  urls.DocumentUnsubscribeURL(c.Config.URL, c.Config.SecretKey, userID, documentID),
		Name: c.T("Unsubscribe from this doc"),
	}}
}

// documentTeam is document.$get("team").
func (c *Context) documentTeam(document *core.Record) (*core.Record, error) {
	return c.find("teams", document.GetString("teamId"), false)
}

// inCollection is the "in the … collection" of the templates, with sep
// before it, or "" when there is no collection name.
func (c *Context) inCollection(collection *core.Record, sep string) string {
	if collection == nil || collection.GetString("name") == "" {
		return ""
	}
	return sep + c.T("in the {{ collectionName }} collection", "collectionName", collection.GetString("name"))
}

// updatedKey is a cache key part that changes when r is updated.
func updatedKey(r *core.Record) string {
	return r.Id + ":" + strconv.FormatInt(r.GetDateTime("updatedAt").Time().UnixMilli(), 10)
}

// --- Comments ----------------------------------------------------------------

// CommentEmail is the props of the emails about a comment.
type CommentEmail struct {
	Recipient
	UserID     string `json:"userId"`
	DocumentID string `json:"documentId"`
	ActorName  string `json:"actorName"`
	CommentID  string `json:"commentId"`
	TeamURL    string `json:"teamUrl"`
}

// commentData are what a comment email shows.
type commentData struct {
	document, collection, comment *core.Record
	title, body                   string
	// inCollectionOnly is for the emails only sent about documents in a
	// collection, which always put a space after the document's link.
	inCollectionOnly bool
}

// load is the beforeSend of the comment emails: the document, its
// collection and the comment, and the comment's content. It returns nil
// when the email is not sent.
func (e *CommentEmail) load(c *Context, inCollectionOnly bool) (*commentData, error) {
	document, err := findDocument(c, e.DocumentID)
	if err != nil || document == nil {
		return nil, err
	}
	collection, err := c.find("collections", document.GetString("outlineCollectionId"), false)
	if err != nil || collection == nil && inCollectionOnly {
		return nil, err
	}
	comment, err := c.find("comments", e.CommentID, false)
	if err != nil || comment == nil {
		return nil, err
	}
	team, err := c.documentTeam(document)
	if err != nil || team == nil {
		return nil, err
	}

	// Every recipient of the comment gets the same content.
	var body string
	if c.previewsOn(team) {
		body, err = cachedHTML("comment:"+updatedKey(comment), func() (string, error) {
			return c.htmlForData(team, content.EmailSnippet{
				Kind: content.SnippetContent, Content: records.JSON(comment, "data"), BaseURL: e.TeamURL,
			})
		})
		if err != nil {
			return nil, err
		}
	}
	return &commentData{
		document: document, collection: collection, comment: comment,
		title: content.DisplayTitle(document), body: body, inCollectionOnly: inCollectionOnly,
	}, nil
}

// build completes out, which has the subject and preview, with what the
// comment emails share: sentence is the plain text's sentence without the
// collection, intro the one before the document's link in the body.
func (e *CommentEmail) build(c *Context, d *commentData, eventType, sentence, intro string, out *Content) (*Content, error) {
	replyTo, err := c.ActorReplyTo()
	if err != nil {
		return nil, err
	}
	thread := e.TeamURL + documentPath(d.document) + "?commentId=" + e.CommentID
	link := thread + "&ref=notification-email"
	open := c.T("Open Thread")
	afterLink := c.inCollection(d.collection, " ")
	if d.inCollectionOnly {
		afterLink = " " + c.inCollection(d.collection, "")
	}
	out.FromName = e.ActorName
	out.ReplyTo = replyTo
	out.UnsubscribeURL = c.UnsubscribeURL(e.UserID, eventType)
	out.GoTo = &Action{URL: link, Name: c.T("View Thread")}
	out.Text = "\n" + sentence + c.inCollection(d.collection, " ") + ".\n\n" + open + ": " + thread + "\n"
	out.Body = contentBody(Text(d.title),
		P(Text(intro), " ", A(link, Text(d.title)), Text(afterLink), "."),
		d.body, P(Button(link, Text(open))))
	return out, nil
}

// maxSubjectContent is how much of a comment the subject quotes.
const maxSubjectContent = 50

// CommentCreatedEmail tells a subscriber of a document about a new
// comment.
type CommentCreatedEmail struct{ CommentEmail }

func (*CommentCreatedEmail) Category() Category { return CategoryNotification }

func (e *CommentCreatedEmail) Build(c *Context) (*Content, error) {
	if c.previews.Content == nil {
		return nil, errNoConverter
	}
	d, err := e.load(c, false)
	if err != nil || d == nil {
		return nil, err
	}

	// The subject quotes the thread's first comment.
	quoted := d.comment
	isReply := d.comment.GetString("parentCommentId") != ""
	if isReply {
		parent, err := c.find("comments", d.comment.GetString("parentCommentId"), false)
		if err != nil {
			return nil, err
		}
		if parent != nil {
			quoted = parent
		}
	}
	commentText, err := c.previews.Content.ProsemirrorToPlainText(c.ctx, records.JSON(quoted, "data"))
	if err != nil {
		return nil, err
	}
	subject := c.T("New comment on “{{ documentTitle }}” – {{ trimmedText }}", "documentTitle", d.title, "trimmedText", truncateUTF16(commentText, maxSubjectContent))
	if quoted != d.comment {
		subject = c.T("Re") + ": " + subject
	}

	preview := c.T("{{ actorName }} commented on the document", "actorName", e.ActorName)
	sentence := c.T("{{ actorName }} commented on “{{ documentTitle }}”", "actorName", e.ActorName, "documentTitle", d.title)
	intro := c.T("{{ actorName }} commented on", "actorName", e.ActorName)
	if isReply {
		preview = c.T("{{ actorName }} replied in a thread", "actorName", e.ActorName)
		sentence = c.T("{{ actorName }} replied to a thread in “{{ documentTitle }}”", "actorName", e.ActorName, "documentTitle", d.title)
		intro = c.T("{{ actorName }} replied to a thread in", "actorName", e.ActorName)
	}
	return e.build(c, d, EventCreateComment, sentence, intro,
		&Content{Subject: subject, Preview: preview, FooterLinks: c.documentUnsubscribe(e.UserID, e.DocumentID)})
}

// truncateUTF16 is the subject's trim: s cut to max UTF-16 code units, as
// String.slice counts them, with an ellipsis when it was longer.
func truncateUTF16(s string, max int) string {
	units := utf16.Encode([]rune(s))
	if len(units) <= max {
		return s
	}
	return string(utf16.Decode(units[:max])) + "…"
}

// CommentMentionedEmail tells a user they were mentioned in a comment.
type CommentMentionedEmail struct{ CommentEmail }

func (*CommentMentionedEmail) Category() Category { return CategoryNotification }

func (e *CommentMentionedEmail) Build(c *Context) (*Content, error) {
	d, err := e.load(c, true)
	if err != nil || d == nil {
		return nil, err
	}
	return e.build(c, d, EventMentionedInComment,
		c.T("{{ actorName }} mentioned you in a comment on “{{ documentTitle }}”", "actorName", e.ActorName, "documentTitle", d.title),
		c.T("{{ actorName }} mentioned you in a comment on", "actorName", e.ActorName),
		&Content{
			Subject: c.T("Mentioned you in “{{ documentTitle }}”", "documentTitle", d.title),
			Preview: c.T("{{ actorName }} mentioned you in a thread", "actorName", e.ActorName),
		})
}

// CommentResolvedEmail tells a subscriber that a comment thread was
// resolved.
type CommentResolvedEmail struct{ CommentEmail }

func (*CommentResolvedEmail) Category() Category { return CategoryNotification }

func (e *CommentResolvedEmail) Build(c *Context) (*Content, error) {
	d, err := e.load(c, true)
	if err != nil || d == nil {
		return nil, err
	}
	out, err := e.build(c, d, EventResolveComment,
		c.T("{{ actorName }} resolved a comment thread on “{{ documentTitle }}”", "actorName", e.ActorName, "documentTitle", d.title),
		c.T("{{ actorName }} resolved a comment on", "actorName", e.ActorName),
		&Content{
			Subject:     c.T("Resolved a comment thread in “{{ documentTitle }}”", "documentTitle", d.title),
			Preview:     c.T("{{ actorName }} resolved a comment thread", "actorName", e.ActorName),
			FooterLinks: c.documentUnsubscribe(e.UserID, e.DocumentID),
		})
	if out != nil {
		// Unlike the other comment emails, its text has no blank lines
		// around it.
		out.Text = strings.TrimSuffix(strings.TrimPrefix(out.Text, "\n"), "\n")
	}
	return out, err
}

// GroupCommentMentionedEmail tells a member of a group that the group was
// mentioned in a comment.
type GroupCommentMentionedEmail struct {
	CommentEmail
	GroupID string `json:"groupId"`
}

func (*GroupCommentMentionedEmail) Category() Category { return CategoryNotification }

func (e *GroupCommentMentionedEmail) Build(c *Context) (*Content, error) {
	group, err := c.find("groups", e.GroupID, false)
	if err != nil || group == nil {
		return nil, err
	}
	d, err := e.load(c, true)
	if err != nil || d == nil {
		return nil, err
	}
	groupName := group.GetString("name")
	return e.build(c, d, EventGroupMentionedInComment,
		c.T("{{ actorName }} mentioned the “{{ groupName }}” group in a comment on “{{ documentTitle }}”", "actorName", e.ActorName, "groupName", groupName, "documentTitle", d.title),
		c.T("{{ actorName }} mentioned the “{{ groupName }}” group in a comment on", "actorName", e.ActorName, "groupName", groupName),
		&Content{
			Subject: c.T("The {{ groupName }} group was mentioned in “{{ documentTitle }}”", "groupName", groupName, "documentTitle", d.title),
			Preview: c.T("{{ actorName }} mentioned the “{{ groupName }}” group in a thread", "actorName", e.ActorName, "groupName", groupName),
		})
}

// --- Mentions in documents ---------------------------------------------------

// DocumentMention is the props of the emails about a mention in a
// document.
type DocumentMention struct {
	Recipient
	DocumentID string `json:"documentId"`
	// RevisionID is the revision with the mention; without one the
	// document's first mention is shown.
	RevisionID string `json:"revisionId,omitempty"`
	UserID     string `json:"userId"`
	ActorName  string `json:"actorName"`
	TeamURL    string `json:"teamUrl"`
}

// load is the beforeSend of the mention emails: the document, and the
// snippet around the first mention of filter that the revision added. The
// document is nil when the email is not sent.
func (e *DocumentMention) load(c *Context, filter content.MentionFilter) (document *core.Record, body string, err error) {
	if document, err = findDocument(c, e.DocumentID); err != nil || document == nil {
		return nil, "", err
	}
	team, err := c.documentTeam(document)
	if err != nil || team == nil {
		return nil, "", err
	}
	var rev *core.Record
	if e.RevisionID != "" {
		if rev, err = c.findRevision(e.RevisionID); err != nil || rev == nil {
			return nil, "", err
		}
	}
	if !c.previewsOn(team) {
		return document, "", nil
	}

	render := func() (string, error) {
		s := content.EmailSnippet{Kind: content.SnippetMention, Mention: &filter, BaseURL: e.TeamURL}
		if rev == nil {
			s.Content, err = content.DocumentData(c.ctx, c.previews.Content, records.JSON(document, "content"), document.GetString("state"), document.GetString("text"))
			if err != nil {
				return "", err
			}
			return c.htmlForData(team, s)
		}
		if s.Content, err = c.revisionData(rev); err != nil {
			return "", err
		}
		before, err := c.revisionBefore(rev)
		if err != nil {
			return "", err
		}
		if before != nil {
			if s.Before, err = c.revisionData(before); err != nil {
				return "", err
			}
		}
		return c.htmlForData(team, s)
	}
	if filter.Type != "group" {
		body, err = render()
		return document, body, err
	}

	// Every member of a group gets the same snippet.
	body, err = cachedHTML("group-mention:"+filter.ModelID+":"+updatedKey(document)+":"+e.RevisionID, render)
	return document, body, err
}

// build completes out, which has the subject and preview: sentence is the
// plain text before the link, heading and intro head the body.
func (e *DocumentMention) build(c *Context, document *core.Record, body, eventType, sentence, heading, intro string, out *Content) (*Content, error) {
	replyTo, err := c.ActorReplyTo()
	if err != nil {
		return nil, err
	}
	url := e.TeamURL + documentPath(document)
	link := url + "?ref=notification-email"
	open := c.T("Open Document")
	out.FromName = e.ActorName
	out.ReplyTo = replyTo
	out.UnsubscribeURL = c.UnsubscribeURL(e.UserID, eventType)
	out.GoTo = &Action{URL: link, Name: c.T("View Document")}
	out.Text = "\n" + sentence + "\n\n" + open + ": " + url + "\n"
	out.Body = contentBody(Text(heading),
		P(Text(intro), " ", A(link, Text(content.DisplayTitle(document))), "."),
		body, P(Button(link, Text(open))))
	return out, nil
}

// DocumentMentionedEmail tells a user they were mentioned in a document.
type DocumentMentionedEmail struct{ DocumentMention }

func (*DocumentMentionedEmail) Category() Category { return CategoryNotification }

func (e *DocumentMentionedEmail) Build(c *Context) (*Content, error) {
	document, body, err := e.load(c, content.MentionFilter{Type: "user", ModelID: e.UserID})
	if err != nil || document == nil {
		return nil, err
	}
	title := content.DisplayTitle(document)
	mentioned := c.T("You were mentioned")
	return e.build(c, document, body, EventMentionedInDocument,
		mentioned+"\n\n"+c.T("{{ actorName }} mentioned you in the document “{{ documentTitle }}”.", "actorName", e.ActorName, "documentTitle", title),
		mentioned, c.T("{{ actorName }} mentioned you in the document", "actorName", e.ActorName),
		&Content{
			Subject: c.T("Mentioned you in “{{ documentTitle }}”", "documentTitle", title),
			Preview: c.T("{{ actorName }} mentioned you", "actorName", e.ActorName),
		})
}

// GroupDocumentMentionedEmail tells a member of a group that the group was
// mentioned in a document.
type GroupDocumentMentionedEmail struct {
	DocumentMention
	GroupID string `json:"groupId"`
}

func (*GroupDocumentMentionedEmail) Category() Category { return CategoryNotification }

func (e *GroupDocumentMentionedEmail) Build(c *Context) (*Content, error) {
	group, err := c.find("groups", e.GroupID, false)
	if err != nil || group == nil {
		return nil, err
	}
	document, body, err := e.load(c, content.MentionFilter{Type: "group", ModelID: e.GroupID})
	if err != nil || document == nil {
		return nil, err
	}
	title := content.DisplayTitle(document)
	groupName := group.GetString("name")
	return e.build(c, document, body, EventGroupMentionedInDocument,
		c.T("{{ actorName }} mentioned the “{{ groupName }}” group in the document “{{ documentTitle }}”.", "actorName", e.ActorName, "groupName", groupName, "documentTitle", title),
		c.T("Your group was mentioned"),
		c.T("{{ actorName }} mentioned the “{{ groupName }}” group in the document", "actorName", e.ActorName, "groupName", groupName),
		&Content{
			Subject: c.T("The {{ groupName }} group was mentioned in “{{ documentTitle }}”", "groupName", groupName, "documentTitle", title),
			Preview: c.T("{{ actorName }} mentioned the “{{ groupName }}” group", "actorName", e.ActorName, "groupName", groupName),
		})
}

// --- Published and updated documents -----------------------------------------

// DocumentPublishedOrUpdatedEmail tells a subscriber that a document was
// published or updated, with a preview or the changes.
type DocumentPublishedOrUpdatedEmail struct {
	Recipient
	UserID     string `json:"userId"`
	DocumentID string `json:"documentId"`
	RevisionID string `json:"revisionId,omitempty"`
	ActorID    string `json:"actorId,omitempty"`
	ActorName  string `json:"actorName"`
	// EventType is EventPublishDocument or EventUpdateDocument.
	EventType string `json:"eventType"`
	TeamURL   string `json:"teamUrl"`
}

func (*DocumentPublishedOrUpdatedEmail) Category() Category { return CategoryNotification }

func (e *DocumentPublishedOrUpdatedEmail) Build(c *Context) (*Content, error) {
	document, err := findDocument(c, e.DocumentID)
	if err != nil || document == nil {
		return nil, err
	}
	recipient, err := c.find("users", e.UserID, false)
	if err != nil || recipient == nil {
		return nil, err
	}
	// Access may have been revoked since the notification was created.
	if ok, err := policy.CanReadDocument(c.App, recipient, document); err != nil || !ok {
		return nil, err
	}
	collection, err := c.find("collections", document.GetString("outlineCollectionId"), false)
	if err != nil {
		return nil, err
	}
	rev, err := c.findRevision(e.RevisionID)
	if err != nil {
		return nil, err
	}
	actorNames, actorCount, err := e.actorNames(c, rev)
	if err != nil {
		return nil, err
	}
	replyTo, err := c.ActorReplyTo()
	if err != nil {
		return nil, err
	}
	team, err := c.documentTeam(document)
	if err != nil {
		return nil, err
	}
	body, err := e.body(c, document, team, rev)
	if err != nil {
		return nil, err
	}

	eventName := c.T("updated")
	if e.EventType == EventPublishDocument {
		eventName = c.T("published")
	}
	title := content.DisplayTitle(document)
	heading := c.T("“{{ documentTitle }}” {{ eventName }}", "documentTitle", title, "eventName", eventName)
	url := e.TeamURL + documentPath(document)
	link := url + "?ref=notification-email"
	open := c.T("Open Document")
	inCollection := c.inCollection(collection, ", ")
	return &Content{
		Subject:        heading,
		Preview:        c.T("{{ actorName }} {{ eventName }} a document", "actorName", actorNames, "count", actorCount, "eventName", eventName),
		FromName:       e.ActorName,
		ReplyTo:        replyTo,
		UnsubscribeURL: c.UnsubscribeURL(e.UserID, e.EventType),
		FooterLinks:    c.documentUnsubscribe(e.UserID, e.DocumentID),
		GoTo:           &Action{URL: link, Name: c.T("View Document")},
		Text: "\n" + heading + "\n\n" +
			c.T("{{ actorName }} {{ eventName }} the document “{{ documentTitle }}”", "actorName", actorNames, "count", actorCount, "eventName", eventName, "documentTitle", title) +
			inCollection + ".\n\n" + open + ": " + url + "\n",
		Body: contentBody(Text(heading),
			P(Text(c.T("{{ actorName }} {{ eventName }} the document", "actorName", actorNames, "count", actorCount, "eventName", eventName)),
				" ", A(link, Text(title)), Text(inCollection), "."),
			body, P(Button(link, Text(open)))),
	}, nil
}

// body is the changes of the revision, or for a published document
// without one, its first blocks.
func (e *DocumentPublishedOrUpdatedEmail) body(c *Context, document, team, rev *core.Record) (string, error) {
	if !c.previewsOn(team) {
		return "", nil
	}
	if rev != nil {
		return cachedHTML("diff:"+rev.Id, func() (string, error) {
			return c.diffSnippet(team.Id, rev, document, e.TeamURL)
		})
	}
	if e.EventType != EventPublishDocument {
		return "", nil
	}
	return cachedHTML("preview:"+updatedKey(document), func() (string, error) {
		data, err := content.DocumentData(c.ctx, c.previews.Content, records.JSON(document, "content"), document.GetString("state"), document.GetString("text"))
		if err != nil {
			return "", err
		}
		return c.htmlForData(team, content.EmailSnippet{Kind: content.SnippetLeading, Content: data, BaseURL: e.TeamURL})
	})
}

// actorNames is the names of everyone who contributed to an update, the
// actor first, joined into one string, and how many they are.
func (e *DocumentPublishedOrUpdatedEmail) actorNames(c *Context, rev *core.Record) (string, int, error) {
	if e.ActorID == "" || rev == nil || e.EventType != EventUpdateDocument {
		return e.ActorName, 1, nil
	}

	// revision.collaborators: the author, then the others as recorded,
	// deleted users included.
	author := rev.GetString("userId")
	ids := []string{author}
	for _, id := range rev.GetStringSlice("collaboratorIds") {
		if id != author && id != e.ActorID {
			ids = append(ids, id)
		}
	}
	var users []*core.Record
	err := c.App.RecordQuery("users").Select("id", "name").
		AndWhere(dbx.In("id", list.ToInterfaceSlice(ids)...)).All(&users)
	if err != nil {
		return "", 0, err
	}
	byID := make(map[string]string, len(users))
	for _, u := range users {
		byID[u.Id] = u.GetString("name")
	}
	names := []string{e.ActorName}
	for _, id := range ids {
		if name, ok := byID[id]; ok && id != e.ActorID {
			names = append(names, name)
		}
	}
	return c.FormatList(names), len(names), nil
}

// --- Public shares -----------------------------------------------------------

// ShareDocumentUpdatedEmail tells someone subscribed to a public share
// that its document was updated.
type ShareDocumentUpdatedEmail struct {
	Recipient
	ShareSubscriptionID string `json:"shareSubscriptionId"`
	DocumentTitle       string `json:"documentTitle"`
	ShareURL            string `json:"shareUrl"`
	RevisionID          string `json:"revisionId,omitempty"`
}

func (*ShareDocumentUpdatedEmail) Category() Category { return CategoryNotification }

func (e *ShareDocumentUpdatedEmail) Build(c *Context) (*Content, error) {
	sub, err := c.find("share_subscriptions", e.ShareSubscriptionID, true)
	if err != nil || sub == nil || !sub.GetDateTime("unsubscribedAt").IsZero() || sub.GetDateTime("confirmedAt").IsZero() {
		return nil, err
	}
	var body string
	if e.RevisionID != "" {
		if body, err = e.body(c, sub); err != nil {
			return nil, err
		}
	}

	title := c.T("“{{ documentTitle }}” updated", "documentTitle", e.DocumentTitle)
	updated := c.T("A document you subscribed to has been updated.")
	view := c.T("View Document")
	link := e.ShareURL + "?ref=subscription-email"
	token := urls.ShareSubscriptionToken(sub.GetString("shareId"), sub.GetString("email"), sub.GetString("secret"), "unsubscribe")
	return &Content{
		Subject:        title,
		Preview:        c.T("“{{ documentTitle }}” has been updated.", "documentTitle", e.DocumentTitle),
		UnsubscribeURL: urls.ShareSubscriptionURL(c.Config.URL, "shares.unsubscribe", sub.Id, token),
		GoTo:           &Action{URL: link, Name: view},
		Text:           "\n" + title + "\n\n" + updated + "\n\n" + view + ": " + e.ShareURL + "\n",
		Body: contentBody(Text(title),
			P(Text(updated), " ", Text(c.T("Click below to view the latest version."))),
			body, EmptySpace(10), P(Button(link, Text(view)))),
	}, nil
}

// body is the revision's changes, when the share's team shows content in
// emails.
func (e *ShareDocumentUpdatedEmail) body(c *Context, sub *core.Record) (string, error) {
	share, err := c.find("shares", sub.GetString("shareId"), true)
	if err != nil || share == nil {
		return "", err
	}
	team, err := c.find("teams", share.GetString("teamId"), false)
	if err != nil || !c.previewsOn(team) {
		return "", err
	}
	// Links are made absolute with the share's URL, so subscribers of
	// another share of the document do not get this one's.
	return cachedHTML("diff:share:"+e.RevisionID+":"+e.ShareURL, func() (string, error) {
		rev, err := c.findRevision(e.RevisionID)
		if err != nil || rev == nil {
			return "", err
		}
		document, err := c.find("documents", rev.GetString("documentId"), true)
		if err != nil {
			return "", err
		}
		return c.diffSnippet(team.Id, rev, document, e.ShareURL)
	})
}
