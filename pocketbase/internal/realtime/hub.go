// Package realtime sends Outline's live updates over PocketBase realtime
// (server-sent events), in place of the Node server's socket.io service
// (server/services/websockets.ts) and its WebsocketsProcessor.
//
// The web app opens GET /api/realtime, PocketBase's SSE endpoint, and
// subscribes to the Topic with POST /api/realtime. The subscription is
// authenticated like the websocket was, from the accessToken cookie, and the
// client is given the rooms the Node server joined its socket to: its team,
// its user, the team's members or guests, and every collection and group it
// can access. Each event published from the events outbox is turned into
// messages for a set of rooms, as WebsocketsProcessor does, and sent to the
// clients in those rooms. A message is an SSE event named after the Topic
// whose data is {"name": ..., "data": ...}: the socket.io event name and
// payload.
//
// socket.io joined and left rooms as events changed access. Here a client's
// rooms are read again from the database after an event that may change
// them, so they always follow the policies.
package realtime

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/subscriptions"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// Topic is the subscription that receives Outline's live updates.
const Topic = "outline"

// clientKey is the client store key holding the client's *member.
const clientKey = "outline.realtime"

// sendTimeout is how long a message may wait for a client to read it. A
// client that falls behind is disconnected and reconnects.
const sendTimeout = 10 * time.Second

// Message is the data of a live update.
type Message struct {
	Name string `json:"name"`
	Data any    `json:"data"`
}

// member is a subscribed client: who it is and the rooms it is in.
type member struct {
	accountID, userID, teamID string

	mu    sync.RWMutex
	rooms map[string]bool
}

func (m *member) in(rooms []string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, r := range rooms {
		if m.rooms[r] {
			return true
		}
	}
	return false
}

// Hub sends live updates to the subscribed clients of an app.
type Hub struct {
	app core.App
	cfg auth.Config
}

// NewHub authenticates subscriptions to the Topic on app. cfg is how
// sessions are read.
func NewHub(app core.App, cfg auth.Config) *Hub {
	h := &Hub{app: app, cfg: cfg}
	app.OnRealtimeSubscribeRequest().Bind(&hook.Handler[*core.RealtimeSubscribeRequestEvent]{
		Id:   "outlineRealtimeSubscribe",
		Func: h.subscribe,
	})

	// Rotating an account's tokenKey revokes its sessions, as signing out
	// does, and no users.signout event is written for it. Subscriptions were
	// authorized with those sessions, so they are closed like
	// disconnectSockets; the web app reconnects and is refused.
	app.OnRecordUpdate(auth.AccountsCollection).Bind(&hook.Handler[*core.RecordEvent]{
		Id: "outlineRealtimeRevokeSessions",
		Func: func(e *core.RecordEvent) error {
			revoked := e.Record.TokenKey() != e.Record.Original().TokenKey()
			if err := e.Next(); err != nil || !revoked {
				return err
			}
			accountID := e.Record.Id
			events.AfterCommit(e.App, func() { h.disconnectAccount(accountID) })
			return nil
		},
	})
	return h
}

// subscribe authenticates a subscription to the Topic and gives the client
// its rooms. It answers 401 with Outline's error, which the web app reports
// as the socket's "unauthorized" event.
func (h *Hub) subscribe(e *core.RealtimeSubscribeRequestEvent) error {
	if !slices.Contains(e.Subscriptions, Topic) {
		e.Client.Unset(clientKey)
		return e.Next()
	}

	// As the Node server does for the websocket upgrade, on premises the
	// request must come from the deployed URL.
	if !h.cfg.CloudHosted && h.cfg.URL != "" {
		if !sameOrigin(h.cfg.URL, e.Request.Header.Get("Origin")) {
			return auth.WriteError(e.RequestEvent, &auth.Error{ID: "authorization_error", Status: http.StatusForbidden, Message: "Invalid origin"})
		}
	}

	s, err := auth.RealtimeSession(e.RequestEvent, h.cfg)
	if err != nil {
		var authErr *auth.Error
		if errors.As(err, &authErr) {
			return auth.WriteError(e.RequestEvent, authErr)
		}
		return err
	}
	rooms, err := Rooms(e.App, s.User)
	if err != nil {
		return err
	}
	e.Client.Set(clientKey, &member{accountID: s.Account.Id, userID: s.User.Id, teamID: s.Team.Id, rooms: rooms})
	return e.Next()
}

// sameOrigin reports whether origin, an Origin header, is the origin of
// base: the same scheme, host and port, with default ports filled in. A
// string prefix is not enough, as "https://outline.example.co" is a prefix
// of "https://outline.example.com".
func sameOrigin(base, origin string) bool {
	if origin == "" {
		return false
	}
	b, err := url.Parse(base)
	if err != nil {
		return false
	}
	o, err := url.Parse(origin)
	if err != nil {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if strings.EqualFold(u.Scheme, "https") {
			return "443"
		}
		return "80"
	}
	return strings.EqualFold(b.Scheme, o.Scheme) &&
		strings.EqualFold(b.Hostname(), o.Hostname()) &&
		port(b) == port(o)
}

