package collab_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/collab"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/kv"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

const secret = "test-secret"

type recorder struct {
	mu     sync.Mutex
	events []events.Event
}

func (r *recorder) Publish(_ core.App, e events.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	return nil
}

// disconnects records the access changes reported to the sidecar.
type disconnects chan content.DisconnectTarget

func (disconnects) Reload(context.Context, string) error { return nil }

func (d disconnects) Disconnect(_ context.Context, target content.DisconnectTarget) error {
	d <- target
	return nil
}

type env struct {
	t       *testing.T
	app     core.App
	handler http.Handler
	pub     *recorder
	closed  disconnects

	team, otherTeam           *core.Record
	editor, viewer, alien     *core.Record
	editorAccount, viewerAcct *core.Record
	collection, doc, otherDoc *core.Record
}

func newEnv(t *testing.T) *env {
	app := testutil.App(t)
	e := &env{t: t, app: app, pub: &recorder{}, closed: make(disconnects, 10)}

	e.team = testutil.Team(t, app, "Acme")
	e.otherTeam = testutil.Team(t, app, "Other")
	e.editorAccount = e.account("editor@acme.test")
	e.viewerAcct = e.account("viewer@acme.test")
	e.editor = testutil.Save(t, app, "users", map[string]any{"name": "Editor", "email": "editor@acme.test", "teamId": e.team.Id, "role": "member", "accountId": e.editorAccount.Id})
	e.viewer = testutil.Save(t, app, "users", map[string]any{"name": "Viewer", "email": "viewer@acme.test", "teamId": e.team.Id, "role": "viewer", "accountId": e.viewerAcct.Id})
	e.alien = testutil.User(t, app, e.otherTeam, "alien@other.test", "admin")
	e.collection = testutil.Save(t, app, "collections", map[string]any{"name": "Open", "permission": "read_write", "teamId": e.team.Id, "createdById": e.editor.Id, "urlId": urls.NewURLID()})
	e.doc = e.document(e.team, e.collection, e.editor)
	e.otherDoc = e.document(e.otherTeam, nil, e.alien)

	collab.Register(app, collab.Config{Secret: secret, Publisher: e.pub, Collaboration: e.closed})
	e.handler = testutil.Handler(t, app)
	return e
}

func (e *env) account(email string) *core.Record {
	accounts, err := e.app.FindCollectionByNameOrId(auth.AccountsCollection)
	if err != nil {
		e.t.Fatal(err)
	}
	a := core.NewRecord(accounts)
	a.SetEmail(email)
	a.SetRandomPassword()
	if err := e.app.Save(a); err != nil {
		e.t.Fatal(err)
	}
	return a
}

func (e *env) document(team, collection, author *core.Record) *core.Record {
	data := map[string]any{
		"title": "Doc", "urlId": urls.NewURLID(), "teamId": team.Id,
		"createdById": author.Id, "lastModifiedById": author.Id,
		"publishedAt": time.Now(), "text": "Hello",
	}
	if collection != nil {
		data["outlineCollectionId"] = collection.Id
	}
	return testutil.Save(e.t, e.app, "documents", data)
}

func (e *env) post(route string, body any, key string) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/internal/"+route, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	var data map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &data)
	return rec.Code, data
}

func (e *env) reload(r *core.Record) *core.Record {
	e.t.Helper()
	fresh, err := e.app.FindRecordById(r.Collection().Name, r.Id)
	if err != nil {
		e.t.Fatal(err)
	}
	return fresh
}

