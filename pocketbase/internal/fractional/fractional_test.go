package fractional

import (
	"bufio"
	"encoding/json"
	"os"
	"testing"
)

func TestBetweenOrdersKeys(t *testing.T) {
	keys := []string{}
	prev := ""

	// append 200 keys at the end
	for i := 0; i < 200; i++ {
		k, err := Between(prev, "")
		if err != nil {
			t.Fatal(err)
		}
		if k <= prev {
			t.Fatalf("%q is not after %q", k, prev)
		}
		keys = append(keys, k)
		prev = k
	}

	// insert repeatedly between the first two keys
	a, b := keys[0], keys[1]
	for i := 0; i < 200; i++ {
		k, err := Between(a, b)
		if err != nil {
			t.Fatal(err)
		}
		if !(a < k && k < b) {
			t.Fatalf("%q is not between %q and %q", k, a, b)
		}
		b = k
	}
}

// Keys outside printable ASCII would be written back as multi-byte runes and
// sort out of place, so they are refused.
func TestBetweenRejectsNonPrintableKeys(t *testing.T) {
	for _, c := range [][2]string{{"\u00e9", ""}, {"", "\u00e9"}, {"a", "a\x7f"}, {"\x01", ""}, {"", "\x01"}} {
		if k, err := Between(c[0], c[1]); err != ErrInvalidKey {
			t.Errorf("Between(%q, %q) = %q, %v; want ErrInvalidKey", c[0], c[1], k, err)
		}
	}
}

// TestMatchesJS compares against vectors produced by the npm package. The
// file is written by gen.js.
func TestMatchesJS(t *testing.T) {
	f, err := os.Open("vectors.jsonl")
	if err != nil {
		t.Fatal("no vectors:", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		var v [3]string
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		a, b, want := v[0], v[1], v[2]
		got, err := Between(a, b)
		if err != nil || got != want {
			t.Fatalf("Between(%q, %q) = %q, %v; want %q", a, b, got, err, want)
		}
		n++
	}
	if n == 0 {
		t.Fatal("no vectors read")
	}
}
