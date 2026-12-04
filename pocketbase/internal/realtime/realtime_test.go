package realtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// barrier is sent after each event: a client's messages before it are the
// event's live updates.
const barrier = "test.barrier"

type env struct {
	t   *testing.T
	app core.App
	srv *httptest.Server
	// origin is the Origin web apps send.
	origin string
	hub    *Hub
	p      *Processor

	team, otherTeam                *core.Record
	admin, member, guest, outsider *core.Record
	open, private                  *core.Record
	listeners                      []*listener
}

func newEnv(t *testing.T, cfg auth.Config) *env {
	app := testutil.App(t)
	e := &env{t: t, app: app}
	e.hub = NewHub(app, cfg)
	e.p = &Processor{Hub: e.hub, Content: &content.Stub{}, Auth: cfg}
	e.srv = httptest.NewServer(testutil.Handler(t, app))
	e.origin = cfg.URL
	if e.origin == "" {
		e.origin = e.srv.URL
	}
	t.Cleanup(func() {
		for _, s := range e.hub.members() {
			s.client.Discard()
		}
		e.srv.CloseClientConnections()
		e.srv.Close()
	})

	e.team = testutil.Team(t, app, "Acme")
	e.otherTeam = testutil.Team(t, app, "Other")
	e.admin = testutil.User(t, app, e.team, "admin@acme.test", "admin")
	e.member = testutil.User(t, app, e.team, "member@acme.test", "member")
	e.guest = testutil.User(t, app, e.team, "guest@acme.test", "guest")
	e.outsider = testutil.User(t, app, e.otherTeam, "outsider@other.test", "admin")
	e.open = e.collection("Open", "read_write")
	e.private = e.collection("Private", "")
	e.membership(e.member, e.private)
	return e
}

func (e *env) collection(name, permission string) *core.Record {
	return testutil.Save(e.t, e.app, "collections", map[string]any{
		"name": name, "permission": permission, "teamId": e.team.Id,
		"createdById": e.admin.Id, "urlId": urls.NewURLID(),
	})
}

func (e *env) membership(user, collection *core.Record) *core.Record {
	return testutil.Save(e.t, e.app, "user_permissions", map[string]any{
		"userId": user.Id, "outlineCollectionId": collection.Id, "permission": "read_write", "createdById": e.admin.Id,
	})
}

func (e *env) document(collection, author *core.Record, published bool) *core.Record {
	data := map[string]any{
		"title": "Doc", "urlId": urls.NewURLID(), "teamId": author.GetString("teamId"),
		"createdById": author.Id, "lastModifiedById": author.Id, "text": "Hello",
		"content": json.RawMessage(content.EmptyDoc),
	}
	if collection != nil {
		data["outlineCollectionId"] = collection.Id
	}
	if published {
		data["publishedAt"] = time.Now()
	}
	return testutil.Save(e.t, e.app, "documents", data)
}

// listener is a web app connected to /api/realtime as a user.
type listener struct {
	t      *testing.T
	user   *core.Record
	msgs   chan Message
	closed chan struct{}
}

// connect opens the SSE connection and returns the client id.
func (e *env) connect() (string, *listener) {
	e.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/api/realtime", nil)
	res, err := e.srv.Client().Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	l := &listener{t: e.t, msgs: make(chan Message, 100), closed: make(chan struct{})}
	ids := make(chan string, 1)
	go func() {
		defer close(l.closed)
		defer res.Body.Close()
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(nil, 1<<20)
		var name, data string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event:"):
				name = strings.TrimPrefix(line, "event:")
			case strings.HasPrefix(line, "data:"):
				data = strings.TrimPrefix(line, "data:")
			case line == "":
				switch name {
				case "PB_CONNECT":
					var c struct{ ClientID string }
					_ = json.Unmarshal([]byte(data), &c)
					ids <- c.ClientID
				case Topic:
					var m Message
					_ = json.Unmarshal([]byte(data), &m)
					l.msgs <- m
				}
				name, data = "", ""
			}
		}
	}()
	select {
	case id := <-ids:
		return id, l
	case <-time.After(5 * time.Second):
		e.t.Fatal("no PB_CONNECT")
		return "", nil
	}
}

// subscribe subscribes the client to the Topic with the session cookie.
func (e *env) subscribe(clientID, cookie string, header http.Header) *http.Response {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"clientId": clientID, "subscriptions": []string{Topic}})
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/api/realtime", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: cookie})
	}
	for k, v := range header {
		req.Header[k] = v
	}
	res, err := e.srv.Client().Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	res.Body.Close()
	return res
}