// Rooms returns the rooms the Node server joins a user's socket to on
// connection: the team, the user, the team's members or guests, and the
// collections and groups the user can access.
func Rooms(app core.App, user *core.Record) (map[string]bool, error) {
	teamID := user.GetString("teamId")
	rooms := map[string]bool{teamRoom(teamID): true, userRoom(user.Id): true}
	actor := policy.NewActor(user, nil)
	if actor.IsGuest() {
		rooms[guestsRoom(teamID)] = true
	} else {
		rooms[membersRoom(teamID)] = true
	}

	var collectionIDs, groupIDs []string
	err := app.DB().Select("collections.id").From("collections").
		Where(policy.AccessibleCollections(actor, false)).Column(&collectionIDs)
	if err != nil {
		return nil, err
	}
	err = app.DB().Select("gu.groupId").From("group_users gu").
		InnerJoin("groups g", dbx.NewExp("g.id = gu.groupId AND g.deletedAt = ''")).
		Where(dbx.HashExp{"gu.userId": user.Id}).Column(&groupIDs)
	if err != nil {
		return nil, err
	}
	for _, id := range collectionIDs {
		rooms[collectionRoom(id)] = true
	}
	for _, id := range groupIDs {
		rooms[groupRoom(id)] = true
	}
	return rooms, nil
}

func teamRoom(id string) string       { return "team-" + id }
func membersRoom(id string) string    { return "team-" + id + ".members" }
func guestsRoom(id string) string     { return "team-" + id + ".guests" }
func userRoom(id string) string       { return "user-" + id }
func collectionRoom(id string) string { return "collection-" + id }
func groupRoom(id string) string      { return "group-" + id }

// subscribed is a client subscribed to the Topic.
type subscribed struct {
	client subscriptions.Client
	*member
}

// members returns the clients subscribed to the Topic.
func (h *Hub) members() []subscribed {
	var out []subscribed
	for _, c := range h.app.SubscriptionsBroker().Clients() {
		m, _ := c.Get(clientKey).(*member)
		if m != nil && !c.IsDiscarded() && c.HasSubscription(Topic) {
			out = append(out, subscribed{c, m})
		}
	}
	return out
}

// Emit sends a live update to the clients in any of the rooms and in none
// of except, like socketio.to(rooms).except(except).emit(name, data).
func (h *Hub) Emit(rooms, except []string, name string, data any) error {
	if len(rooms) == 0 {
		return nil
	}
	var to []subscriptions.Client
	for _, s := range h.members() {
		if s.in(rooms) && !s.in(except) {
			to = append(to, s.client)
		}
	}
	return h.send(to, name, data)
}

func (h *Hub) send(to []subscriptions.Client, name string, data any) error {
	if len(to) == 0 {
		return nil
	}
	raw, err := json.Marshal(Message{Name: name, Data: data})
	if err != nil {
		return err
	}
	msg := subscriptions.Message{Name: Topic, Data: raw}

	// Send blocks until the client's connection takes the message, so each
	// client is sent to on its own, and those that miss the deadline are
	// dropped. Discarding a client ends its pending Send.
	done := make(chan subscriptions.Client, len(to))
	for _, c := range to {
		go func() {
			c.Send(msg)
			done <- c
		}()
	}
	pending := make(map[subscriptions.Client]bool, len(to))
	for _, c := range to {
		pending[c] = true
	}
	deadline := time.NewTimer(sendTimeout)
	defer deadline.Stop()
	for len(pending) > 0 {
		select {
		case c := <-done:
			delete(pending, c)
		case <-deadline.C:
			for c := range pending {
				c.Discard()
			}
			return nil
		}
	}
	return nil
}

// Active reports whether any client is subscribed to the Topic.
func (h *Hub) Active() bool {
	for _, c := range h.app.SubscriptionsBroker().Clients() {
		if c.Get(clientKey) != nil {
			return true
		}
	}
	return false
}

// Disconnect closes the connections of a user, like disconnectSockets. The
// web app reconnects, and its subscription is refused if the session is no
// longer valid.
func (h *Hub) Disconnect(userID string) {
	for _, s := range h.members() {
		if s.userID == userID {
			s.client.Discard()
		}
	}
}

// disconnectAccount closes the connections opened with an account's
// sessions, in every workspace.
func (h *Hub) disconnectAccount(accountID string) {
	for _, s := range h.members() {
		if s.accountID == accountID {
			s.client.Discard()
		}
	}
}

// Refresh reads the rooms of the team's clients again, or only the user's
// when userID is set. It is what the Node server's socketsJoin and
// socketsLeave calls amount to.
func (h *Hub) Refresh(teamID, userID string) error {
	byUser := map[string]map[string]bool{}
	for _, s := range h.members() {
		if s.teamID != teamID || (userID != "" && s.userID != userID) {
			continue
		}
		rooms, ok := byUser[s.userID]
		if !ok {
			// A user who is gone keeps only their own room.
			rooms = map[string]bool{userRoom(s.userID): true}
			if user, err := h.app.FindRecordById("users", s.userID); err == nil {
				if rooms, err = Rooms(h.app, user); err != nil {
					return err
				}
			}
			byUser[s.userID] = rooms
		}
		s.mu.Lock()
		s.rooms = rooms
		s.mu.Unlock()
	}
	return nil
}

// outside returns the team's clients that are in none of rooms. It reads
// the rooms as they are now, not how they were before an event, so it does
// not depend on which event refreshed them first.
func (h *Hub) outside(teamID string, rooms ...string) []subscriptions.Client {
	var out []subscriptions.Client
	for _, s := range h.members() {
		if s.teamID == teamID && !s.in(rooms) {
			out = append(out, s.client)
		}
	}
	return out
}
