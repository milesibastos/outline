package revisions

import (
	"math/rand/v2"
	"testing"
)

func TestEditDistanceOver(t *testing.T) {
	cases := []struct {
		a, b  string
		limit int
		want  bool
	}{
		{"", "", 5, false},
		{"Body", "Body!", 5, false},
		{"kitten", "sitting", 3, false},
		{"kitten", "sitting", 2, true},
		{"", "abcdef", 5, true},
		{"abcde", "", 5, false},
		{"Hello world", "Hxllx wxrld", 3, false},
		{"Hello world", "Hxllx wxrlx", 3, true},
		{"prefix middle suffix", "prefix MIDDLE suffix", 6, false},
		{"prefix middle suffix", "prefix MIDDLE suffix", 5, true},
		{"abcdefgh", "badcfehg", 5, false},
		{"abcdefgh", "badcfehg", 4, true},

		// An emoji is two UTF-16 code units, as in JavaScript.
		{"a", "a😀😀😀", 5, true},
	}
	for _, c := range cases {
		if got := editDistanceOver(c.a, c.b, c.limit); got != c.want {
			t.Errorf("EditDistanceOver(%q, %q, %d) = %v, want %v", c.a, c.b, c.limit, got, c.want)
		}
	}

	// The band gives the answer of the full table.
	rng := rand.New(rand.NewPCG(1, 2))
	word := func() string {
		b := make([]byte, rng.IntN(12))
		for i := range b {
			b[i] = "abc"[rng.IntN(3)]
		}
		return string(b)
	}
	for range 5000 {
		a, b, limit := word(), word(), rng.IntN(7)
		if got, want := editDistanceOver(a, b, limit), levenshtein(a, b) > limit; got != want {
			t.Fatalf("EditDistanceOver(%q, %q, %d) = %v, want %v", a, b, limit, got, want)
		}
	}
}

// levenshtein is the edit distance of two ASCII strings, from the full
// table.
func levenshtein(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