// listen connects a web app signed in as user.
func (e *env) listen(user *core.Record) *listener {
	e.t.Helper()
	id, l := e.connect()
	l.user = user
	if res := e.subscribe(id, testutil.Session(e.t, e.app, user), http.Header{"Origin": {e.origin}}); res.StatusCode != http.StatusNoContent {
		e.t.Fatalf("subscribe as %s: status %d", user.GetString("email"), res.StatusCode)
	}
	e.listeners = append(e.listeners, l)
	return l
}

// perform processes an event and returns the live updates each listener
// received, by user email.
func (e *env) perform(ev events.Event) map[string][]Message {
	e.t.Helper()
	if err := e.p.perform(context.Background(), e.app, ev); err != nil {
		e.t.Fatalf("%s: %v", ev.Name, err)
	}
	return e.drain()
}

func (e *env) drain() map[string][]Message {
	e.t.Helper()
	var rooms []string
	for _, l := range e.listeners {
		rooms = append(rooms, userRoom(l.user.Id))
	}
	if err := e.hub.Emit(rooms, nil, barrier, nil); err != nil {
		e.t.Fatal(err)
	}
	got := map[string][]Message{}
	for _, l := range e.listeners {
		email := l.user.GetString("email")
		got[email] = []Message{}
		for done := false; !done; {
			select {
			case m := <-l.msgs:
				if m.Name == barrier {
					done = true
				} else {
					got[email] = append(got[email], m)
				}
			case <-l.closed:
				done = true
			case <-time.After(5 * time.Second):
				e.t.Fatalf("%s: no barrier", email)
			}
		}
	}
	return got
}

// names lists the message names each user received.
func names(got map[string][]Message) map[string][]string {
	out := map[string][]string{}
	for email, msgs := range got {
		out[email] = []string{}
		for _, m := range msgs {
			out[email] = append(out[email], m.Name)
		}
	}
	return out
}

func expectNames(t *testing.T, got map[string][]Message, want map[string][]string) {
	t.Helper()
	have := names(got)
	for email, w := range want {
		if !slices.Equal(have[email], w) {
			t.Errorf("%s received %v, want %v", email, have[email], w)
		}
	}
}

func (e *env) listenAll() {
	for _, u := range []*core.Record{e.admin, e.member, e.guest, e.outsider} {
		e.listen(u)
	}
}

func TestSubscribeRequiresASession(t *testing.T) {
	e := newEnv(t, auth.Config{})
	id, _ := e.connect()
	if res := e.subscribe(id, "", nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no session: status %d", res.StatusCode)
	}
	if res := e.subscribe(id, "not-a-token", nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token: status %d", res.StatusCode)
	}

	// Subscriptions to PocketBase's own topics are left alone.
	body, _ := json.Marshal(map[string]any{"clientId": id, "subscriptions": []string{"teams/*"}})
	res, err := e.srv.Client().Post(e.srv.URL+"/api/realtime", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("PocketBase topic: status %d", res.StatusCode)
	}
}

// As the websocket upgrade, on premises the subscription must come from
// the deployed URL.
func TestSubscribeChecksTheOrigin(t *testing.T) {
	e := newEnv(t, auth.Config{URL: "https://docs.acme.test"})
	token := testutil.Session(t, e.app, e.member)
	id, _ := e.connect()
	if res := e.subscribe(id, token, http.Header{"Origin": {"https://evil.test"}}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign origin: status %d", res.StatusCode)
	}
	if res := e.subscribe(id, token, http.Header{"Origin": {"https://docs.acme.test"}}); res.StatusCode != http.StatusNoContent {
		t.Fatalf("own origin: status %d", res.StatusCode)
	}
}

// An origin must match the URL setting exactly, not be a prefix of it.
func TestSameOrigin(t *testing.T) {
	cases := []struct {
		origin string
		want   bool
	}{
		{"https://docs.acme.test", true},
		{"https://DOCS.acme.test", true},
		{"https://docs.acme.test:443", true},
		{"https://docs.acme.te", false},
		{"https:", false},
		{"http://docs.acme.test", false},
		{"https://docs.acme.test:8443", false},
		{"", false},
	}
	for _, c := range cases {
		if got := sameOrigin("https://docs.acme.test/", c.origin); got != c.want {
			t.Errorf("sameOrigin(%q) = %v, want %v", c.origin, got, c.want)
		}
	}
}

