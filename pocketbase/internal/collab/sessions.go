package collab

import (
	"net/http"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// This file ports server/collaboration/sessions.ts and the records of
// SessionExtension. Outline records in Redis which documents have a
// collaboration session open on any instance, so that background work waits
// until nobody has the document open. The sidecar's SessionExtension
// reports the same records to collaboration.sessions once Hocuspocus has
// authenticated a connection, and one server owns the database, so they are
// kept in memory. collaboration.authenticate records a session as well:
// the sidecar loads the room's state before it reports the connection, and
// state flattened in between would reset the editor that just opened.
//
// As in Redis, a record expires sessionTTL after the sidecar last refreshed
// it, so the documents of a sidecar that stopped count as closed in time.
// The records start empty with the process, so every document counts as
// open for as long after the server starts serving, while the sidecar
// refreshes the records of the rooms it kept open.
//
// A document also counts as open for closeGrace after the sidecar reports
// that its last connection closed, which Outline does not do: the sidecar
// stores the room after its last connection leaves, and state flattened
// before that store arrives would refuse it as a save of an earlier
// generation, losing the last edits.

// SessionExists is collaborationSessionExists: whether a collaboration
// connection to the document is open, closed moments ago, or may be about
// to open again after the server started.
func SessionExists(app core.App, documentID string) bool {
	s := sessionsOf(app)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	return now.Before(s.expires[documentID]) || now.Before(s.reconnecting)
}

// sessionsKey is where an app keeps its open sessions.
const sessionsKey = "outlineCollaborationSessions"

// sessionTTL is how long a session is recorded without a refresh, as
// SessionExtension.ttl. The sidecar refreshes the records of open rooms
// every 30 seconds.
const sessionTTL = 90 * time.Second

// reconnectGrace is how long after the server starts serving every document
// counts as open: the records of the previous process are gone, and the
// sidecar refreshes them or its clients connect again within sessionTTL,
// while jobs that fell due in the meantime run at once.
const reconnectGrace = sessionTTL

// closeGrace is how long after its last connection closes a document still
// counts as open, so that the sidecar's last store of the room lands first.
// It is shorter than the delay of FlattenDocumentStateTask.
const closeGrace = 30 * time.Second

// sessions records the documents with an open collaboration session.
type sessions struct {
	mu sync.Mutex

	// expires holds when the record of each document expires: sessionTTL
	// after its last refresh, or closeGrace after its last connection
	// closed.
	expires map[string]time.Time

	// reconnecting is when clients connected to an earlier process are
	// expected to have connected again.
	reconnecting time.Time

	onClose func(app core.App, documentID string)
}

func sessionsOf(app core.App) *sessions {
	return app.Store().GetOrSet(sessionsKey, func() any {
		return &sessions{expires: map[string]time.Time{}}
	}).(*sessions)
}

// open records, or refreshes, the sessions of documents at now.
func (s *sessions) open(documentIDs []string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(now)
	for _, id := range documentIDs {
		s.expires[id] = now.Add(sessionTTL)
	}
}

// close ends the session of a document, whose last connection closed at
// now, and calls the onClosed function.
func (s *sessions) close(app core.App, documentID string, now time.Time) {
	s.mu.Lock()
	s.prune(now)
	s.expires[documentID] = now.Add(closeGrace)
	onClose := s.onClose
	s.mu.Unlock()
	if onClose != nil {
		onClose(app, documentID)
	}
}

// prune forgets expired records, as SessionExtension removes them when it
// adds others.
func (s *sessions) prune(now time.Time) {
	for id, at := range s.expires {
		if !now.Before(at) {
			delete(s.expires, id)
		}
	}
}

// onClosed sets the function called after the last connection to a document
// closes.
func (s *sessions) onClosed(fn func(app core.App, documentID string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onClose = fn
}

// serving records that the server started accepting connections at now.
func (s *sessions) serving(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reconnecting = now.Add(reconnectGrace)
}

type sessionsRequest struct {
	DocumentIDs []string `json:"documentIds"`

	// Open is true to record or refresh the sessions, and false when the
	// last connection to the documents closed. It is required, so that a
	// request without it does not end open sessions.
	Open *bool `json:"open"`
}

// recordSessions is the sidecar's SessionExtension writing its records:
// it refreshes the sessions of documents with authenticated connections,
// and ends them when their last connection closes.
func (h *handlers) recordSessions(e *core.RequestEvent) error {
	var req sessionsRequest
	if err := e.BindBody(&req); err != nil || len(req.DocumentIDs) == 0 || req.Open == nil {
		return fail(e, http.StatusBadRequest, "validation_error", "documentIds and open are required")
	}
	s, now := sessionsOf(e.App), time.Now()
	if *req.Open {
		s.open(req.DocumentIDs, now)
	} else {
		for _, id := range req.DocumentIDs {
			s.close(e.App, id, now)
		}
	}
	return e.JSON(http.StatusOK, map[string]any{"ok": true})
}
