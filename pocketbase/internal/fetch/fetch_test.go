package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestCheck(t *testing.T) {
	for addr, private := range map[string]bool{
		"8.8.8.8": false, "2606:4700::1111": false,
		"127.0.0.1": true, "10.1.2.3": true, "172.20.0.1": true, "192.168.1.1": true,
		"169.254.169.254": true, "100.64.0.1": true, "0.0.0.0": true, "::1": true,
		"fd00::1": true, "fe80::1": true, "::ffff:127.0.0.1": true,
	} {
		if err := Check(netip.MustParseAddr(addr), nil); (err != nil) != private {
			t.Errorf("%s: got %v", addr, err)
		}
	}
	allowed := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	if err := Check(netip.MustParseAddr("10.1.2.3"), allowed); err != nil {
		t.Fatalf("expected an allowed address, got %v", err)
	}
}

func TestAllowedFromEnv(t *testing.T) {
	t.Setenv("ALLOWED_PRIVATE_IP_ADDRESSES", "10.0.0.0/8, 127.0.0.1,nope")
	got := AllowedFromEnv()
	if len(got) != 2 || got[0].String() != "10.0.0.0/8" || got[1].String() != "127.0.0.1/32" {
		t.Fatalf("unexpected list %v", got)
	}
}

func TestClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	if res, err := Get(context.Background(), Client(time.Second, nil), srv.URL); err == nil {
		res.Body.Close()
		t.Fatal("expected a loopback address to be refused")
	}
	res, err := Get(context.Background(), Client(time.Second, []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}), srv.URL)
	if err != nil {
		t.Fatalf("expected an allowed address, got %v", err)
	}
	res.Body.Close()
}
