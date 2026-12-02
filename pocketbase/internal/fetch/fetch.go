// Package fetch is server/utils/fetch.ts: an HTTP client for URLs that
// users supply, which refuses to connect to private, loopback, link-local
// and other non-public addresses (server/utils/requestFilteringAgent)
// unless they are allowed by ALLOWED_PRIVATE_IP_ADDRESSES.
package fetch

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
)

// ChromeUserAgent is chromeUserAgent: a browser user agent, for servers that
// answer bots differently.
const ChromeUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36"

// nonPublic are the ranges that ipaddr.js does not call "unicast", which the
// Node server refuses to connect to.
var nonPublic = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"::/128", "::1/128", "64:ff9b::/96", "100::/64", "2001::/32", "2001:db8::/32",
		"2002::/16", "fc00::/7", "fe80::/10", "ff00::/8",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

// AllowedFromEnv parses ALLOWED_PRIVATE_IP_ADDRESSES: comma separated
// addresses or CIDR ranges that may be fetched although they are private.
func AllowedFromEnv() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range strings.Split(os.Getenv("ALLOWED_PRIVATE_IP_ADDRESSES"), ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
		} else if a, err := netip.ParseAddr(s); err == nil {
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return out
}

// Check is validateIPAddress: an error when addr may not be fetched.
func Check(addr netip.Addr, allowed []netip.Prefix) error {
	addr = addr.Unmap()
	for _, p := range allowed {
		if p.Contains(addr) {
			return nil
		}
	}
	for _, p := range nonPublic {
		if p.Contains(addr) {
			return fmt.Errorf("DNS lookup %s is not allowed. Because, It is private IP address.", addr)
		}
	}
	return nil
}

// Client returns an HTTP client with timeout that only connects to public
// addresses, or to those in allowed. Behind a proxy (HTTP_PROXY,
// HTTPS_PROXY) the target host is resolved and checked before the request
// goes to the proxy.
func Client(timeout time.Duration, allowed []netip.Prefix) *http.Client {
	dialer := &net.Dialer{
		Timeout: timeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			return Check(ap.Addr(), allowed)
		},
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DialContext = dialer.DialContext
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		proxy, err := http.ProxyFromEnvironment(req)
		if err != nil || proxy == nil {
			return proxy, err
		}
		// The dialer only sees the proxy's address, so check the target here.
		addrs, err := net.DefaultResolver.LookupNetIP(req.Context(), "ip", req.URL.Hostname())
		if err != nil {
			return nil, err
		}
		for _, a := range addrs {
			if err := Check(a, allowed); err != nil {
				return nil, err
			}
		}
		return proxy, nil
	}
	return &http.Client{Timeout: timeout, Transport: transport}
}

// Get requests url with the Chrome user agent and returns the response,
// whose body the caller closes.
func Get(ctx context.Context, client *http.Client, rawURL string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", ChromeUserAgent)
	return client.Do(req)
}
