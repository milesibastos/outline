package fetch_test

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/milesibastos/outline/pocketbase/internal/fetch"
)

// Ports server/utils/fetch.test.ts.

func newServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect-private":
			http.Redirect(w, r, "http://10.0.0.1/", http.StatusFound)
			return
		case "/stall-headers":
			<-r.Context().Done()
			return
		case "/stall-body":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("partial"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		case "/user-agent":
			_, _ = w.Write([]byte(r.UserAgent()))
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func noProxy(*http.Request) (*url.URL, error) { return nil, nil }

func get(t *testing.T, c *http.Client, u string) (string, error) {
	t.Helper()
	res, err := c.Get(u)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	return string(b), err
}

func TestBlocksPrivateAddress(t *testing.T) {
	srv := newServer(t)
	c := fetch.NewClient(fetch.Options{AllowIPAddressList: []string{}, Proxy: noProxy})
	_, err := get(t, c, srv.URL)
	if !fetch.IsBlocked(err) {
		t.Fatalf("err = %v, want a blocked address", err)
	}
}

func TestAllowsAddressInAllowedPrivateIPAddresses(t *testing.T) {
	srv := newServer(t)
	t.Setenv("ALLOWED_PRIVATE_IP_ADDRESSES", "10.0.0.1, 127.0.0.1")
	body, err := get(t, fetch.NewClient(fetch.Options{Proxy: noProxy}), srv.URL)
	if err != nil || body != "ok" {
		t.Fatalf("body = %q, err = %v", body, err)
	}
}

func TestAllowsCIDRRange(t *testing.T) {
	srv := newServer(t)
	c := fetch.NewClient(fetch.Options{AllowIPAddressList: []string{"invalid", "127.0.0.0/8"}, Proxy: noProxy})
	if body, err := get(t, c, srv.URL); err != nil || body != "ok" {
		t.Fatalf("body = %q, err = %v", body, err)
	}
}

func TestEmptyAllowListOverridesEnvironment(t *testing.T) {
	srv := newServer(t)
	t.Setenv("ALLOWED_PRIVATE_IP_ADDRESSES", "127.0.0.1")
	c := fetch.NewClient(fetch.Options{AllowIPAddressList: []string{}, Proxy: noProxy})
	if _, err := get(t, c, srv.URL); !fetch.IsBlocked(err) {
		t.Fatalf("err = %v, want a blocked address", err)
	}
}

func TestBlocksRedirectToPrivateAddress(t *testing.T) {
	srv := newServer(t)
	c := fetch.NewClient(fetch.Options{AllowIPAddressList: []string{"127.0.0.1"}, Proxy: noProxy})
	if _, err := get(t, c, srv.URL+"/redirect-private"); !fetch.IsBlocked(err) {
		t.Fatalf("err = %v, want a blocked address", err)
	}
}

func TestBlocksHostNameResolvingToPrivateAddress(t *testing.T) {
	srv := newServer(t)
	u, _ := url.Parse(srv.URL)
	c := fetch.NewClient(fetch.Options{AllowIPAddressList: []string{}, Proxy: noProxy})
	if _, err := get(t, c, "http://localhost:"+u.Port()+"/"); !fetch.IsBlocked(err) {
		t.Fatalf("err = %v, want a blocked address", err)
	}
}

<<<<<<< HEAD
=======
// As in the Node agent, allowing private addresses still blocks the
// unspecified ones, which reach this machine.
func TestAllowPrivateIPAddressBlocksUnspecifiedAddress(t *testing.T) {
	srv := newServer(t)
	u, _ := url.Parse(srv.URL)
	c := fetch.NewClient(fetch.Options{AllowPrivateIPAddress: true, Proxy: noProxy})
	if _, err := get(t, c, "http://0.0.0.0:"+u.Port()+"/"); !fetch.IsBlocked(err) {
		t.Fatalf("err = %v, want a blocked address", err)
	}
	if body, err := get(t, c, srv.URL); err != nil || body != "ok" {
		t.Fatalf("body = %q, err = %v", body, err)
	}
}

>>>>>>> claude/project-thread-h0tkf1-webhooks
func TestSetsUserAgent(t *testing.T) {
	srv := newServer(t)
	c := fetch.NewClient(fetch.Options{AllowPrivateIPAddress: true, Proxy: noProxy})
	if body, _ := get(t, c, srv.URL+"/user-agent"); body != "Outline-" {
		t.Fatalf("default user agent = %q", body)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/user-agent", nil)
	req.Header.Set("User-Agent", fetch.UserAgent)
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); string(b) != fetch.UserAgent {
		t.Fatalf("user agent = %q", b)
	}
}

// testProxy records the requests it receives and answers them itself.
type testProxy struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
}

func newProxy(t *testing.T) *testProxy {
	p := &testProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.requests = append(p.requests, r.Method+" "+r.RequestURI)
		p.mu.Unlock()
		switch {
		case r.Method == http.MethodConnect:
			w.WriteHeader(http.StatusForbidden)
		case r.URL.Path == "/redirect-private":
			http.Redirect(w, r, "http://10.0.0.1/", http.StatusFound)
		default:
			_, _ = w.Write([]byte("proxied"))
		}
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *testProxy) client() *http.Client {
	proxyURL, _ := url.Parse(p.URL)
	// TEST-NET-1 is never routed, so a request that skips the proxy fails.
	return fetch.NewClient(fetch.Options{
		AllowIPAddressList: []string{"192.0.2.1"},
		Proxy:              http.ProxyURL(proxyURL),
		Timeout:            5 * time.Second,
	})
}

