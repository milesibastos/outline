/*
Package fetch ports server/utils/fetch.ts and its request filtering agent: an
HTTP client for URLs that users supply, which refuses to connect to private,
loopback, link-local and other non-unicast addresses unless they are allowed.

Direct connections check the address being dialed, after DNS resolution, so
a DNS answer that changes between a check and the connection cannot reach a
private address. Redirects are checked the same way. When a proxy is configured in the environment (HTTP_PROXY, HTTPS_PROXY,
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
	"syscall"
	"time"
)

// UserAgent is the Node server's chromeUserAgent, a browser user agent that
// some sites require before they serve files.
const UserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36"

// Options configure a Client.
type Options struct {
<<<<<<< HEAD
	// AllowPrivateIPAddress allows every address, as allowPrivateIPAddress
	// does in the Node server.
=======
	// AllowPrivateIPAddress allows every address but the unspecified ones
	// (0.0.0.0/8 and ::), as allowPrivateIPAddress does in the Node server.
>>>>>>> claude/project-thread-h0tkf1-webhooks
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
// to. Requests without a User-Agent header get the Node server's
// outlineUserAgent ("Outline-", which Node follows with a version when set).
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

	// Direct connections check the address actually dialed, after DNS, so a
	// changing DNS answer cannot reach a private address.
	direct := http.DefaultTransport.(*http.Transport).Clone()
	direct.Proxy = nil
	direct.DialContext = (&net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Resolver:  opts.Resolver,
		ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			return f.check(host, ip)
		},
	}).DialContext
	// Proxied connections go to the proxy, which is trusted; the target is
<<<<<<< HEAD
	// checked in RoundTrip instead.
	proxied := http.DefaultTransport.(*http.Transport).Clone()
	proxied.Proxy = opts.Proxy
=======
	// checked in RoundTrip instead. The proxy is the one RoundTrip checked the
	// target for, so a second lookup cannot send the request directly, past
	// the address filter.
	proxied := http.DefaultTransport.(*http.Transport).Clone()
	proxied.Proxy = func(req *http.Request) (*url.URL, error) {
		if proxy, ok := req.Context().Value(proxyKey{}).(*url.URL); ok && proxy != nil {
			return proxy, nil
		}
		return nil, errors.New("fetch: proxied request without a checked proxy")
	}
>>>>>>> claude/project-thread-h0tkf1-webhooks

	return &http.Client{
		Transport: &transport{proxy: opts.Proxy, direct: direct, proxied: proxied, filter: f},
		Timeout:   opts.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > opts.MaxRedirects {
				return fmt.Errorf("maximum redirect reached at: %s", req.URL)
			}
			return nil
		},
	}
}

// transport sends each request, redirects included, directly or through
// the proxy the environment picks for it.
type transport struct {
	proxy           func(*http.Request) (*url.URL, error)
	direct, proxied *http.Transport
	filter          *filter
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get("User-Agent") == "" {
		req = req.Clone(req.Context())
		req.Header.Set("User-Agent", "Outline-")
	}
	proxy, err := t.proxy(req)
	if err != nil {
		return nil, err
	}
	if proxy == nil {
		return t.direct.RoundTrip(req)
	}
	// The proxy connects to the target, so check the target first. Through
	// a proxy, Go writes a custom Host header into the request line, and the
	// proxy would connect to that host instead: drop it.
	if err := t.filter.checkHost(req.Context(), req.URL.Hostname()); err != nil {
		return nil, err
	}
<<<<<<< HEAD
	if req.Host != "" && req.Host != req.URL.Host {
		req = req.Clone(req.Context())
=======
	req = req.WithContext(context.WithValue(req.Context(), proxyKey{}, proxy))
	if req.Host != "" && req.Host != req.URL.Host {
>>>>>>> claude/project-thread-h0tkf1-webhooks
		req.Host = ""
	}
	return t.proxied.RoundTrip(req)
}

<<<<<<< HEAD
=======
// CloseIdleConnections closes the idle connections of both transports, so
// http.Client.CloseIdleConnections reaches them.
func (t *transport) CloseIdleConnections() {
	t.direct.CloseIdleConnections()
	t.proxied.CloseIdleConnections()
}

// proxyKey keys the proxy RoundTrip picked in a proxied request's context.
type proxyKey struct{}

>>>>>>> claude/project-thread-h0tkf1-webhooks
type filter struct {
	allowAll bool
	allow    []netip.Prefix
	resolver *net.Resolver
}

// checkHost fails if any address host resolves to is not allowed, as the
// Node filtering agent does.
func (f *filter) checkHost(ctx context.Context, host string) error {
	ips := []netip.Addr{}
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = append(ips, ip)
	} else if ips, err = f.resolver.LookupNetIP(ctx, "ip", host); err != nil {
		return err
	}
	for _, ip := range ips {
		if err := f.check(host, ip); err != nil {
			return err
		}
	}
	return nil
}

<<<<<<< HEAD
// check mirrors validateIPAddress: listed addresses are allowed, and
// otherwise only unicast addresses are.
func (f *filter) check(host string, ip netip.Addr) error {
	ip = ip.Unmap()
	if f.allowAll || IsPublic(ip) {
		return nil
	}
=======
// check mirrors validateIPAddress: listed addresses are allowed, the
// unspecified ones never are otherwise, and the rest are allowed when they
// are unicast or every private address is allowed.
func (f *filter) check(host string, ip netip.Addr) error {
	ip = ip.Unmap()
>>>>>>> claude/project-thread-h0tkf1-webhooks
	for _, p := range f.allow {
		if p.Contains(ip) {
			return nil
		}
	}
<<<<<<< HEAD
	return &BlockedAddressError{Host: host, Address: ip}
}

=======
	if !isUnspecified(ip) && (f.allowAll || IsPublic(ip)) {
		return nil
	}
	return &BlockedAddressError{Host: host, Address: ip}
}

// isUnspecified reports whether ip is in the range ipaddr.js calls
// "unspecified": 0.0.0.0/8 or ::.
func isUnspecified(ip netip.Addr) bool {
	return ip.IsUnspecified() || ip.Is4() && ip.As4()[0] == 0
}

>>>>>>> claude/project-thread-h0tkf1-webhooks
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
<<<<<<< HEAD
	"64:ff9b::/96",       // rfc6052
	"::ffff:0:0:0/96",    // rfc6145
	"2001::/23",          // teredo, benchmarking, amt, orchid and other IETF assignments
	"2001:db8::/32",      // reserved (documentation)
	"2002::/16",          // 6to4
=======
	"192.175.48.0/24",    // as112
	"192.31.196.0/24",    // as112
	"192.52.193.0/24",    // amt
	"fec0::/10",          // deprecatedSiteLocal
	"100::/64",           // discard
	"::ffff:0:0:0/96",    // rfc6145
	"64:ff9b::/96",       // rfc6052
	"64:ff9b:1::/48",     // rfc6052 (RFC 8215 local-use NAT64)
	"2002::/16",          // 6to4
	"2001::/23",          // teredo, benchmarking, amt, as112v6, orchid and other IETF assignments
	"2620:4f:8000::/48",  // as112v6
	"5f00::/16",          // segmentRouting
	"2001:db8::/32",      // reserved (documentation)
	"3fff::/20",          // reserved (documentation)
>>>>>>> claude/project-thread-h0tkf1-webhooks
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
