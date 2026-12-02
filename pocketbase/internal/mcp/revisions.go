package mcp

import (
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"time"
	"unicode/utf16"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/documents"
	"github.com/milesibastos/outline/pocketbase/internal/linediff"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/revisions"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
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

var (
	// isoDateTime is z.iso.datetime({ offset: true }); isoDate is z.iso.date().
	isoDateTime = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2})$`)
	isoDate     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

// parseFrom reads a from value that is a timestamp, and reports whether it
// is one.
func parseFrom(from string) (time.Time, bool) {
	if isoDate.MatchString(from) {
		t, err := time.Parse(time.DateOnly, from)
		return t, err == nil
	}
	if !isoDateTime.MatchString(from) {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04Z07:00"} {
		if t, err := time.Parse(layout, from); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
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
	doc, err := documents.Load(c.Request, app, args.String("id"), "listRevisions", true)
	if err != nil {
		return nil, err
	}

	// History remains visible for a document in the trash, but only to
	// those that could restore it.
	if doc.GetString("deletedAt") != "" && !policy.CanDocument(c.Actor, "restore", doc) {
		return nil, api.AuthorizationError()
	}

	from, to := args.String("from"), args.String("to")
	var end *core.Record
	if to != "" {
		if end, err = findRevision(app, doc.Id, to); err != nil {
			return nil, err
		}
	}
	start, err := c.resolveStart(doc.Record, from, to == "")
	if err != nil {
		return nil, err
	}
	var startedAt time.Time
	switch {
	case start == doc.Record:
		startedAt = doc.GetDateTime("updatedAt").Time()
	case start != nil:
		startedAt = start.GetDateTime("createdAt").Time()
	default:
		startedAt, _ = parseFrom(from)
	}

	// History is bounded by the loaded document, so that edits saved during
	// this request cannot appear in the list but not in the diff.
	after := doc.Record
	endedAt := doc.GetDateTime("updatedAt").Time()
	if end != nil {
		after, endedAt = end, end.GetDateTime("createdAt").Time()
	}
	if !startedAt.IsZero() && startedAt.After(endedAt) {
		return nil, api.ValidationError("from must be earlier than to")
	}

	where := []dbx.Expression{
		dbx.HashExp{"documentId": doc.Id, "deletedAt": ""},
		dbx.NewExp("[[createdAt]] <= {:end}", dbx.Params{"end": dateTime(endedAt)}),
	}
	if !startedAt.IsZero() {
		where = append(where, dbx.NewExp("[[createdAt]] > {:start}", dbx.Params{"start": dateTime(startedAt)}))
	}
	var listed []*core.Record
	err = app.RecordQuery(revisions.Collection).AndWhere(dbx.And(where...)).
		OrderBy("createdAt DESC").Limit(maxRevisions).All(&listed)
	if err != nil {
		return nil, err
	}
	count, err := app.CountRecords(revisions.Collection, where...)
	if err != nil {
		return nil, err
	}

	diff, ok, err := c.markdownDiff(start, after)
	if err != nil {
		return nil, err
	}

	// The newest edits are saved as a revision after a delay, so the
	// current document can be ahead of the latest revision.
	unsaved := false
	if end == nil {
		latest, err := revisions.FindAt(app, doc.Id, endedAt)
		if err != nil {
			return nil, err
		}
		unsaved = latest == nil || latest.GetString("title") != doc.GetString("title") ||
			!jsonEqual(storedData(latest), storedData(doc.Record))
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

	tooLarge := !ok
	units := utf16.Encode([]rune(diff))
	truncated := len(units) > maxDiffLength
	startTitle := ""
	if start != nil {
		startTitle = start.GetString("title")
	}
	titleChanged := startTitle != after.GetString("title")

	diffText := diff
	switch {
	case tooLarge:
		diffText = "The changes are too large to show as a diff, use a shorter range or fetch the document."
	case truncated:
		diffText = string(utf16.Decode(units[:maxDiffLength])) + "\n[Diff truncated, use a shorter range to see all changes]"
	case diff == "":
		diffText = "No changes to the document content."
	}

	title := doc.GetString("title")
	meta := map[string]any{
		"document": map[string]any{
			"id":    doc.Id,
			"title": title,
			"url":   c.absolute(urls.DocumentPath(title, doc.GetString("urlId"))),
		},
		"from":          c.fromState(start, doc.Record, startedAt),
		"revisions":     presented,
		"revisionCount": count,
		"hasChanges":    tooLarge || diff != "" || titleChanged,
	}
	if end != nil {
		meta["to"] = map[string]any{"revisionId": end.Id, "createdAt": present.Time(end.GetDateTime("createdAt"))}
	} else {
		state := map[string]any{"revisionId": nil, "current": true, "updatedAt": present.Time(doc.GetDateTime("updatedAt"))}
		if unsaved {
			state["unsavedEditsBy"] = presentAuthor(users[doc.GetString("lastModifiedById")])
		}
		meta["to"] = state
	}
	if titleChanged {
		var before any
		if start != nil {
			before = startTitle
		}
		meta["title"] = map[string]any{"before": before, "after": after.GetString("title")}
	}
	if truncated {
		meta["truncated"] = true
	}
	if tooLarge {
		meta["tooLarge"] = true
	}
	return &Result{Content: []Content{JSONText(meta), Text(diffText)}}, nil
}

// resolveStart is the state of the document to compare from: a revision,
// the current document, or nil when the document had no revision at the
// time. allowCurrent is whether the current document can be the start.
func (c *call) resolveStart(doc *core.Record, from string, allowCurrent bool) (*core.Record, error) {
	app := c.E.App
	if from == myLastEdit {
		// The latest edit may not be saved as a revision yet, so when it is
		// the current user's, the current document is the state after it.
		if allowCurrent && doc.GetString("lastModifiedById") == c.Actor.ID() {
			return doc, nil
		}
		rev, err := revisions.FindLatestByUser(app, doc.Id, c.Actor.ID())
		if err == nil && rev == nil {
			err = api.ValidationError("The current user has no revisions on this document")
		}
		return rev, err
	}
	at, ok := parseFrom(from)
	if !ok {
		return findRevision(app, doc.Id, from)
	}

	// Edits may not be saved as a revision yet, so a time after the latest
	// edit is the current document.
	if allowCurrent && !at.Before(doc.GetDateTime("updatedAt").Time()) {
		return doc, nil
	}
	return revisions.FindAt(app, doc.Id, at)
}

// fromState is the tool's description of where the changes start.
func (c *call) fromState(start, doc *core.Record, startedAt time.Time) map[string]any {
	switch {
	case start == nil:
		var at any
		if !startedAt.IsZero() {
			at = jsTime(startedAt)
		}
		return map[string]any{"revisionId": nil, "createdAt": at}
	case start == doc:
		return map[string]any{"revisionId": nil, "current": true, "createdAt": jsTime(startedAt)}
	}
	return map[string]any{"revisionId": start.Id, "createdAt": present.Time(start.GetDateTime("createdAt"))}
}

// jsTime is t as JSON.stringify writes a Date.
func jsTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// dateTime is t as PocketBase stores and compares dates.
func dateTime(t time.Time) string {
	dt, _ := types.ParseDateTime(t)
	return dt.String()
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

// markdownDiff is DocumentHelper.toMarkdownDiff: the unified diff of the
// raw markdown of the two states, where a nil state is empty. ok is false
// when the diff did not complete in time.
func (c *call) markdownDiff(before, after *core.Record) (diff string, ok bool, err error) {
	texts := make([]string, 2)
	for i, rec := range []*core.Record{before, after} {
		if rec == nil {
			continue
		}
		data, err := content.DocumentData(c.Ctx, c.deps.Content, storedData(rec), rec.GetString("state"), rec.GetString("text"))
		if err != nil {
			return "", false, err
		}
		if texts[i], err = c.deps.Content.ProsemirrorToRawMarkdown(c.Ctx, data); err != nil {
			return "", false, err
		}
	}
	diff, ok = linediff.Unified(texts[0], texts[1], diffContext, time.Now().Add(diffTimeout))
	return diff, ok, nil
}

// storedData is a record's stored content JSON, or nil when it has none.
func storedData(rec *core.Record) content.Data {
	raw, _ := rec.GetRaw("content").(types.JSONRaw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return content.Data(raw)
}

// jsonEqual reports whether two JSON values are deeply equal
// (fast-deep-equal).
func jsonEqual(a, b content.Data) bool {
	var x, y any
	if a != nil && json.Unmarshal(a, &x) != nil || b != nil && json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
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
