package collab

import (
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/pocketbase/pocketbase/core"
)

// This file ports server/collaboration/sessions.ts. Outline records in Redis
// which documents have a collaboration session open on any instance, so that
// background work waits until nobody has the document open. Every
// collaboration connection goes through this server's /collaboration
// proxy, and one server owns the database, so the proxy counts open
// connections per document in memory instead.

// sessionsKey is where an app keeps its open sessions.
const sessionsKey = "outlineCollaborationSessions"

// sessions counts open collaboration connections per document.
type sessions struct {
	mu     sync.Mutex
	count  map[string]int
	closed func(app core.App, documentID string)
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

// SessionExists is collaborationSessionExists: whether a collaboration
// connection to the document is open.
func SessionExists(app core.App, documentID string) bool {
	s := sessionsOf(app)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count[documentID] > 0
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
// "document.<id>.<generation>".
func documentIDOf(r *http.Request) string {
	parts := strings.Split(path.Base(r.URL.Path), ".")
	if len(parts) < 2 || len(parts) > 3 || parts[0] != "document" || parts[1] == "" {
		return ""
	}
	if len(parts) == 3 {
		if _, err := strconv.Atoi(parts[2]); err != nil {
			return ""
		}
	}
	return parts[1]
}