func collaborationToken(t *testing.T, account, team *core.Record) string {
	t.Helper()
	token, err := auth.NewCollaborationToken(account, team.Id)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestRoutesRequireTheSecret(t *testing.T) {
	e := newEnv(t)
	for _, key := range []string{"", "wrong"} {
		if status, _ := e.post("collaboration.load", map[string]any{"documentId": e.doc.Id}, key); status != http.StatusUnauthorized {
			t.Fatalf("key %q: status %d, want 401", key, status)
		}
	}
}

func TestAuthenticate(t *testing.T) {
	e := newEnv(t)
	token := collaborationToken(t, e.editorAccount, e.team)

	status, data := e.post("collaboration.authenticate", map[string]any{"token": token, "documentId": e.doc.Id}, secret)
	if status != http.StatusOK {
		t.Fatalf("status %d: %v", status, data)
	}
	if data["readOnly"] != false || data["documentId"] != e.doc.Id || data["stateGeneration"] != float64(0) {
		t.Fatalf("unexpected response %v", data)
	}
	if user := data["user"].(map[string]any); user["id"] != e.editor.Id {
		t.Fatalf("user %v", user)
	}
	expires, err := time.Parse(time.RFC3339, data["expiresAt"].(string))
	if err != nil || expires.Before(time.Now().Add(23*time.Hour)) {
		t.Fatalf("expiresAt %v: %v", data["expiresAt"], err)
	}

	// A session token opens collaboration too, as in the Node server.
	session, _ := auth.NewSessionToken(e.editorAccount, e.team.Id, "")
	if status, _ := e.post("collaboration.authenticate", map[string]any{"token": session, "documentId": e.doc.Id}, secret); status != http.StatusOK {
		t.Fatalf("session token: status %d", status)
	}

	// Viewers connect read only.
	viewerToken := collaborationToken(t, e.viewerAcct, e.team)
	if _, data := e.post("collaboration.authenticate", map[string]any{"token": viewerToken, "documentId": e.doc.Id}, secret); data["readOnly"] != true {
		t.Fatalf("viewer: %v", data)
	}

	// Another workspace's document is refused.
	if status, _ := e.post("collaboration.authenticate", map[string]any{"token": token, "documentId": e.otherDoc.Id}, secret); status != http.StatusForbidden {
		t.Fatalf("other workspace: status %d", status)
	}

	// So is a deleted document.
	e.doc.Set("deletedAt", time.Now())
	if err := e.app.Save(e.doc); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.post("collaboration.authenticate", map[string]any{"token": token, "documentId": e.doc.Id}, secret); status != http.StatusForbidden {
		t.Fatalf("deleted: status %d", status)
	}

	// And a bad token.
	if status, _ := e.post("collaboration.authenticate", map[string]any{"token": "nope", "documentId": e.doc.Id}, secret); status != http.StatusUnauthorized {
		t.Fatalf("bad token: status %d", status)
	}
}

func TestCollaborationTokensDoNotOpenTheAPI(t *testing.T) {
	app := testutil.App(t)
	cfg := auth.Config{}
	team := testutil.Team(t, app, "Acme")
	accounts, _ := app.FindCollectionByNameOrId(auth.AccountsCollection)
	account := core.NewRecord(accounts)
	account.SetEmail("ada@acme.test")
	account.SetRandomPassword()
	if err := app.Save(account); err != nil {
		t.Fatal(err)
	}
	testutil.Save(t, app, "users", map[string]any{"name": "Ada", "email": "ada@acme.test", "teamId": team.Id, "role": "member", "accountId": account.Id})

	token := collaborationToken(t, account, team)
	if _, err := auth.UserForToken(app, cfg, token, ""); err == nil {
		t.Fatal("a collaboration token opened the API")
	}
	if _, err := auth.UserForToken(app, cfg, token, "", auth.CollaborationScope); err != nil {
		t.Fatalf("collaboration scope: %v", err)
	}
}

func TestLoadAndInitialize(t *testing.T) {
	e := newEnv(t)
	before := e.reload(e.doc)
	status, data := e.post("collaboration.load", map[string]any{"documentId": e.doc.Id}, secret)
	if status != http.StatusOK || data["state"] != "" || data["text"] != "Hello" {
		t.Fatalf("load: %d %v", status, data)
	}

	first := base64.StdEncoding.EncodeToString([]byte("first"))
	second := base64.StdEncoding.EncodeToString([]byte("second"))
	if _, data := e.post("collaboration.initialize", map[string]any{"documentId": e.doc.Id, "stateGeneration": 0, "state": first}, secret); data["initialized"] != true {
		t.Fatalf("initialize: %v", data)
	}
	// The first state wins.
	if _, data := e.post("collaboration.initialize", map[string]any{"documentId": e.doc.Id, "stateGeneration": 0, "state": second}, secret); data["initialized"] != false || data["state"] != first {
		t.Fatalf("second initialize: %v", data)
	}
	if got := e.reload(e.doc); got.GetString("state") != first || !got.GetDateTime("updatedAt").Equal(before.GetDateTime("updatedAt")) {
		t.Fatalf("stored %q, updatedAt %v", got.GetString("state"), got.GetDateTime("updatedAt"))
	}
}

func TestStore(t *testing.T) {
	e := newEnv(t)
	state := base64.StdEncoding.EncodeToString([]byte("state"))
	content := map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph"}}}
	store := func(generation int, flattened bool) (int, map[string]any) {
		return e.post("collaboration.store", map[string]any{
			"documentId": e.doc.Id, "stateGeneration": generation, "state": state,
			"content": content, "text": "Changed", "flattened": flattened,
			"collaboratorIds": []string{e.viewer.Id, e.editor.Id},
			"editorVersion":   "15.0.0", "done": true,
		}, secret)
	}

	if status, data := store(0, false); status != http.StatusOK || data["reset"] != false {
		t.Fatalf("store: %d %v", status, data)
	}
	doc := e.reload(e.doc)
	var collaborators []string
	_ = doc.UnmarshalJSONField("collaboratorIds", &collaborators)
	if doc.GetString("state") != state || doc.GetString("text") != "Changed" ||
		doc.GetString("lastModifiedById") != e.editor.Id || doc.GetInt("revisionCount") != e.doc.GetInt("revisionCount")+1 ||
		doc.GetString("editorVersion") != "15.0.0" || len(collaborators) != 2 {
		t.Fatalf("stored %v", doc.PublicExport())
	}
	if len(e.pub.events) != 1 || e.pub.events[0].Name != "documents.update" || e.pub.events[0].ActorID != e.editor.Id || e.pub.events[0].Data["done"] != true {
		t.Fatalf("events %+v", e.pub.events)
	}

	// The save's editors are pending for the next revision, up to its sequence.
	sequence, _ := e.pub.events[0].Data["collaborators"].(int64)
	if ids, err := collab.Collaborators(e.app, e.doc.Id, sequence); err != nil || !slices.Equal(ids, []string{e.viewer.Id, e.editor.Id}) {
		t.Fatalf("pending collaborators %v %v", ids, err)
	}

	// Unchanged content saves nothing.
	store(0, false)
	if got := e.reload(e.doc); got.GetInt("revisionCount") != doc.GetInt("revisionCount") || len(e.pub.events) != 1 {
		t.Fatal("unchanged content was saved")
	}

	// A snapshot of another generation is refused.
	content["content"] = []any{}
	if _, data := store(1, false); data["reset"] != true {
		t.Fatalf("stale generation: %v", data)
	}

	// A flattened state starts a new generation.
	if _, data := store(0, true); data["reset"] != true {
		t.Fatalf("flattened: %v", data)
	}
	if got := e.reload(e.doc); got.GetInt("stateGeneration") != 1 {
		t.Fatalf("generation %d", got.GetInt("stateGeneration"))
	}
}

func TestView(t *testing.T) {
	e := newEnv(t)
	view := testutil.Save(t, e.app, "views", map[string]any{"documentId": e.doc.Id, "userId": e.editor.Id, "count": 1})
	if status, _ := e.post("collaboration.view", map[string]any{"documentId": e.doc.Id, "userId": e.editor.Id}, secret); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if e.reload(view).GetDateTime("lastEditingAt").IsZero() || e.reload(e.editor).GetDateTime("lastActiveAt").IsZero() {
		t.Fatal("view was not recorded")
	}
}

func TestInitializeRefusesStateOfChangedContent(t *testing.T) {
	e := newEnv(t)
	_, loaded := e.post("collaboration.load", map[string]any{"documentId": e.doc.Id}, secret)
	source, _ := loaded["source"].(string)
	if source == "" {
		t.Fatalf("load returned no source: %v", loaded)
	}

	// The API changes the content after the sidecar loaded it.
	doc := e.reload(e.doc)
	doc.Set("text", "Changed through the API")
	if err := e.app.Save(doc); err != nil {
		t.Fatal(err)
	}

	stale := base64.StdEncoding.EncodeToString([]byte("stale"))
	_, data := e.post("collaboration.initialize", map[string]any{"documentId": e.doc.Id, "stateGeneration": 0, "state": stale, "source": source}, secret)
	if data["initialized"] != false || data["state"] != "" || data["stateGeneration"] != float64(0) {
		t.Fatalf("initialize: %v", data)
	}
	if got := e.reload(e.doc).GetString("state"); got != "" {
		t.Fatalf("state of the old content was saved: %q", got)
	}

	// Built again from the current content, it is saved.
	_, loaded = e.post("collaboration.load", map[string]any{"documentId": e.doc.Id}, secret)
	fresh := base64.StdEncoding.EncodeToString([]byte("fresh"))
	if _, data := e.post("collaboration.initialize", map[string]any{"documentId": e.doc.Id, "stateGeneration": 0, "state": fresh, "source": loaded["source"]}, secret); data["initialized"] != true {
		t.Fatalf("initialize from the current content: %v", data)
	}
}

func TestStoreDoesNotAttributeToPermanentUsers(t *testing.T) {
	e := newEnv(t)
	state := base64.StdEncoding.EncodeToString([]byte("state"))
	content := map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph"}}}

	// Without an edit from a connection, the last editor stays.
	if status, data := e.post("collaboration.store", map[string]any{
		"documentId": e.doc.Id, "stateGeneration": 0, "state": state, "content": content,
		"collaboratorIds": []string{}, "permanentUserIds": []string{e.viewer.Id},
	}, secret); status != http.StatusOK {
		t.Fatalf("store: %d %v", status, data)
	}
	doc := e.reload(e.doc)
	var collaborators []string
	_ = doc.UnmarshalJSONField("collaboratorIds", &collaborators)
	if doc.GetString("lastModifiedById") != e.editor.Id {
		t.Fatalf("attributed to %q, want the previous editor", doc.GetString("lastModifiedById"))
	}
	if len(collaborators) != 2 || collaborators[1] != e.viewer.Id {
		t.Fatalf("collaborators %v", collaborators)
	}
}

// TestStoreRefusesContentThatIsNotADocument covers content the Document
// hooks would have rebuilt from the text: the save skips them, so it is
// refused rather than stored as null.
func TestStoreRefusesContentThatIsNotADocument(t *testing.T) {
	e := newEnv(t)
	state := base64.StdEncoding.EncodeToString([]byte("state"))
	for _, c := range []any{nil, []any{}, "doc"} {
		if status, data := e.post("collaboration.store", map[string]any{
			"documentId": e.doc.Id, "stateGeneration": 0, "state": state, "content": c,
		}, secret); status != http.StatusBadRequest {
			t.Fatalf("store %v: %d %v", c, status, data)
		}
	}
	if got := e.reload(e.doc); got.GetString("state") != "" || got.GetInt("revisionCount") != e.doc.GetInt("revisionCount") {
		t.Fatalf("saved %v", got.PublicExport())
	}
}

// TestStoreSavesWhenAttributionFails covers PersistenceExtension's rule that
// attribution failures must not prevent the document from being persisted.
func TestStoreSavesWhenAttributionFails(t *testing.T) {
	e := newEnv(t)
	if err := kv.New(e.app).Set("collaborators:v2:"+e.doc.Id, "not json", 0); err != nil {
		t.Fatal(err)
	}
	state := base64.StdEncoding.EncodeToString([]byte("state"))
	content := map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph"}}}
	if status, data := e.post("collaboration.store", map[string]any{
		"documentId": e.doc.Id, "stateGeneration": 0, "state": state, "content": content,
		"collaboratorIds": []string{e.editor.Id}, "done": true,
	}, secret); status != http.StatusOK {
		t.Fatalf("store: %d %v", status, data)
	}
	if got := e.reload(e.doc); got.GetString("state") != state {
		t.Fatalf("not saved %v", got.PublicExport())
	}

	// Without a sequence, the revision consumes no pending attribution.
	if len(e.pub.events) != 1 || e.pub.events[0].Data["collaborators"] != nil {
		t.Fatalf("events %+v", e.pub.events)
	}
}

func TestRevokedTokensCloseConnections(t *testing.T) {
	e := newEnv(t)

	// Saving an account without rotating its tokenKey closes nothing.
	account := e.reload(e.editorAccount)
	account.Set("name", "Ed")
	if err := e.app.Save(account); err != nil {
		t.Fatal(err)
	}

	// Signing out rotates it.
	account.RefreshTokenKey()
	if err := e.app.Save(account); err != nil {
		t.Fatal(err)
	}
	select {
	case target := <-e.closed:
		if len(target.UserIDs) != 1 || target.UserIDs[0] != e.editor.Id || target.CollectionID != "" || target.DocumentIDs != nil {
			t.Fatalf("closed %+v, want the account's users", target)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("connections of revoked tokens were not closed")
	}
	select {
	case target := <-e.closed:
		t.Fatalf("unexpected disconnect %+v", target)
	default:
	}
}

// Revoking sessions after an SSO check rotates the tokenKey inside a
// transaction (auth.revokeSessions). The connections close once it commits,
// though the transaction the hook saw is finished by then.
func TestRevokedTokensCloseConnectionsAfterTheTransaction(t *testing.T) {
	e := newEnv(t)

	account := e.reload(e.editorAccount)
	err := e.app.RunInTransaction(func(tx core.App) error {
		account.RefreshTokenKey()
		return tx.Save(account)
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case target := <-e.closed:
		if len(target.UserIDs) != 1 || target.UserIDs[0] != e.editor.Id {
			t.Fatalf("closed %+v, want the account's users", target)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("connections of revoked tokens were not closed")
	}
}

// The sidecar's SessionExtension records the documents with authenticated
// connections, and ends their sessions when the last one closes.
func TestSessionsAreRecordedByTheSidecar(t *testing.T) {
	e := newEnv(t)
	if status, _ := e.post("collaboration.sessions", map[string]any{"open": true}, secret); status != http.StatusBadRequest {
		t.Fatalf("no documents: status %d", status)
	}
	if status, _ := e.post("collaboration.sessions", map[string]any{"documentIds": []string{"abc"}}, secret); status != http.StatusBadRequest {
		t.Fatalf("without open: status %d", status)
	}
	if status, _ := e.post("collaboration.sessions", map[string]any{"documentIds": []string{"abc", "def"}, "open": true}, secret); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if !collab.SessionExists(e.app, "abc") || !collab.SessionExists(e.app, "def") {
		t.Fatal("expected sessions of abc and def")
	}

	// The document counts as open for a while after its last connection.
	e.post("collaboration.sessions", map[string]any{"documentIds": []string{"abc"}, "open": false}, secret)
	if !collab.SessionExists(e.app, "abc") {
		t.Fatal("the session ended without the grace period")
	}
}

// AuthenticationExtension.disconnect narrows an access change by group
// membership and by the collection documents are in now.
func TestScope(t *testing.T) {
	e := newEnv(t)
	group := testutil.Save(t, e.app, "groups", map[string]any{"name": "G", "teamId": e.team.Id, "createdById": e.editor.Id})
	testutil.Save(t, e.app, "group_users", map[string]any{"groupId": group.Id, "userId": e.editor.Id, "createdById": e.editor.Id})
	other := e.document(e.team, nil, e.editor)

	status, data := e.post("collaboration.scope", map[string]any{
		"groupId": group.Id, "userIds": []string{e.editor.Id, e.viewer.Id},
		"collectionId": e.collection.Id, "documentIds": []string{e.doc.Id, other.Id},
	}, secret)
	if status != http.StatusOK {
		t.Fatalf("status %d: %v", status, data)
	}
	if !slices.Equal(stringsOf(data["userIds"]), []string{e.editor.Id}) || !slices.Equal(stringsOf(data["documentIds"]), []string{e.doc.Id}) {
		t.Fatalf("scope %v", data)
	}

	// Without a group or collection the ids are unchanged.
	_, data = e.post("collaboration.scope", map[string]any{"userIds": []string{e.viewer.Id}}, secret)
	if !slices.Equal(stringsOf(data["userIds"]), []string{e.viewer.Id}) || len(stringsOf(data["documentIds"])) != 0 {
		t.Fatalf("scope %v", data)
	}
}

func stringsOf(v any) []string {
	var out []string
	for _, s := range v.([]any) {
		out = append(out, s.(string))
	}
	return out
}
