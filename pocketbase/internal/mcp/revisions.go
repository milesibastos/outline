package mcp

import (
	"net/http"
	"slices"
	"time"
	"unicode/utf16"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/filter"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/revisions"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file ports server/mcp/tools/revisions.ts. The tool only reads, so
// it reads the models directly, as the Node tool does, rather than through
// an API route.

const (
	// myLastEdit is the from value that selects the latest revision by
	// the current user.
	myLastEdit = "my_last_edit"

	// maxRevisions is the most revisions listed in a response.
	maxRevisions = 25

	// maxDiffLength is the most diff characters returned in a response,
	// counted in UTF-16 code units as JavaScript does.
	maxDiffLength = 50_000

	// diffContext is DocumentHelper.toMarkdownDiff's default.
	diffContext = 2
)

// diffTimeout is MarkdownDiffTimeout, how long a diff may take; tests
// shorten it.
var diffTimeout = 500 * time.Millisecond

// parseFrom reads a from value that is a timestamp, and reports whether it
// is one.
func parseFrom(from string) (types.DateTime, bool) {
	t, ok := filter.ParseISODate(from)
	if !ok {
		return types.DateTime{}, false
	}
	dt, err := types.ParseDateTime(t)
	return dt, err == nil
}

// checkFrom is the union of z.uuid(), z.iso.datetime({ offset: true }),
// z.iso.date() and z.literal("my_last_edit").
func checkFrom(from string) string {
	if from == myLastEdit || checkFormat(from, "uuid") == "" {
		return ""
	}
	if _, ok := parseFrom(from); ok {
		return ""
	}
	return "Invalid input"
}

func revisionTools(c *call) []*Tool {
	if !c.can("revisions.list") || !c.can("revisions.info") {
		return nil
	}
	return []*Tool{{
		Name:        "get_document_changes",
		Title:       "Get document changes",
		Description: `Shows what changed in a document between two points in its history, and who changed it. Returns the revisions in the range with their authors, followed by a unified diff of the document markdown. Lines starting with "-" were removed and lines starting with "+" were added. Added and unchanged lines are verbatim markdown of the newer version, so when the range ends at the current document they can be used as findText with update_document in "patch" mode. Use this before editing a document that others may have changed, to review and merge their changes.`,
		Annotations: ReadOnly,
		Input: Schema{
			{Name: "id", Kind: String, Description: "The unique identifier of the document."},
			{
				Name: "from", Kind: String, Check: checkFrom,
				Description: `Where the changes start. One of: a revision ID from a previous call, an ISO 8601 date or timestamp with a time zone, or "` + myLastEdit + `" for the point after the current user's latest edit.`,
				JSON: map[string]any{"anyOf": []any{
					formatSchema(map[string]any{"type": "string"}, "uuid"),
					map[string]any{"type": "string", "format": "date-time"},
					map[string]any{"type": "string", "format": "date"},
					map[string]any{"type": "string", "const": myLastEdit},
				}},
			},
			{Name: "to", Kind: String, Optional: true, EmptyAsMissing: true, Description: "A revision ID where the changes end. Defaults to the current document, including edits that are not yet saved as a revision."},
		},
		Run: c.documentChanges,
	}}
}

func (c *call) documentChanges(args Args) (*Result, error) {
	app := c.E.App

	// Like Document.findByPk with rejectOnEmpty, a missing document is not
	// found, where revisions.list gives the authorization error.
	rec, err := documents.Find(app, args.String("id"), true)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.GetBool("template") {
		return nil, api.NotFoundError()
	}
	doc, err := revisions.LoadHistory(c.Request, app, rec.Id)
	if err != nil {
		return nil, err
	}
	var end *core.Record
	if to := args.String("to"); to != "" {
		if end, err = findRevision(app, doc.Id, to); err != nil {
			return nil, err
		}
	}
	start, startedAt, err := c.resolveStart(doc.Record, args.String("from"), end == nil)
	if err != nil {
		return nil, err
	}

	// History is bounded by the loaded document, so that edits saved during
	// this request cannot appear in the list but not in the diff.
	after, endedAt := doc.Record, doc.GetDateTime("updatedAt")
	if end != nil {
		after, endedAt = end, end.GetDateTime("createdAt")
	}
	if !startedAt.IsZero() && startedAt.After(endedAt) {
		return nil, api.ValidationError("from must be earlier than to")
	}
	listed, count, err := revisions.InRange(app, doc.Id, startedAt, endedAt, maxRevisions)
	if err != nil {
		return nil, err
	}
	diff, complete, err := c.markdownDiff(start, after)
	if err != nil {
		return nil, err
	}

	// The newest edits are saved as a revision after a delay, so the
	// current document can be ahead of the latest revision.
	unsaved := false
	if end == nil {
		latest, err := revisions.FindAt(app, doc.Id, endedAt.Time())
		if err != nil {
			return nil, err
		}
		unsaved = latest == nil || latest.GetString("title") != doc.GetString("title") ||
			!content.Equal(records.JSON(latest, "content"), records.JSON(doc.Record, "content"))
	}

	slices.Reverse(listed)
	users, err := revisionUsers(app, doc.GetString("teamId"), listed, doc.GetString("lastModifiedById"))
	if err != nil {
		return nil, err
	}
	presented := make([]any, len(listed))
	for i, rev := range listed {
		collaborators := []any{}
		for _, id := range rev.GetStringSlice("collaboratorIds") {
			if u := users[id]; u != nil && id != rev.GetString("userId") {
				collaborators = append(collaborators, presentAuthor(u))
			}
		}
		presented[i] = map[string]any{
			"id":            rev.Id,
			"name":          present.Nullable(rev.GetString("name")),
			"createdAt":     present.Time(rev.GetDateTime("createdAt")),
			"author":        presentAuthor(users[rev.GetString("userId")]),
			"collaborators": collaborators,
		}
	}

	from := map[string]any{"revisionId": nil, "createdAt": present.Time(startedAt)}
	switch {
	case start == doc.Record:
		from["current"] = true
	case start != nil:
		from["revisionId"] = start.Id
	}
	to := map[string]any{"revisionId": nil, "current": true, "updatedAt": present.Time(endedAt)}
	if end != nil {
		to = map[string]any{"revisionId": end.Id, "createdAt": present.Time(endedAt)}
	} else if unsaved {
		to["unsavedEditsBy"] = presentAuthor(users[doc.GetString("lastModifiedById")])
	}
	title := doc.GetString("title")
	meta := map[string]any{
		"document": map[string]any{
			"id":    doc.Id,
			"title": title,
			"url":   c.absolute(urls.DocumentPath(title, doc.GetString("urlId"))),
		},
		"from":          from,
		"to":            to,
		"revisions":     presented,
		"revisionCount": count,
		"hasChanges":    !complete || diff != "",
	}
	var titleBefore any
	if start != nil {
		titleBefore = start.GetString("title")
	}
	if before, _ := titleBefore.(string); before != after.GetString("title") {
		meta["title"] = map[string]any{"before": titleBefore, "after": after.GetString("title")}
		meta["hasChanges"] = true
	}

	text, truncated := truncateUTF16(diff, maxDiffLength)
	switch {
	case !complete:
		meta["tooLarge"] = true
		text = "The changes are too large to show as a diff, use a shorter range or fetch the document."
	case truncated:
		meta["truncated"] = true
		text += "\n[Diff truncated, use a shorter range to see all changes]"
	case diff == "":
		text = "No changes to the document content."
	}
	return &Result{Content: []Content{JSONText(meta), Text(text)}}, nil
}

// resolveStart is the state of the document to compare from, a revision
// or the current document, and when it begins. The start is nil when the
// document had no revision at the time. allowCurrent is whether the
// current document can be the start.
func (c *call) resolveStart(doc *core.Record, from string, allowCurrent bool) (*core.Record, types.DateTime, error) {
	app := c.E.App
	var (
		start *core.Record
		err   error
	)
	at, isTime := parseFrom(from)
	switch {
	case from == myLastEdit:
		// The latest edit may not be saved as a revision yet, so when it is
		// the current user's, the current document is the state after it.
		if allowCurrent && doc.GetString("lastModifiedById") == c.Actor.ID() {
			return doc, doc.GetDateTime("updatedAt"), nil
		}
		start, err = revisions.FindLatestByUser(app, doc.Id, c.Actor.ID())
		if err == nil && start == nil {
			err = api.ValidationError("The current user has no revisions on this document")
		}
	case !isTime:
		start, err = findRevision(app, doc.Id, from)

	// Edits may not be saved as a revision yet, so a time after the latest
	// edit is the current document.
	case allowCurrent && !at.Before(doc.GetDateTime("updatedAt")):
		return doc, doc.GetDateTime("updatedAt"), nil
	default:
		if start, err = revisions.FindAt(app, doc.Id, at.Time()); start == nil {
			return nil, at, err
		}
	}
	if err != nil {
		return nil, types.DateTime{}, err
	}
	return start, start.GetDateTime("createdAt"), nil
}

// findRevision is the revision of the document with the id, or the Node
// tool's not found error.
func findRevision(app core.App, documentID, id string) (*core.Record, error) {
	rev, err := revisions.FindByIDForDocument(app, id, documentID)
	if err == nil && rev == nil {
		err = &api.Error{Status: http.StatusNotFound, ID: "not_found", Message: "Revision not found"}
	}
	return rev, err
}

// markdownDiff is DocumentHelper.toMarkdownDiff of two states of the
// document, where a nil state is empty.
func (c *call) markdownDiff(before, after *core.Record) (string, bool, error) {
	data := make([]content.Data, 2)
	for i, rec := range []*core.Record{before, after} {
		if rec == nil {
			continue
		}
		var err error
		data[i], err = content.DocumentData(c.Ctx, c.deps.Content, records.JSON(rec, "content"), rec.GetString("state"), rec.GetString("text"))
		if err != nil {
			return "", false, err
		}
	}
	return content.MarkdownDiff(c.Ctx, c.deps.Content, data[0], data[1], diffContext, diffTimeout)
}

// truncateUTF16 cuts s to at most n UTF-16 code units, as JavaScript's
// slice does, and reports whether it was cut.
func truncateUTF16(s string, n int) (string, bool) {
	// A string has at least as many bytes as UTF-16 code units.
	if len(s) <= n {
		return s, false
	}
	units := 0
	for i, r := range s {
		if units += utf16.RuneLen(r); units > n {
			return s[:i], true
		}
	}
	return s, false
}

// revisionUsers are the authors and collaborators of the revisions, and
// the user with extraID, of the team, including deleted users.
func revisionUsers(app core.App, teamID string, revs []*core.Record, extraID string) (map[string]*core.Record, error) {
	ids := []string{extraID}
	for _, rev := range revs {
		ids = append(append(ids, rev.GetString("userId")), rev.GetStringSlice("collaboratorIds")...)
	}
	users, err := present.ByID(app, "users", ids)
	if err != nil {
		return nil, err
	}
	for id, u := range users {
		if u.GetString("teamId") != teamID {
			delete(users, id)
		}
	}
	return users, nil
}

// presentAuthor is the tool's presentUser: a user's id and name, or nil.
func presentAuthor(u *core.Record) any {
	if u == nil {
		return nil
	}
	return map[string]any{"id": u.Id, "name": u.GetString("name")}
}
