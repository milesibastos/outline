package mail

import (
	"database/sql"
	"errors"
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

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

// displayTitle is Document.displayTitle.
func displayTitle(document *core.Record) string {
	if title := document.GetString("title"); title != "" {
		return title
	}
	return "Untitled"
}

// isOwner reports whether userID is in record's ownerIds.
func isOwner(record *core.Record, userID string) bool {
	var owners []string
	_ = record.UnmarshalJSONField("ownerIds", &owners)
	return slices.Contains(owners, userID)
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

// collectionAdded is the props of the emails about being added to a
// collection.
type collectionAdded struct {
	Recipient
	UserID       string `json:"userId"`
	CollectionID string `json:"collectionId"`
	ActorName    string `json:"actorName"`
	TeamURL      string `json:"teamUrl"`
}

// build renders an email about being added to collection; intro is the
// sentence before the collection's link.
func (e *collectionAdded) build(c *Context, collection *core.Record, eventType, subject, preview, text, intro string) *Content {
	name := collection.GetString("name")
	link := e.TeamURL + collectionPath(collection) + "?ref=notification-email"
	view := c.T("View Collection")
	return &Content{
		Subject:        subject,
		Preview:        preview,
		FromName:       e.ActorName,
		GoTo:           &Action{URL: link, Name: view},
		UnsubscribeURL: c.UnsubscribeURL(e.UserID, eventType),
		Text:           "\n" + text + "\n\n" + view + ": " + e.TeamURL + collectionPath(collection) + "\n",
		Body: Join(
			Heading(Text(name)),
			P(Text(intro), " ", A(link, Text(name)), " ", Text(c.T("collection")), "."),
			P(Button(link, Text(view))),
		),
	}
}

// CollectionOwnerAddedEmail tells a user they were made an owner of a
// collection.
type CollectionOwnerAddedEmail struct{ collectionAdded }

func (*CollectionOwnerAddedEmail) Category() Category { return CategoryNotification }

func (e *CollectionOwnerAddedEmail) Build(c *Context) (*Content, error) {
	collection, err := c.find("collections", e.CollectionID, false)
	if err != nil || collection == nil || !isOwner(collection, e.UserID) {
		return nil, err
	}
	name := collection.GetString("name")
	return e.build(c, collection, EventAddOwnerToCollection,
		c.T("{{ actorName }} made you an owner of the “{{ collectionName }}” collection", "actorName", e.ActorName, "collectionName", name),
		c.T("{{ actorName }} made you an owner of a collection", "actorName", e.ActorName),
		c.T("{{ actorName }} made you an owner of the “{{ collectionName }}” collection.", "actorName", e.ActorName, "collectionName", name),
		c.T("{{ actorName }} made you an owner of the", "actorName", e.ActorName),
	), nil
}

// CollectionSharedEmail tells a user they were added to a collection.
type CollectionSharedEmail struct{ collectionAdded }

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
	case "read_write":
		permission = c.T("view and edit")
	case "admin":
		permission = c.T("manage")
	default:
		permission = c.T("view")
	}
	name := collection.GetString("name")
	return e.build(c, collection, EventAddUserToCollection,
		c.T("{{ actorName }} invited you to the “{{ collectionName }}” collection", "actorName", e.ActorName, "collectionName", name),
		c.T("{{ actorName }} invited you to a collection", "actorName", e.ActorName),
		c.T("{{ actorName }} invited you to the “{{ collectionName }}” collection.", "actorName", e.ActorName, "collectionName", name),
		c.T("{{ actorName }} invited you to {{ permission }} documents in the", "actorName", e.ActorName, "permission", permission),
	), nil
}

