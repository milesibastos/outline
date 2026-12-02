package collab

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pocketbase/pocketbase/apis"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// upgradeEcho is a backend that switches protocols and reports the
// forwarding headers it received.
func upgradeEcho(t *testing.T, headers chan<- http.Header) *httptest.Server {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: " + r.Header.Get("Upgrade") + "\r\nConnection: Upgrade\r\n\r\n")
		_ = brw.Flush()
		_, _ = io.Copy(conn, brw)
	}))
	t.Cleanup(backend.Close)
	return backend
}

// proxyServer serves the /collaboration proxy to the backend, trusting the
// given client address headers like PocketBase's trusted proxy settings.
func proxyServer(t *testing.T, backendURL string, trustedHeaders ...string) *httptest.Server {
	t.Helper()
	srv, _ := proxyApp(t, backendURL, trustedHeaders...)
	return srv
}

// proxyApp is proxyServer, and the app that serves it.
func proxyApp(t *testing.T, backendURL string, trustedHeaders ...string) (*httptest.Server, core.App) {
	t.Helper()
	app := testutil.App(t)
	app.Settings().TrustedProxy.Headers = trustedHeaders
	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := newProxy(backendURL)
	if err != nil {
		t.Fatal(err)
	}
	r.Any("/collaboration/{path...}", proxy)
	mux, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, app
}

func dialUpgrade(t *testing.T, srv *httptest.Server, extra string) {
	t.Helper()
	dialRoom(t, srv, "document.abc", "test", extra)
}

// dialRoom opens a connection to the room, switching to the protocol.
func dialRoom(t *testing.T, srv *httptest.Server, room, protocol, extra string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_, _ = io.WriteString(conn, "GET /collaboration/"+room+" HTTP/1.1\r\nHost: outline.test\r\nUpgrade: "+protocol+"\r\nConnection: Upgrade\r\n"+extra+"\r\n")
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", res.StatusCode)
	}
	return conn
}

func TestProxyForwardsTheClientAddressOnly(t *testing.T) {
	headers := make(chan http.Header, 1)
	backend := upgradeEcho(t, headers)
	srv := proxyServer(t, backend.URL)
	dialUpgrade(t, srv, "X-Real-IP: 203.0.113.9\r\nX-Forwarded-For: 203.0.113.9\r\n")

	h := <-headers
	if got := h.Get("X-Real-Ip"); got != "" {
		t.Errorf("X-Real-IP = %q, want it removed", got)
	}
	if got := h.Get("X-Forwarded-For"); got != "127.0.0.1" {
		t.Errorf("X-Forwarded-For = %q, want the client address 127.0.0.1", got)
	}
	if got := h.Get("X-Forwarded-Host"); !strings.HasPrefix(got, "outline.test") {
		t.Errorf("X-Forwarded-Host = %q", got)
	}
}

func TestProxyForwardsTheTrustedClientAddress(t *testing.T) {
	headers := make(chan http.Header, 1)
	backend := upgradeEcho(t, headers)
	srv := proxyServer(t, backend.URL, "X-Forwarded-For")
	dialUpgrade(t, srv, "X-Forwarded-For: 203.0.113.9\r\n")

	if got := (<-headers).Get("X-Forwarded-For"); got != "203.0.113.9" {
		t.Errorf("X-Forwarded-For = %q, want the client address behind the trusted proxy", got)
	}
}

func TestProxyCountsCollaborationSessions(t *testing.T) {
	headers := make(chan http.Header, 3)
	srv, app := proxyApp(t, upgradeEcho(t, headers).URL)

	first := dialRoom(t, srv, "document.abc.2", "websocket", "")
	second := dialRoom(t, srv, "document.abc", "websocket", "")

	// Other protocols and rooms are not collaboration sessions.
	dialRoom(t, srv, "document.other", "test", "")
	if !SessionExists(app, "abc") || SessionExists(app, "other") {
		t.Fatal("expected a session of abc only")
	}

	first.Close()
	second.Close()
	s := sessionsOf(app)
	waitFor(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.count["abc"] == 0
	})

	// The document counts as open for a while after its last connection.
	if !SessionExists(app, "abc") {
		t.Fatal("the session ended without the grace period")
	}
}

// waitFor waits until cond holds, as a closed connection ends its proxied
// request asynchronously.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDocumentIDOf(t *testing.T) {
	for room, want := range map[string]string{
		"document.abc":     "abc",
		"document.abc.3":   "abc",
		"document.abc.x":   "",
		"document.":        "",
		"collection.abc":   "",
		"document.a.1.2":   "",
		"":                 "",
		"x/document.abc.1": "abc",

		// Names the sidecar refuses, as parseDocumentName.
		"document.abc.0":  "",
		"document.abc.-1": "",
		"document.abc.+1": "",
		"document.abc.01": "",
		"document.abc/":   "",
		"document%2Eabc":  "",
	} {
		r := httptest.NewRequest(http.MethodGet, "/collaboration/"+room, nil)
		if got := documentIDOf(r); got != want {
			t.Errorf("documentIDOf(%q) = %q, want %q", room, got, want)
		}
	}
}