func (p *testProxy) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.requests...)
}

func TestProxySendsHTTPRequest(t *testing.T) {
	p := newProxy(t)
	body, err := get(t, p.client(), "http://192.0.2.1/")
	if err != nil || body != "proxied" {
		t.Fatalf("body = %q, err = %v", body, err)
	}
	if got := p.seen(); len(got) != 1 || got[0] != "GET http://192.0.2.1/" {
		t.Fatalf("proxy requests = %v", got)
	}
}

func TestProxyTunnelsHTTPS(t *testing.T) {
	p := newProxy(t)
	if _, err := get(t, p.client(), "https://192.0.2.1/"); err == nil {
		t.Fatal("want the proxy's refusal")
	}
	if got := p.seen(); len(got) != 1 || got[0] != "CONNECT 192.0.2.1:443" {
		t.Fatalf("proxy requests = %v", got)
	}
}

func TestProxyBlocksPrivateTarget(t *testing.T) {
	p := newProxy(t)
	if _, err := get(t, p.client(), "https://10.0.0.1/"); !fetch.IsBlocked(err) {
		t.Fatalf("err = %v, want a blocked address", err)
	}
	if got := p.seen(); len(got) != 0 {
		t.Fatalf("proxy requests = %v, want none", got)
	}
}

func TestProxyKeepsTargetHost(t *testing.T) {
	p := newProxy(t)
	c := p.client()
	if _, err := get(t, c, "http://192.0.2.1//1.1.1.1/payload"); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, "http://192.0.2.1/", nil)
	req.Host = "10.0.0.1"
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := p.seen(); len(got) != 2 || got[0] != "GET http://192.0.2.1//1.1.1.1/payload" || got[1] != "GET http://192.0.2.1/" {
		t.Fatalf("proxy requests = %v", got)
	}
}

func TestProxyBlocksRedirectToPrivateTarget(t *testing.T) {
	p := newProxy(t)
	if _, err := get(t, p.client(), "http://192.0.2.1/redirect-private"); !fetch.IsBlocked(err) {
		t.Fatalf("err = %v, want a blocked address", err)
	}
	if got := p.seen(); len(got) != 1 {
		t.Fatalf("proxy requests = %v", got)
	}
}

func TestTimeoutWhenHeadersDoNotArrive(t *testing.T) {
	srv := newServer(t)
	c := fetch.NewClient(fetch.Options{AllowPrivateIPAddress: true, Proxy: noProxy, Timeout: 100 * time.Millisecond})
	var netErr net.Error
	if _, err := get(t, c, srv.URL+"/stall-headers"); !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("err = %v, want a timeout", err)
	}
}

func TestTimeoutAbortsStalledBody(t *testing.T) {
	srv := newServer(t)
	c := fetch.NewClient(fetch.Options{AllowPrivateIPAddress: true, Proxy: noProxy, Timeout: 100 * time.Millisecond})
	if _, err := get(t, c, srv.URL+"/stall-body"); err == nil {
		t.Fatal("want the body read to time out")
	}
}

func TestIsPublic(t *testing.T) {
	for addr, want := range map[string]bool{
<<<<<<< HEAD
		"8.8.8.8":            true,
		"1.1.1.1":            true,
		"2606:4700::1111":    true,
		"127.0.0.1":          false,
		"10.1.2.3":           false,
		"172.16.0.1":         false,
		"192.168.1.1":        false,
		"169.254.169.254":    false,
		"100.64.0.1":         false,
		"0.0.0.0":            false,
		"224.0.0.1":          false,
		"255.255.255.255":    false,
		"192.0.2.1":          false,
		"198.18.0.1":         false,
		"240.0.0.1":          false,
		"::1":                false,
		"::":                 false,
		"fe80::1":            false,
		"fc00::1":            false,
		"ff02::1":            false,
		"::ffff:127.0.0.1":   false,
		"::ffff:8.8.8.8":     true,
		"64:ff9b::808:808":   false,
		"2001:db8::1":        false,
		"2002:7f00:1::":      false,
		"2001:0:4136:e378::": false,
=======
		"8.8.8.8":              true,
		"1.1.1.1":              true,
		"2606:4700::1111":      true,
		"127.0.0.1":            false,
		"10.1.2.3":             false,
		"172.16.0.1":           false,
		"192.168.1.1":          false,
		"169.254.169.254":      false,
		"100.64.0.1":           false,
		"0.0.0.0":              false,
		"224.0.0.1":            false,
		"255.255.255.255":      false,
		"192.0.2.1":            false,
		"198.18.0.1":           false,
		"240.0.0.1":            false,
		"::1":                  false,
		"::":                   false,
		"fe80::1":              false,
		"fc00::1":              false,
		"ff02::1":              false,
		"::ffff:127.0.0.1":     false,
		"::ffff:8.8.8.8":       true,
		"64:ff9b::808:808":     false,
		"2001:db8::1":          false,
		"2002:7f00:1::":        false,
		"2001:0:4136:e378::":   false,
		"64:ff9b:1::a9fe:a9fe": false,
		"fec0::1":              false,
		"100::1":               false,
		"5f00::1":              false,
		"3fff::1":              false,
		"2620:4f:8000::1":      false,
		"192.175.48.1":         false,
		"192.31.196.1":         false,
		"192.52.193.1":         false,
>>>>>>> claude/project-thread-h0tkf1-webhooks
	} {
		if got := fetch.IsPublic(netip.MustParseAddr(addr)); got != want {
			t.Errorf("IsPublic(%s) = %v, want %v", addr, got, want)
		}
	}
}
