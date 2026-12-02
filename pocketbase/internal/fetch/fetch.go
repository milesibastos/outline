/*
Package fetch ports server/utils/fetch.ts and its request filtering agent: an
HTTP client for URLs that users supply, which refuses to connect to private,
loopback, link-local and other non-unicast addresses unless they are allowed.

Every address a host name resolves to is checked, and the client dials the
checked address itself, so a DNS answer that changes between the check and
the connection cannot reach a private address. Redirects are checked the same
way. When a proxy is configured in the environment (HTTP_PROXY, HTTPS_PROXY,
NO_PROXY), requests go through it and the target host is checked before the
proxy is asked to connect; the proxy resolves the name again, so only egress
rules on the proxy can fully prevent DNS rebinding there.

ALLOWED_PRIVATE_IP_ADDRESSES is a comma separated list of IP addresses and
CIDR ranges that may be requested even though they are private, as in the
Node server.
*/
package fetch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// UserAgent is the Node server's chromeUserAgent, a browser user agent that
// some sites require before they serve files.
const UserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36"

// Options configure a Client.
type Options struct {
	// AllowPrivateIPAddress allows every address, as allowPrivateIPAddress
	// does in the Node server.
	AllowPrivateIPAddress bool

	// AllowIPAddressList lists private addresses and CIDR ranges that may be
	// requested. Nil reads ALLOWED_PRIVATE_IP_ADDRESSES; an empty, non-nil
	// list blocks every private address.
	AllowIPAddressList []string

	// Timeout limits the whole request, including reading the body.
	Timeout time.Duration

	// MaxRedirects is how many redirects are followed (default 20, as
	// node-fetch).
	MaxRedirects int

	// Proxy picks the proxy of a request (default
	// http.ProxyFromEnvironment).
	Proxy func(*http.Request) (*url.URL, error)

	// Resolver resolves host names (default net.DefaultResolver).
	Resolver *net.Resolver
}

// BlockedAddressError is returned, wrapped, when a request would connect to
// an address that is not allowed. The Node server answers these with a 400.
type BlockedAddressError struct {
	Host    string
	Address netip.Addr
}

func (e *BlockedAddressError) Error() string {
	return fmt.Sprintf("DNS lookup %s (host: %s) is not allowed because it is a private IP address", e.Address, e.Host)
}

// IsBlocked reports whether err comes from a blocked address.
func IsBlocked(err error) bool {
	var blocked *BlockedAddressError
	return errors.As(err, &blocked)
}

// NewClient returns an http.Client that filters the addresses it connects
// to. See requestGuard for the headers it changes.
func NewClient(opts Options) *http.Client {
	if opts.AllowIPAddressList == nil {
		opts.AllowIPAddressList = splitList(os.Getenv("ALLOWED_PRIVATE_IP_ADDRESSES"))
	}
	if opts.MaxRedirects <= 0 {
		opts.MaxRedirects = 20
	}
	if opts.Proxy == nil {
		opts.Proxy = http.ProxyFromEnvironment
	}
	if opts.Resolver == nil {
		opts.Resolver = net.DefaultResolver
	}
	f := &filter{
		allowAll: opts.AllowPrivateIPAddress,
		allow:    parsePrefixes(opts.AllowIPAddressList),
		resolver: opts.Resolver,
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		proxy, err := opts.Proxy(req)
		if err != nil || proxy == nil {
			return proxy, err
		}
		// The proxy connects to the target, so check the target here; the
		// connection to the proxy itself is trusted.
		if _, err := f.resolve(req.Context(), req.URL.Hostname()); err != nil {
			return nil, err
		}
		f.trustProxy(proxyAddr(proxy))
		return proxy, nil
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if f.trusted(addr) {
			return dialer.DialContext(ctx, network, addr)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := f.resolve(ctx, host)
		if err != nil {
			return nil, err
		}
		var dialErr error
		for _, ip := range ips {
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
			dialErr = err
		}
		return nil, dialErr
	}

	return &http.Client{
		Transport: requestGuard{transport},
		Timeout:   opts.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > opts.MaxRedirects {
				return fmt.Errorf("maximum redirect reached at: %s", req.URL)
			}
			return nil
		},
	}
}