// Rotating the account's token key, as signing out does, closes the
// subscriptions opened with its sessions.
func TestRevokedSessionsDisconnect(t *testing.T) {
	e := newEnv(t, auth.Config{})
	l := e.listen(e.member)
	other := e.listen(e.admin)

	account, err := e.app.FindRecordById(auth.AccountsCollection, e.member.GetString("accountId"))
	if err != nil {
		t.Fatal(err)
	}
	account.RefreshTokenKey()
	if err := e.app.Save(account); err != nil {
		t.Fatal(err)
	}
	select {
	case <-l.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the signed out user's connection is still open")
	}
	select {
	case <-other.closed:
		t.Fatal("another user's connection was closed")
	default:
	}
}

func TestRooms(t *testing.T) {
	e := newEnv(t, auth.Config{})
	group := testutil.Save(t, e.app, "groups", map[string]any{"name": "G", "teamId": e.team.Id, "createdById": e.admin.Id})
	testutil.Save(t, e.app, "group_users", map[string]any{"groupId": group.Id, "userId": e.guest.Id, "createdById": e.admin.Id})

	cases := map[*core.Record][]string{
		e.member: {teamRoom(e.team.Id), userRoom(e.member.Id), membersRoom(e.team.Id), collectionRoom(e.open.Id), collectionRoom(e.private.Id)},
		e.admin:  {teamRoom(e.team.Id), userRoom(e.admin.Id), membersRoom(e.team.Id), collectionRoom(e.open.Id)},
		// Guests only get the collections they are members of.
		e.guest: {teamRoom(e.team.Id), userRoom(e.guest.Id), guestsRoom(e.team.Id), groupRoom(group.Id)},
	}
	for user, want := range cases {
		rooms, err := Rooms(e.app, user)
		if err != nil {
			t.Fatal(err)
		}
		var have []string
		for r := range rooms {
			have = append(have, r)
		}
		slices.Sort(have)
		slices.Sort(want)
		if !slices.Equal(have, want) {
			t.Errorf("%s: rooms %v, want %v", user.GetString("email"), have, want)
		}
	}
}

