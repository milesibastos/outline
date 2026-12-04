package mcp_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/mcp"
	"github.com/milesibastos/outline/pocketbase/internal/revisions"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// These tests port server/mcp/tools/revisions.test.ts.

// changesFixture is a document of the fixture's user and a clock that
// dates each edit a second after the last, so revisions have distinct
// times.
type changesFixture struct {
	*fixture
	doc   *core.Record
	clock time.Time
}

func setupChanges(t *testing.T) *changesFixture {
	f := setup(t)
	return &changesFixture{fixture: f, doc: f.document(t, f.user, f.collection(t, f.user, map[string]any{}), "Initial"), clock: time.Now().Add(-time.Hour)}
}

// setText applies markdown to the document as user, without a revision.
func (f *changesFixture) setText(t *testing.T, user *core.Record, text string) {
	t.Helper()
	data, err := f.content.MarkdownToProsemirror(context.Background(), text)
	if err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(time.Second)
	at, _ := types.ParseDateTime(f.clock)
	_, err = f.app.DB().Update("documents", dbx.Params{
		"content": string(data), "text": text, "lastModifiedById": user.Id, "updatedAt": at.String(),
	}, dbx.HashExp{"id": f.doc.Id}).Execute()
	if err != nil {
		t.Fatal(err)
	}
	f.doc = f.reload(t, f.doc)
}

// edit applies markdown to the document as user and saves a revision.
func (f *changesFixture) edit(t *testing.T, user *core.Record, text string, collaborators ...string) *core.Record {
	t.Helper()
	f.setText(t, user, text)
	rev, err := revisions.CreateFromDocument(context.Background(), f.app, f.events, f.doc, collaborators)
	if err != nil {
		t.Fatal(err)
	}
	return rev
}