// documentEmail renders an email about a document; intro is the sentence
// before the document's link, and more follows the link's paragraph.
func documentEmail(c *Context, document *core.Record, teamURL, query, fromName, unsubscribeURL, subject, preview, text, textLink, intro string, more ...HTML) *Content {
	title := displayTitle(document)
	link := teamURL + documentPath(document) + query
	view := c.T("View Document")
	body := []HTML{
		Heading(Text(title)),
		P(Text(intro), " ", A(link, Text(title)), " ", Text(c.T("document")), "."),
	}
	body = append(body, more...)
	body = append(body, P(Button(link, Text(view))))
	return &Content{
		Subject:        subject,
		Preview:        preview,
		FromName:       fromName,
		GoTo:           &Action{URL: link, Name: view},
		UnsubscribeURL: unsubscribeURL,
		Text:           "\n" + text + "\n\n" + textLink + ": " + teamURL + documentPath(document) + "\n",
		Body:           Join(body...),
	}
}

// documentAdded is the props of the emails about being added to a
// document.
type documentAdded struct {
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
	document, err := c.find("documents", e.DocumentID, true)
	if err != nil || document == nil {
		return nil, err
	}
	actor, err := c.find("users", e.ActorID, false)
	if err != nil || actor == nil {
		return nil, err
	}
	actorName := actor.GetString("name")
	title := displayTitle(document)
	open := c.T("Open the document to share it with them")
	return documentEmail(c, document, e.TeamURL, "?ref=notification-email&notifications=true", actorName,
		c.UnsubscribeURL(e.UserID, EventRequestDocumentAccess),
		c.T("{{ actorName }} is requesting access to “{{ documentTitle }}”", "actorName", actorName, "documentTitle", title),
		c.T("{{ actorName }} is requesting access to a document", "actorName", actorName),
		c.T("{{ actorName }} is requesting access to “{{ documentTitle }}”.", "actorName", actorName, "documentTitle", title),
		open,
		c.T("{{ actorName }} is requesting access to the", "actorName", actorName),
		P(Text(open), "."),
	), nil
}

// DocumentOwnerAddedEmail tells a user they were made an owner of a
// document.
type DocumentOwnerAddedEmail struct{ documentAdded }

func (*DocumentOwnerAddedEmail) Category() Category { return CategoryNotification }

func (e *DocumentOwnerAddedEmail) Build(c *Context) (*Content, error) {
	document, err := c.find("documents", e.DocumentID, true)
	if err != nil || document == nil || !isOwner(document, e.UserID) {
		return nil, err
	}
	title := displayTitle(document)
	return documentEmail(c, document, e.TeamURL, "?ref=notification-email", e.ActorName,
		c.UnsubscribeURL(e.UserID, EventAddOwnerToDocument),
		c.T("{{ actorName }} made you an owner of “{{ documentTitle }}”", "actorName", e.ActorName, "documentTitle", title),
		c.T("{{ actorName }} made you an owner of a document", "actorName", e.ActorName),
		c.T("{{ actorName }} made you an owner of “{{ documentTitle }}”.", "actorName", e.ActorName, "documentTitle", title),
		c.T("View Document"),
		c.T("{{ actorName }} made you an owner of the", "actorName", e.ActorName),
	), nil
}

// DocumentSharedEmail tells a user they, or a group they are in, were
// added to a document.
type DocumentSharedEmail struct {
	documentAdded
	MembershipID string `json:"membershipId,omitempty"`
}

func (*DocumentSharedEmail) Category() Category { return CategoryNotification }

func (e *DocumentSharedEmail) Build(c *Context) (*Content, error) {
	if e.MembershipID == "" {
		return nil, nil
	}
	document, err := c.find("documents", e.DocumentID, true)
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
	if membership.GetString("permission") == "read" {
		permission = c.T("view")
	}
	title := displayTitle(document)
	return documentEmail(c, document, e.TeamURL, "?ref=notification-email", e.ActorName,
		c.UnsubscribeURL(e.UserID, EventAddUserToDocument),
		c.T("{{ actorName }} shared “{{ documentTitle }}” with you", "actorName", e.ActorName, "documentTitle", title),
		c.T("{{ actorName }} shared a document", "actorName", e.ActorName),
		c.T("{{ actorName }} shared “{{ documentTitle }}” with you.", "actorName", e.ActorName, "documentTitle", title),
		c.T("View Document"),
		c.T("{{ actorName }} invited you to {{ permission }} the", "actorName", e.ActorName, "permission", permission),
	), nil
}