// requestGuard sets the Outline user agent on requests that have none, like
// outlineUserAgent in the Node server (which appends a version when set),
// and drops a Host header that differs from the URL: through a proxy, Go
// writes that host into the request line, so the proxy would connect to a
// host that was never checked.
type requestGuard struct{ next http.RoundTripper }

func (g requestGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	setAgent := req.Header.Get("User-Agent") == ""
	if setAgent || (req.Host != "" && req.Host != req.URL.Host) {
		req = req.Clone(req.Context())
		req.Host = ""
		if setAgent {
			req.Header.Set("User-Agent", "Outline-")
		}
	}
	return g.next.RoundTrip(req)
}

type filter struct {
	allowAll bool
	allow    []netip.Prefix
	resolver *net.Resolver

	mu      sync.Mutex
	proxies map[string]bool
}

func (f *filter) trustProxy(addr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.proxies == nil {
		f.proxies = map[string]bool{}
	}
	f.proxies[addr] = true
}

func (f *filter) trusted(addr string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.proxies[addr]
}

// resolve returns host's addresses, failing if any of them is not allowed,
// as the Node filtering agent does.
func (f *filter) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		if ips, err = f.resolver.LookupNetIP(ctx, "ip", host); err != nil {
			return nil, err
		}
	}
	for i, ip := range ips {
		ips[i] = ip.Unmap()
		if !f.allowed(ips[i]) {
			return nil, &BlockedAddressError{Host: host, Address: ips[i]}
		}
	}
	return ips, nil
}

// allowed mirrors validateIPAddress: listed addresses are allowed, and
// otherwise only unicast addresses are.
func (f *filter) allowed(ip netip.Addr) bool {
	if f.allowAll {
		return true
	}
	for _, p := range f.allow {
		if p.Contains(ip) {
			return true
		}
	}
	return IsPublic(ip)
}

// IsPublic reports whether ip is in the range ipaddr.js calls "unicast":
// not private, loopback, link-local, multicast, reserved or another special
// purpose range.
func IsPublic(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range specialRanges {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// specialRanges are the non-unicast ranges of ipaddr.js that
// netip.Addr.IsGlobalUnicast and IsPrivate do not already exclude.
var specialRanges = mustPrefixes(
	"0.0.0.0/8",          // unspecified
	"100.64.0.0/10",      // carrierGradeNat
	"192.0.0.0/24",       // reserved
	"192.0.2.0/24",       // reserved (TEST-NET-1)
	"192.88.99.0/24",     // reserved
	"198.18.0.0/15",      // reserved (benchmarking)
	"198.51.100.0/24",    // reserved (TEST-NET-2)
	"203.0.113.0/24",     // reserved (TEST-NET-3)
	"240.0.0.0/4",        // reserved
	"255.255.255.255/32", // broadcast
	"64:ff9b::/96",       // rfc6052
	"::ffff:0:0:0/96",    // rfc6145
	"2001::/23",          // teredo, benchmarking, amt, orchid and other IETF assignments
	"2001:db8::/32",      // reserved (documentation)
	"2002::/16",          // 6to4
)

func mustPrefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// parsePrefixes parses addresses and CIDR ranges, skipping invalid entries
// as the Node server does.
func parsePrefixes(list []string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range list {
		if ip, err := netip.ParseAddr(s); err == nil {
			ip = ip.Unmap()
			out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
		} else if p, err := netip.ParsePrefix(s); err == nil {
			if p.Addr().Is4In6() && p.Bits() >= 96 {
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			out = append(out, p.Masked())
		}
	}
	return out
}

func splitList(s string) []string {
	var out []string
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// proxyAddr is the host:port the transport dials for proxy.
func proxyAddr(proxy *url.URL) string {
	port := proxy.Port()
	if port == "" {
		switch proxy.Scheme {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(proxy.Hostname(), port)
}