// revisionAt saves a revision of the document as it is now, dated at.
func (f *changesFixture) revisionAt(t *testing.T, at time.Time) *core.Record {
	t.Helper()
	rev, err := revisions.BuildFromDocument(f.app, f.doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.app.Save(rev); err != nil {
		t.Fatal(err)
	}
	dt, _ := types.ParseDateTime(at)
	if _, err := f.app.DB().Update("revisions", dbx.Params{"createdAt": dt.String()}, dbx.HashExp{"id": rev.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	return rev
}

type changes struct {
	Document struct{ ID string }
	From     struct {
		RevisionID *string `json:"revisionId"`
		Current    bool
		CreatedAt  *string
	}
	To struct {
		RevisionID     *string `json:"revisionId"`
		Current        bool
		UnsavedEditsBy *struct{ ID, Name string } `json:"unsavedEditsBy"`
	}
	Title *struct {
		Before *string
		After  string
	}
	Revisions []struct {
		ID     string
		Author *struct{ ID, Name string }
	}
	RevisionCount int
	HasChanges    bool
	TooLarge      bool
}

func (c changes) revisionIDs() []string {
	out := []string{}
	for _, r := range c.Revisions {
		out = append(out, r.ID)
	}
	return out
}

// changes calls get_document_changes, expecting it to succeed.
func (f *changesFixture) changes(t *testing.T, token string, args map[string]any) (changes, string) {
	t.Helper()
	args["id"] = f.doc.Id
	res := f.callTool(t, token, "get_document_changes", args)
	texts := res.texts()
	if res.isError() || len(texts) != 2 {
		t.Fatalf("get_document_changes %v: %v", args, texts)
	}
	var meta changes
	if err := json.Unmarshal([]byte(texts[0]), &meta); err != nil {
		t.Fatal(err)
	}
	return meta, texts[1]
}

func (f *changesFixture) other(t *testing.T) *core.Record {
	return testutil.User(t, f.app, f.team, "other"+nextName()+"@acme.test", "member")
}

func id(r *core.Record) *string { return &r.Id }

func eq(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func TestDocumentChangesFromRevision(t *testing.T) {
	f := setupChanges(t)
	other := f.other(t)
	first := f.edit(t, f.user, "First line\n\nSecond line")
	second := f.edit(t, other, "First line\n\nChanged line")

	meta, diff := f.changes(t, f.token(t, f.user), map[string]any{"from": first.Id})
	for _, want := range []string{"-Second line", "+Changed line", " First line"} {
		if !strings.Contains(diff, want) {
			t.Fatalf("diff has no %q:\n%s", want, diff)
		}
	}
	if !eq(meta.From.RevisionID, id(first)) || !meta.To.Current || meta.To.UnsavedEditsBy != nil || !meta.HasChanges {
		t.Fatalf("meta %+v", meta)
	}
	if len(meta.Revisions) != 1 || meta.Revisions[0].ID != second.Id || meta.Revisions[0].Author == nil ||
		meta.Revisions[0].Author.ID != other.Id || meta.Revisions[0].Author.Name != other.GetString("name") {
		t.Fatalf("revisions %+v", meta.Revisions)
	}
}

func TestDocumentChangesUnsaved(t *testing.T) {
	f := setupChanges(t)
	first := f.edit(t, f.user, "Original")
	f.setText(t, f.user, "Unsaved")

	meta, diff := f.changes(t, f.token(t, f.user), map[string]any{"from": first.Id})
	if !strings.Contains(diff, "-Original") || !strings.Contains(diff, "+Unsaved") {
		t.Fatalf("diff:\n%s", diff)
	}
	if len(meta.Revisions) != 0 || meta.To.UnsavedEditsBy == nil || meta.To.UnsavedEditsBy.ID != f.doc.GetString("lastModifiedById") {
		t.Fatalf("meta %+v", meta)
	}
}

func TestDocumentChangesBetweenRevisions(t *testing.T) {
	f := setupChanges(t)
	first := f.edit(t, f.user, "One")
	second := f.edit(t, f.user, "Two")
	f.edit(t, f.user, "Three")

	meta, diff := f.changes(t, f.token(t, f.user), map[string]any{"from": first.Id, "to": second.Id})
	if !strings.Contains(diff, "-One") || !strings.Contains(diff, "+Two") || strings.Contains(diff, "Three") {
		t.Fatalf("diff:\n%s", diff)
	}
	if !eq(meta.To.RevisionID, id(second)) || !slices.Equal(meta.revisionIDs(), []string{second.Id}) {
		t.Fatalf("meta %+v", meta)
	}
}

func TestDocumentChangesMyLastEdit(t *testing.T) {
	f := setupChanges(t)
	token := f.token(t, f.user)
	other := f.other(t)
	mine := f.edit(t, f.user, "Mine")
	theirs := f.edit(t, other, "Theirs")

	meta, diff := f.changes(t, token, map[string]any{"from": "my_last_edit"})
	if !strings.Contains(diff, "-Mine") || !strings.Contains(diff, "+Theirs") || !slices.Equal(meta.revisionIDs(), []string{theirs.Id}) {
		t.Fatalf("meta %+v, diff:\n%s", meta, diff)
	}

	// With the range ending at a revision, the current document cannot be
	// the start even when the user edited it last.
	f.setText(t, f.user, "Unsaved")
	meta, diff = f.changes(t, token, map[string]any{"from": "my_last_edit", "to": theirs.Id})
	if !eq(meta.From.RevisionID, id(mine)) || !strings.Contains(diff, "-Mine") || !strings.Contains(diff, "+Theirs") {
		t.Fatalf("meta %+v, diff:\n%s", meta, diff)
	}

	// The current document is the start when the user edited it last.
	meta, diff = f.changes(t, token, map[string]any{"from": "my_last_edit"})
	if meta.From.RevisionID != nil || !meta.From.Current || meta.HasChanges || len(meta.Revisions) != 0 || diff != "No changes to the document content." {
		t.Fatalf("meta %+v, diff:\n%s", meta, diff)
	}
}

func TestDocumentChangesMyLastEditCollaborated(t *testing.T) {
	f := setupChanges(t)
	other := f.other(t)
	shared := f.edit(t, other, "Shared", other.Id, f.user.Id)
	f.edit(t, other, "Later")

	meta, diff := f.changes(t, f.token(t, f.user), map[string]any{"from": "my_last_edit"})
	if !eq(meta.From.RevisionID, id(shared)) || !strings.Contains(diff, "+Later") {
		t.Fatalf("meta %+v, diff:\n%s", meta, diff)
	}
}

func TestDocumentChangesFromTime(t *testing.T) {
	f := setupChanges(t)
	token := f.token(t, f.user)
	f.setText(t, f.user, "Before")
	first := f.revisionAt(t, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	second := f.edit(t, f.user, "After")

	meta, diff := f.changes(t, token, map[string]any{"from": "2026-01-02T00:00:00Z"})
	if !eq(meta.From.RevisionID, id(first)) || !strings.Contains(diff, "-Before") || !strings.Contains(diff, "+After") ||
		!slices.Equal(meta.revisionIDs(), []string{second.Id}) {
		t.Fatalf("meta %+v, diff:\n%s", meta, diff)
	}

	// Before the first revision, the document is empty.
	for _, from := range []string{"2000-01-01T00:00:00Z", "2000-01-01"} {
		meta, diff = f.changes(t, token, map[string]any{"from": from})
		if meta.From.RevisionID != nil || !strings.Contains(diff, "+After") || meta.Title == nil || meta.Title.Before != nil {
			t.Fatalf("%s: meta %+v, diff:\n%s", from, meta, diff)
		}
		if meta.From.CreatedAt == nil || *meta.From.CreatedAt != "2000-01-01T00:00:00.000Z" {
			t.Fatalf("%s: from %+v", from, meta.From)
		}
	}

	// A time after the latest edit is the current document.
	f.setText(t, f.user, "Unsaved")
	after := f.doc.GetDateTime("updatedAt").Time().Add(time.Second).UTC().Format(time.RFC3339Nano)
	meta, diff = f.changes(t, token, map[string]any{"from": after})
	if !meta.From.Current || meta.HasChanges || diff != "No changes to the document content." {
		t.Fatalf("meta %+v, diff:\n%s", meta, diff)
	}
}

func TestDocumentChangesBoundedByDocument(t *testing.T) {
	f := setupChanges(t)
	first := f.edit(t, f.user, "Saved")
	f.revisionAt(t, f.doc.GetDateTime("updatedAt").Time().Add(time.Minute))

	meta, _ := f.changes(t, f.token(t, f.user), map[string]any{"from": first.Id})
	if len(meta.Revisions) != 0 || meta.RevisionCount != 0 || meta.To.UnsavedEditsBy != nil {
		t.Fatalf("meta %+v", meta)
	}
}

func TestDocumentChangesSlug(t *testing.T) {
	f := setupChanges(t)
	first := f.edit(t, f.user, "One")
	second := f.edit(t, f.user, "Two")
	slug := strings.TrimPrefix(urls.DocumentPath(f.doc.GetString("title"), f.doc.GetString("urlId")), "/doc/")

	res := f.callTool(t, f.token(t, f.user), "get_document_changes", map[string]any{"id": slug, "from": first.Id})
	texts := res.texts()
	if res.isError() || len(texts) != 2 {
		t.Fatalf("slug %q: %v", slug, texts)
	}
	var meta changes
	if err := json.Unmarshal([]byte(texts[0]), &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Document.ID != f.doc.Id || !slices.Equal(meta.revisionIDs(), []string{second.Id}) ||
		!strings.Contains(texts[1], "-One") || !strings.Contains(texts[1], "+Two") {
		t.Fatalf("meta %+v, diff:\n%s", meta, texts[1])
	}
}

func TestDocumentChangesNone(t *testing.T) {
	f := setupChanges(t)
	first := f.edit(t, f.user, "Same")
	meta, diff := f.changes(t, f.token(t, f.user), map[string]any{"from": first.Id})
	if meta.HasChanges || diff != "No changes to the document content." {
		t.Fatalf("meta %+v, diff:\n%s", meta, diff)
	}
}

func TestDocumentChangesTooLarge(t *testing.T) {
	f := setupChanges(t)
	// Swapped lines are the case the diff has to search for, which is where
	// it checks its deadline; Node's test mocks toMarkdownDiff instead.
	first := f.edit(t, f.user, "One\n\nTwo")
	f.edit(t, f.user, "Two\n\nOne")
	mcp.SetDiffTimeout(t, 0)

	meta, diff := f.changes(t, f.token(t, f.user), map[string]any{"from": first.Id})
	if !meta.TooLarge || !meta.HasChanges || len(meta.Revisions) != 1 || !strings.Contains(diff, "too large") {
		t.Fatalf("meta %+v, diff:\n%s", meta, diff)
	}
}

func TestDocumentChangesRejected(t *testing.T) {
	f := setupChanges(t)
	token := f.token(t, f.user)
	other := f.document(t, f.user, f.collection(t, f.user, map[string]any{}), "Other")
	foreign, err := revisions.CreateFromDocument(context.Background(), f.app, f.events, other, nil)
	if err != nil {
		t.Fatal(err)
	}
	theirs := f.edit(t, f.other(t), "Theirs")
	rejected := func(token string, args map[string]any) toolResult {
		t.Helper()
		args["id"] = f.doc.Id
		res := f.callTool(t, token, "get_document_changes", args)
		if !res.isError() {
			t.Fatalf("accepted %v: %v", args, res.texts())
		}
		return res
	}

	// A revision of another document, values that are no from, and
	// my_last_edit for a user without revisions.
	for _, from := range []string{foreign.Id, "yesterday", "1", "2026-10-20T10:00", "not-a-uuid", "my_last_edit"} {
		rejected(token, map[string]any{"from": from})
	}
	rejected(token, map[string]any{"from": theirs.Id, "to": foreign.Id})

	// A missing document is not found, as with rejectOnEmpty.
	missing := f.callTool(t, token, "get_document_changes", map[string]any{"id": "7d4f1b52-1c1e-4f7a-9a0b-2c3d4e5f6a7b", "from": theirs.Id})
	if !missing.isError() || strings.Join(missing.texts(), "") != "Resource not found" {
		t.Fatalf("missing document: %v", missing.texts())
	}

	// A document of another workspace is not shown.
	secret := f.edit(t, f.user, "Secret")
	if res := rejected(f.token(t, f.stranger(t)), map[string]any{"from": secret.Id}); strings.Contains(strings.Join(res.texts(), ""), "Secret") {
		t.Fatalf("stranger: %v", res.texts())
	}
}

func TestDocumentChangesScopes(t *testing.T) {
	f := setupChanges(t)
	rev := f.edit(t, f.user, "Content")
	var names []string
	for _, tool := range result(t, f.post(headers(f.token(t, f.user, "documents:read")), request("tools/list", nil)))["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	if !slices.Contains(names, "fetch") || slices.Contains(names, "get_document_changes") {
		t.Fatalf("documents:read lists %v", names)
	}
	if res := f.callTool(t, f.token(t, f.user, "read"), "get_document_changes", map[string]any{"id": f.doc.Id, "from": rev.Id}); res.isError() {
		t.Fatalf("read scope: %v", res.texts())
	}
}
