package urls

import "testing"

func TestDecodeURI(t *testing.T) {
	for in, want := range map[string]string{
		"My%20Doc.md": "My Doc.md", "caf%C3%A9": "café", "a%2Fb": "a%2Fb", "50%3F": "50%3F", "plain": "plain",
	} {
		if got, err := DecodeURI(in); err != nil || got != want {
			t.Errorf("DecodeURI(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"100%", "%zz", "%C3", "%C3%28"} {
		if _, err := DecodeURI(in); err == nil {
			t.Errorf("DecodeURI(%q) did not fail", in)
		}
	}
}

func TestIsJSSpace(t *testing.T) {
	for _, r := range []rune{' ', '\t', '\n', 0xa0, 0x2003, 0x3000, 0xfeff} {
		if !IsJSSpace(r) {
			t.Errorf("IsJSSpace(%U) = false", r)
		}
	}
	for _, r := range []rune{'a', 0x85, 0x200b} {
		if IsJSSpace(r) {
			t.Errorf("IsJSSpace(%U) = true", r)
		}
	}
}
