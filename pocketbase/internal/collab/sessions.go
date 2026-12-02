package collab

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/pocketbase/core"
)

// This file ports server/collaboration/sessions.ts. Outline records in Redis
// which documents have a collaboration session open on any instance, so that
// background work waits until nobody has the document open. Every
// collaboration connection goes through this server's /collaboration
// proxy, and one server owns the database, so the proxy counts open
// connections per document in memory instead.
//
// Outline's records outlive an instance that stops by up to 90 seconds, so
// its clients can connect again before a document counts as closed. The
// counts here start empty with the process, so every document counts as
// open for as long after the proxy starts serving.

// SessionExists is collaborationSessionExists: whether a collaboration
// connection to the document is open, or may be about to open again after
// the server started.
func SessionExists(app core.App, documentID string) bool {
	s := sessionsOf(app)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count[documentID] > 0 || time.Now().Before(s.reconnecting)
}

// sessionsKey is where an app keeps its open sessions.
const sessionsKey = "outlineCollaborationSessions"

// reconnectGrace is how long after the proxy starts serving every document
// counts as open: the connections of the previous process closed with it,
// and its clients take a while to connect again, while jobs that fell due in
// the meantime run at once. It is the 90 seconds a Redis record of Outline's
// SessionExtension lives without a refresh.
const reconnectGrace = 90 * time.Second

// sessions counts open collaboration connections per document.
type sessions struct {
	mu    sync.Mutex
	count map[string]int

	// reconnecting is when clients connected to an earlier process are
	// expected to have connected again.
	reconnecting time.Time
	closed       func(app core.App, documentID string)
}

func sessionsOf(app core.App) *sessions {
	return app.Store().GetOrSet(sessionsKey, func() any {
		return &sessions{count: map[string]int{}}
	}).(*sessions)
}

func (s *sessions) open(documentID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count[documentID]++
}

// close ends a connection, and calls the onClosed function when it was the
// last one to the document.
func (s *sessions) close(app core.App, documentID string) {
	s.mu.Lock()
	s.count[documentID]--
	last := s.count[documentID] <= 0
	if last {
		delete(s.count, documentID)
	}
	closed := s.closed
	s.mu.Unlock()
	if last && closed != nil {
		closed(app, documentID)
	}
}

// onClosed sets the function called after the last connection to a document
// closes.
func (s *sessions) onClosed(fn func(app core.App, documentID string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = fn
}

// serving records that the proxy started accepting connections at now.
func (s *sessions) serving(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reconnecting = now.Add(reconnectGrace)
}

// trackSession counts the connection of an upgrade request for as long as
// serve runs, which for a proxied WebSocket is the connection's lifetime.
func trackSession(app core.App, r *http.Request, serve func()) {
	documentID := documentIDOf(r)
	if documentID == "" || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		serve()
		return
	}
	s := sessionsOf(app)
	s.open(documentID)
	defer s.close(app, documentID)
	serve()
}

// documentIDOf reads the document of a /collaboration/<room> request, as
// parseDocumentName: the room is "document.<id>" or
// "document.<id>.<generation>". Like the sidecar, it reads the last segment
// of the path as sent, so it counts no room that the sidecar refuses.
func documentIDOf(r *http.Request) string {
	p := r.URL.EscapedPath()
	parts := strings.Split(p[strings.LastIndex(p, "/")+1:], ".")
	if len(parts) < 2 || len(parts) > 3 || parts[0] != "document" || parts[1] == "" {
		return ""
	}

	// buildDocumentName leaves generation 0 out and writes the others in
	// decimal, so any other form names no room.
	if len(parts) == 3 {
		if n, err := strconv.Atoi(parts[2]); err != nil || n <= 0 || strconv.Itoa(n) != parts[2] {
			return ""
		}
	}
	return parts[1]
}