// A published document's updates reach the actor, the collection's members
// and the team for a team-visible collection; never guests without access
// or another workspace.
func TestDocumentUpdateReachesOnlyReaders(t *testing.T) {
	e := newEnv(t, auth.Config{})
	e.listenAll()

	doc := e.document(e.open, e.member, true)
	got := e.perform(events.Event{Name: "documents.update", DocumentID: doc.Id, ActorID: e.member.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{
		"admin@acme.test":     {"documents.update"},
		"member@acme.test":    {"documents.update"},
		"guest@acme.test":     {},
		"outsider@other.test": {},
	})
	if data, _ := got["admin@acme.test"][0].Data.(map[string]any); data["id"] != doc.Id || data["data"] == nil {
		t.Fatalf("payload: %v", data)
	}

	// In a private collection, only its members.
	priv := e.document(e.private, e.member, true)
	got = e.perform(events.Event{Name: "documents.update", DocumentID: priv.Id, ActorID: e.member.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{
		"admin@acme.test": {}, "member@acme.test": {"documents.update"}, "guest@acme.test": {}, "outsider@other.test": {},
	})
}

// A draft goes to its actor and to users with a membership on it, not to
// the collection.
func TestDraftReachesOnlyItsMembers(t *testing.T) {
	e := newEnv(t, auth.Config{})
	e.listenAll()

	draft := e.document(e.open, e.member, false)
	testutil.Save(t, e.app, "user_permissions", map[string]any{
		"userId": e.guest.Id, "documentId": draft.Id, "permission": "read", "createdById": e.member.Id,
	})
	got := e.perform(events.Event{Name: "documents.update", DocumentID: draft.Id, ActorID: e.member.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{
		"admin@acme.test": {}, "member@acme.test": {"documents.update"}, "guest@acme.test": {"documents.update"}, "outsider@other.test": {},
	})
}

func TestEntitiesForPublishedDocuments(t *testing.T) {
	e := newEnv(t, auth.Config{})
	e.listenAll()

	doc := e.document(e.open, e.member, true)
	got := e.perform(events.Event{Name: "documents.publish", DocumentID: doc.Id, ActorID: e.member.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{
		"admin@acme.test": {"entities"}, "member@acme.test": {"entities"}, "guest@acme.test": {}, "outsider@other.test": {},
	})
	data, _ := got["admin@acme.test"][0].Data.(map[string]any)
	if data["event"] != "documents.publish" || len(data["documentIds"].([]any)) != 1 || len(data["collectionIds"].([]any)) != 1 {
		t.Fatalf("entities: %v", data)
	}

	// Imported documents send nothing on create.
	got = e.perform(events.Event{Name: "documents.create", DocumentID: doc.Id, ActorID: e.member.Id, Data: map[string]any{"source": "import"}})
	expectNames(t, got, map[string][]string{"admin@acme.test": {}, "member@acme.test": {}})
}

// Stars, subscriptions and notifications are the user's own.
func TestUserScopedEvents(t *testing.T) {
	e := newEnv(t, auth.Config{})
	e.listenAll()

	doc := e.document(e.open, e.member, true)
	star := testutil.Save(t, e.app, "stars", map[string]any{"userId": e.member.Id, "documentId": doc.Id, "index": "a"})
	got := e.perform(events.Event{Name: "stars.create", ModelID: star.Id, UserID: e.member.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{
		"admin@acme.test": {}, "member@acme.test": {"stars.create"}, "guest@acme.test": {}, "outsider@other.test": {},
	})
	if data, _ := got["member@acme.test"][0].Data.(map[string]any); data["documentId"] != doc.Id {
		t.Fatalf("star: %v", data)
	}
	got = e.perform(events.Event{Name: "stars.delete", ModelID: star.Id, UserID: e.member.Id})
	expectNames(t, got, map[string][]string{"admin@acme.test": {}, "member@acme.test": {"stars.delete"}})
}

// Pins without a collection go to the whole team, guests included.
func TestPins(t *testing.T) {
	e := newEnv(t, auth.Config{})
	e.listenAll()

	doc := e.document(e.private, e.member, true)
	pin := testutil.Save(t, e.app, "pins", map[string]any{"documentId": doc.Id, "outlineCollectionId": e.private.Id, "teamId": e.team.Id, "createdById": e.member.Id, "index": "a"})
	got := e.perform(events.Event{Name: "pins.create", ModelID: pin.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{
		"admin@acme.test": {}, "member@acme.test": {"pins.create"}, "guest@acme.test": {}, "outsider@other.test": {},
	})
	got = e.perform(events.Event{Name: "pins.delete", ModelID: pin.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{
		"admin@acme.test": {"pins.delete"}, "member@acme.test": {"pins.delete"}, "guest@acme.test": {"pins.delete"}, "outsider@other.test": {},
	})
}

// Shares follow shares.info: readers of the shared document who are not
// guests.
func TestSharesExcludeGuests(t *testing.T) {
	e := newEnv(t, auth.Config{URL: "https://docs.acme.test"})
	e.membership(e.guest, e.open)
	e.listenAll()

	doc := e.document(e.open, e.member, true)
	share := testutil.Save(t, e.app, "shares", map[string]any{"documentId": doc.Id, "teamId": e.team.Id, "userId": e.member.Id, "published": true, "urlId": "abc"})
	got := e.perform(events.Event{Name: "shares.create", ModelID: share.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{
		"admin@acme.test": {"shares.create"}, "member@acme.test": {"shares.create"}, "guest@acme.test": {}, "outsider@other.test": {},
	})
	if data, _ := got["member@acme.test"][0].Data.(map[string]any); data["url"] != "https://docs.acme.test/s/abc" {
		t.Fatalf("share url: %v", data["url"])
	}
}

// Adding a user to a collection reaches the user before they are in its
// room, and later events of the collection reach them; removing them does
// the reverse.
func TestCollectionMembershipChangesRooms(t *testing.T) {
	e := newEnv(t, auth.Config{})
	e.listenAll()

	m := e.membership(e.guest, e.private)
	got := e.perform(events.Event{Name: "collections.add_user", ModelID: m.Id, UserID: e.guest.Id, CollectionID: e.private.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{
		"admin@acme.test": {}, "member@acme.test": {"collections.add_user"}, "guest@acme.test": {"collections.add_user"},
	})

	doc := e.document(e.private, e.member, true)
	got = e.perform(events.Event{Name: "documents.update", DocumentID: doc.Id, ActorID: e.member.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{"guest@acme.test": {"documents.update"}})

	if err := e.app.Delete(m); err != nil {
		t.Fatal(err)
	}
	got = e.perform(events.Event{Name: "collections.remove_user", ModelID: m.Id, UserID: e.guest.Id, CollectionID: e.private.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{"guest@acme.test": {"collections.remove_user"}, "member@acme.test": {"collections.remove_user"}})

	got = e.perform(events.Event{Name: "documents.update", DocumentID: doc.Id, ActorID: e.member.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{"guest@acme.test": {}, "member@acme.test": {"documents.update"}})
}

// A collection made private revokes the access of everyone who could only
// read it because it was team-visible.
func TestCollectionMadePrivateRevokesAccess(t *testing.T) {
	e := newEnv(t, auth.Config{})
	e.membership(e.member, e.open)
	e.listenAll()

	e.open.Set("permission", "")
	if err := e.app.Save(e.open); err != nil {
		t.Fatal(err)
	}
	got := e.perform(events.Event{
		Name: "collections.update", CollectionID: e.open.Id, ActorID: e.member.Id, TeamID: e.team.Id,
		Changes: &events.Changes{Attributes: map[string]any{"permission": ""}, Previous: map[string]any{"permission": "read_write"}},
	})
	expectNames(t, got, map[string][]string{
		"admin@acme.test":     {"collections.update", "collections.revoke_access"},
		"member@acme.test":    {"collections.update"},
		"guest@acme.test":     {},
		"outsider@other.test": {},
	})

	doc := e.document(e.open, e.member, true)
	got = e.perform(events.Event{Name: "documents.update", DocumentID: doc.Id, ActorID: e.member.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{"admin@acme.test": {}, "member@acme.test": {"documents.update"}})
}

// Access is still revoked when another event of the team read the rooms
// again after the change and before the collection's update was processed.
func TestCollectionMadePrivateRevokesAfterAnotherRefresh(t *testing.T) {
	e := newEnv(t, auth.Config{})
	e.membership(e.member, e.open)
	e.listenAll()

	e.open.Set("permission", "")
	if err := e.app.Save(e.open); err != nil {
		t.Fatal(err)
	}
	if err := e.hub.Refresh(e.team.Id, ""); err != nil {
		t.Fatal(err)
	}
	got := e.perform(events.Event{
		Name: "collections.update", CollectionID: e.open.Id, ActorID: e.member.Id, TeamID: e.team.Id,
		Changes: &events.Changes{Attributes: map[string]any{"permission": ""}, Previous: map[string]any{"permission": "read_write"}},
	})
	// The admin already left the collection's room, so only the revocation
	// reaches them.
	expectNames(t, got, map[string][]string{
		"admin@acme.test":     {"collections.revoke_access"},
		"member@acme.test":    {"collections.update"},
		"guest@acme.test":     {},
		"outsider@other.test": {},
	})
}

// A demoted user leaves the members room and the team-visible collections.
func TestRoleChangeChangesRooms(t *testing.T) {
	e := newEnv(t, auth.Config{})
	e.listenAll()

	e.member.Set("role", "guest")
	if err := e.app.Save(e.member); err != nil {
		t.Fatal(err)
	}
	got := e.perform(events.Event{Name: "users.demote", UserID: e.member.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{"member@acme.test": {"users.demote"}, "admin@acme.test": {}})

	doc := e.document(e.open, e.admin, true)
	got = e.perform(events.Event{Name: "documents.update", DocumentID: doc.Id, ActorID: e.admin.Id, TeamID: e.team.Id})
	expectNames(t, got, map[string][]string{"member@acme.test": {}, "admin@acme.test": {"documents.update"}})
}

// Signing out or suspending closes the user's connections.
func TestSuspendDisconnects(t *testing.T) {
	e := newEnv(t, auth.Config{})
	l := e.listen(e.member)
	other := e.listen(e.admin)
	if err := e.p.perform(context.Background(), e.app, events.Event{Name: "users.suspend", UserID: e.member.Id, TeamID: e.team.Id}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-l.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the suspended user's connection is still open")
	}
	select {
	case <-other.closed:
		t.Fatal("another user's connection was closed")
	default:
	}
}

// Events published to the queue, as every audited change is, reach the
// clients.
func TestEventsFromTheQueue(t *testing.T) {
	e := newEnv(t, auth.Config{})
	q := jobs.New(e.app, jobs.Config{PollInterval: 50 * time.Millisecond})
	q.Processor("WebsocketsProcessor", []string{"*"}, e.p.Perform)
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.Stop)
	l := e.listen(e.member)

	doc := e.document(e.open, e.member, true)
	if err := q.Publish(e.app, events.Event{Name: "documents.update", DocumentID: doc.Id, ActorID: e.member.Id, TeamID: e.team.Id}); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-l.msgs:
		if m.Name != "documents.update" {
			t.Fatalf("got %s", m.Name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no live update")
	}
}

func TestRegister(t *testing.T) {
	app := testutil.App(t)
	q := jobs.New(app, jobs.Config{})
	if Register(app, q, service.Deps{Content: &content.Stub{}}) == nil {
		t.Fatal("no hub")
	}
}
