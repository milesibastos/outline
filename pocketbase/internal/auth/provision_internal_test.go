package auth

import "testing"

func TestDomainAllowedIn(t *testing.T) {
	cases := []struct {
		domains []string
		in      string
		want    bool
	}{
		{nil, "ada@example.com", true},
		{[]string{"acme.com"}, "ada@acme.com", true},
		{[]string{"acme.com"}, "ada@ACME.com", true},
		{[]string{"Acme.com"}, "acme.com", true},
		{[]string{"acme.com"}, "ada@example.com", false},

		// Unicode case folding would match the long s to "s".
		{[]string{"sales.com"}, "ada@ſales.com", false},
	}
	for _, c := range cases {
		if got := domainAllowedIn(c.domains, c.in); got != c.want {
			t.Errorf("domainAllowedIn(%v, %q) = %v, want %v", c.domains, c.in, got, c.want)
		}
	}
}
