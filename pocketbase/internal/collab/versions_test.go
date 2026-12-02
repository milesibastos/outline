package collab

import "testing"

func TestNewerVersion(t *testing.T) {
	for _, c := range []struct{ a, b, want string }{
		{"", "1.0.0", "1.0.0"},
		{"1.0.0", "", "1.0.0"},
		{"1.2.0", "1.10.0", "1.10.0"},
		{"2.0.0", "1.10.0", "2.0.0"},
		{"17.2.0-beta", "17.2.0", "17.2.0"},
		{"17.2.0", "17.2.0-beta", "17.2.0"},
		{"17.2.0-alpha", "17.2.0-beta", "17.2.0-beta"},
		{"17.2.0+build.1", "17.2.0", "17.2.0+build.1"},
	} {
		if got := newerVersion(c.a, c.b); got != c.want {
			t.Errorf("newerVersion(%q, %q) = %q, want %q", c.a, c.b, got, c.want)
		}
	}
}
