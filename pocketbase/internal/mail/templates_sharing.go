package mail

import (
	"cmp"
	"database/sql"
	"errors"
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// Notifications about collections and documents being created or shared,
// ports of server/emails/templates. The ones that show document content
// (comments, mentions, updates) are in F6.2.

func init() {
	register(
		&CollectionCreatedEmail{}, &CollectionOwnerAddedEmail{}, &CollectionSharedEmail{},
		&DocumentAccessRequestEmail{}, &DocumentOwnerAddedEmail{}, &DocumentSharedEmail{},
	)
}

// collectionPath is Collection.path.
func collectionPath(collection *core.Record) string {
	return urls.CollectionPath(collection.GetString("name"), collection.GetString("urlId"))
}

// documentPath is Document.path (and Document.url).
func documentPath(document *core.Record) string {
	return urls.DocumentPath(document.GetString("title"), document.GetString("urlId"))
}

// DisplayTitle is Document.displayTitle.
//
// @param document the document.
// @return its title, or "Untitled" when it has none.
func DisplayTitle(document *core.Record) string {
	if title := document.GetString("title"); title != "" {
		return title
	}
	return "Untitled"
}

// findDocument is Document.unscoped().findByPk: the document with id, or
// nil when there is none. As there, a deleted document or a template
// counts as none: the scope is dropped, but not the paranoid clause or the
// template filter.
func findDocument(c *Context, id string) (*core.Record, error) {
	document, err := c.find("documents", id, false)
	if err != nil || document == nil || document.GetBool("template") {
		return nil, err
	}
	return document, nil
}

// isOwner reports whether userID is in record's ownerIds.
func isOwner(record *core.Record, userID string) bool {
	return slices.Contains(record.GetStringSlice("ownerIds"), userID)
}

// CollectionCreatedEmail tells a user who asked for it that a collection was
// created.
type CollectionCreatedEmail struct {
	Recipient
	UserID       string `json:"userId"`
	TeamURL      string `json:"teamUrl"`
	CollectionID string `json:"collectionId"`
}

func (*CollectionCreatedEmail) Category() Category { return CategoryNotification }

func (e *CollectionCreatedEmail) Build(c *Context) (*Content, error) {
	collection, err := c.find("collections", e.CollectionID, false)
	if err != nil || collection == nil {
		return nil, err
	}
	creator, err := c.find("users", collection.GetString("createdById"), true)
	if err != nil {
		return nil, err
	}
	var userName string
	if creator != nil {
		userName = creator.GetString("name")
	}
	name := collection.GetString("name")
	link := e.TeamURL + collectionPath(collection)
	open := c.T("Open Collection")
	return &Content{
		Subject:        c.T("“{{ collectionName }}” created", "collectionName", name),
		Preview:        c.T("{{ userName }} created a collection", "userName", userName),
		GoTo:           &Action{URL: link, Name: c.T("View Collection")},
		UnsubscribeURL: c.UnsubscribeURL(e.UserID, EventCreateCollection),
		Text: "\n" + name + "\n\n" +
			c.T("{{ userName }} created the collection “{{ collectionName }}”", "userName", userName, "collectionName", name) +
			"\n\n" + open + ": " + link + "\n",
		Body: Join(
			Heading(Text(name)),
			P(Text(c.T("{{ userName }} created the collection “{{ collectionName }}”.", "userName", userName, "collectionName", name))),
			EmptySpace(10),
			P(Button(link, Text(open))),
		),
	}, nil
}

// CollectionAdded is the props of the emails about being added to a
// collection.
type CollectionAdded struct {
	Recipient
	UserID       string `json:"userId"`
	CollectionID string `json:"collectionId"`
	ActorName    string `json:"actorName"`
	TeamURL      string `json:"teamUrl"`
}

// build completes out, which has the subject and preview, with the link to
// collection: text is the plain-text sentence, intro the one before the
// collection's link in the body.
func (e *CollectionAdded) build(c *Context, collection *core.Record, eventType, text, intro string, out *Content) *Content {
	name := collection.GetString("name")
	url := e.TeamURL + collectionPath(collection)
	link := url + "?ref=notification-email"
	view := c.T("View Collection")
	out.FromName = e.ActorName
	out.GoTo = &Action{URL: link, Name: view}
	out.UnsubscribeURL = c.UnsubscribeURL(e.UserID, eventType)
	out.Text = "\n" + text + "\n\n" + view + ": " + url + "\n"
	out.Body = Join(
		Heading(Text(name)),
		P(Text(intro), " ", A(link, Text(name)), " ", Text(c.T("collection")), "."),
		P(Button(link, Text(view))),
	)
	return out
}

// CollectionOwnerAddedEmail tells a user they were made an owner of a
// collection.
type CollectionOwnerAddedEmail struct{ CollectionAdded }

func (*CollectionOwnerAddedEmail) Category() Category { return CategoryNotification }

func (e *CollectionOwnerAddedEmail) Build(c *Context) (*Content, error) {
	collection, err := c.find("collections", e.CollectionID, false)
	if err != nil || collection == nil || !isOwner(collection, e.UserID) {
		return nil, err
	}
	name := collection.GetString("name")
	return e.build(c, collection, EventAddOwnerToCollection,
		c.T("{{ actorName }} made you an owner of the “{{ collectionName }}” collection.", "actorName", e.ActorName, "collectionName", name),
		c.T("{{ actorName }} made you an owner of the", "actorName", e.ActorName),
		&Content{
			Subject: c.T("{{ actorName }} made you an owner of the “{{ collectionName }}” collection", "actorName", e.ActorName, "collectionName", name),
			Preview: c.T("{{ actorName }} made you an owner of a collection", "actorName", e.ActorName),
		}), nil
}

// CollectionSharedEmail tells a user they were added to a collection.
type CollectionSharedEmail struct{ CollectionAdded }

func (*CollectionSharedEmail) Category() Category { return CategoryNotification }

func (e *CollectionSharedEmail) Build(c *Context) (*Content, error) {
	collection, err := c.find("collections", e.CollectionID, false)
	if err != nil || collection == nil {
		return nil, err
	}
	membership, err := c.App.FindFirstRecordByFilter("user_permissions",
		"outlineCollectionId = {:collectionId} && userId = {:userId}",
		dbx.Params{"collectionId": e.CollectionID, "userId": e.UserID})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var permission string
	switch membership.GetString("permission") {
	case policy.PermissionReadWrite:
		permission = c.T("view and edit")
	case policy.PermissionAdmin:
		permission = c.T("manage")
	default:
		permission = c.T("view")
	}
	name := collection.GetString("name")
	return e.build(c, collection, EventAddUserToCollection,
		c.T("{{ actorName }} invited you to the “{{ collectionName }}” collection.", "actorName", e.ActorName, "collectionName", name),
		c.T("{{ actorName }} invited you to {{ permission }} documents in the", "actorName", e.ActorName, "permission", permission),
		&Content{
			Subject: c.T("{{ actorName }} invited you to the “{{ collectionName }}” collection", "actorName", e.ActorName, "collectionName", name),
			Preview: c.T("{{ actorName }} invited you to a collection", "actorName", e.ActorName),
		}), nil
}

// documentEmail completes out, which has the subject, preview, sender
// name and unsubscribe link, with the link to document: query is added to
// the link, text is the plain-text sentence and textLink names the link in
// it ("View Document" when empty); intro is the sentence before the
// document's link in the body, and more follows its paragraph.
func documentEmail(c *Context, document *core.Record, teamURL, query, text, textLink, intro string, out *Content, more ...HTML) *Content {
	title := DisplayTitle(document)
	url := teamURL + documentPath(document)
	link := url + query
	view := c.T("View Document")
	body := []HTML{
		Heading(Text(title)),
		P(Text(intro), " ", A(link, Text(title)), " ", Text(c.T("document")), "."),
	}
	body = append(body, more...)
	body = append(body, P(Button(link, Text(view))))
	out.GoTo = &Action{URL: link, Name: view}
	out.Text = "\n" + text + "\n\n" + cmp.Or(textLink, view) + ": " + url + "\n"
	out.Body = Join(body...)
	return out
}

// DocumentAdded is the props of the emails about being added to a
// document.
type DocumentAdded struct {
	Recipient
	UserID     string `json:"userId"`
	DocumentID string `json:"documentId"`
	ActorName  string `json:"actorName"`
	TeamURL    string `json:"teamUrl"`
}

// DocumentAccessRequestEmail tells the managers of a document that someone
// asks for access to it.
type DocumentAccessRequestEmail struct {
	Recipient
	UserID     string `json:"userId"`
	DocumentID string `json:"documentId"`
	ActorID    string `json:"actorId"`
	TeamURL    string `json:"teamUrl"`
}

func (*DocumentAccessRequestEmail) Category() Category { return CategoryNotification }

func (e *DocumentAccessRequestEmail) Build(c *Context) (*Content, error) {
	document, err := findDocument(c, e.DocumentID)
	if err != nil || document == nil {
		return nil, err
	}
	actor, err := c.find("users", e.ActorID, false)
	if err != nil || actor == nil {
		return nil, err
	}
	actorName := actor.GetString("name")
	title := DisplayTitle(document)
	open := c.T("Open the document to share it with them")
	return documentEmail(c, document, e.TeamURL, "?ref=notification-email&notifications=true",
		c.T("{{ actorName }} is requesting access to “{{ documentTitle }}”.", "actorName", actorName, "documentTitle", title),
		open,
		c.T("{{ actorName }} is requesting access to the", "actorName", actorName),
		&Content{
			Subject:        c.T("{{ actorName }} is requesting access to “{{ documentTitle }}”", "actorName", actorName, "documentTitle", title),
			Preview:        c.T("{{ actorName }} is requesting access to a document", "actorName", actorName),
			FromName:       actorName,
			UnsubscribeURL: c.UnsubscribeURL(e.UserID, EventRequestDocumentAccess),
		},
		P(Text(open), "."),
	), nil
}

// DocumentOwnerAddedEmail tells a user they were made an owner of a
// document.
type DocumentOwnerAddedEmail struct{ DocumentAdded }

func (*DocumentOwnerAddedEmail) Category() Category { return CategoryNotification }

func (e *DocumentOwnerAddedEmail) Build(c *Context) (*Content, error) {
	document, err := findDocument(c, e.DocumentID)
	if err != nil || document == nil || !isOwner(document, e.UserID) {
		return nil, err
	}
	title := DisplayTitle(document)
	return documentEmail(c, document, e.TeamURL, "?ref=notification-email",
		c.T("{{ actorName }} made you an owner of “{{ documentTitle }}”.", "actorName", e.ActorName, "documentTitle", title), "",
		c.T("{{ actorName }} made you an owner of the", "actorName", e.ActorName),
		&Content{
			Subject:        c.T("{{ actorName }} made you an owner of “{{ documentTitle }}”", "actorName", e.ActorName, "documentTitle", title),
			Preview:        c.T("{{ actorName }} made you an owner of a document", "actorName", e.ActorName),
			FromName:       e.ActorName,
			UnsubscribeURL: c.UnsubscribeURL(e.UserID, EventAddOwnerToDocument),
		}), nil
}

// DocumentSharedEmail tells a user they, or a group they are in, were
// added to a document.
type DocumentSharedEmail struct {
	DocumentAdded
	MembershipID string `json:"membershipId,omitempty"`
}

func (*DocumentSharedEmail) Category() Category { return CategoryNotification }

func (e *DocumentSharedEmail) Build(c *Context) (*Content, error) {
	if e.MembershipID == "" {
		return nil, nil
	}
	document, err := findDocument(c, e.DocumentID)
	if err != nil || document == nil {
		return nil, err
	}
	membership, err := c.find("user_permissions", e.MembershipID, true)
	if err == nil && membership == nil {
		membership, err = c.find("group_permissions", e.MembershipID, false)
	}
	if err != nil || membership == nil {
		return nil, err
	}
	permission := c.T("edit")
	if membership.GetString("permission") == policy.PermissionRead {
		permission = c.T("view")
	}
	title := DisplayTitle(document)
	return documentEmail(c, document, e.TeamURL, "?ref=notification-email",
		c.T("{{ actorName }} shared “{{ documentTitle }}” with you.", "actorName", e.ActorName, "documentTitle", title), "",
		c.T("{{ actorName }} invited you to {{ permission }} the", "actorName", e.ActorName, "permission", permission),
		&Content{
			Subject:        c.T("{{ actorName }} shared “{{ documentTitle }}” with you", "actorName", e.ActorName, "documentTitle", title),
			Preview:        c.T("{{ actorName }} shared a document", "actorName", e.ActorName),
			FromName:       e.ActorName,
			UnsubscribeURL: c.UnsubscribeURL(e.UserID, EventAddUserToDocument),
		}), nil
}
