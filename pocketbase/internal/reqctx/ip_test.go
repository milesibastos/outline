package reqctx

import "testing"

// Ports server/utils/ip.test.ts.
func TestNormalizeIP(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]string
	}{
		{"returns null for nullish or empty input", map[string]string{"": "", "   ": ""}},
		{"returns valid IPv4 unchanged", map[string]string{"192.168.1.1": "192.168.1.1"}},
		{"returns valid IPv6 unchanged", map[string]string{"2001:db8::1": "2001:db8::1"}},
		{"strips ::ffff: IPv4-mapped IPv6 prefix", map[string]string{"::ffff:127.0.0.1": "127.0.0.1", "::FFFF:127.0.0.1": "127.0.0.1"}},
		{"strips IPv6 zone identifier", map[string]string{"fe80::1%eth0": "fe80::1", "::ffff:127.0.0.1%eth0": "127.0.0.1", "10.0.0.1%1": "10.0.0.1"}},
		{"takes the first entry from an X-Forwarded-For chain", map[string]string{"203.0.113.1, 70.41.3.18, 150.172.238.178": "203.0.113.1"}},
		{"returns null for non-IP values", map[string]string{"unknown": "", "not-an-ip": "", "999.999.999.999": ""}},

		// PocketBase's RealIP expands IPv6 addresses.
		{"shortens expanded addresses", map[string]string{
			"2001:0db8:0000:0000:0000:0000:0000:0001":   "2001:db8::1",
			"0000:0000:0000:0000:0000:ffff:7f00:0001":   "127.0.0.1",
			"fe80:0000:0000:0000:0000:0000:0000:0001%1": "fe80::1",
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for in, want := range c.in {
				if got := NormalizeIP(in); got != want {
					t.Errorf("NormalizeIP(%q) = %q, want %q", in, got, want)
				}
			}
		})
	}
}
