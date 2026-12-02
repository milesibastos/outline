package linediff

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests port shared/utils/LineDiffHelper.test.ts.

func unified(t *testing.T, before, after string, context int) string {
	t.Helper()
	out, ok := Unified(before, after, context, time.Time{})
	if !ok {
		t.Fatal("the diff did not complete")
	}
	return out
}

func numbers(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = strconv.Itoa(i)
	}
	return out
}

func replaced(lines []string, with string, which ...string) string {
	out := slices.Clone(lines)
	for i, line := range out {
		if slices.Contains(which, line) {
			out[i] = with
		}
	}
	return strings.Join(out, "\n")
}

func TestUnified(t *testing.T) {
	ten := numbers(10)
	for _, tc := range []struct {
		name, before, after string
		context             int
		want                []string
	}{
		{"identical", "a\nb", "a\nb", 3, nil},
		{"identical but a trailing newline", "a\nb\n", "a\nb", 3, nil},
		{"both empty", "", "", 3, nil},
		{"add every line", "", "a\nb", 3, []string{"@@ -0,0 +1,2 @@", "+a", "+b"}},
		{"remove every line", "a\nb", "", 3, []string{"@@ -1,2 +0,0 @@", "-a", "-b"}},
		{"removed before added", "a\nb\nc", "a\nB\nc", 3, []string{"@@ -1,3 +1,3 @@", " a", "-b", "+B", " c"}},
		{"limited context", strings.Join(ten, "\n"), replaced(ten, "five", "5"), 1, []string{"@@ -5,3 +5,3 @@", " 4", "-5", "+five", " 6"}},
		{"merged hunks", strings.Join(ten, "\n"), replaced(ten, "x", "2", "5"), 1, []string{
			"@@ -2,6 +2,6 @@", " 1", "-2", "+x", " 3", " 4", "-5", "+x", " 6",
		}},
		{"split hunks", strings.Join(ten, "\n"), replaced(ten, "x", "2", "6"), 1, []string{
			"@@ -2,3 +2,3 @@", " 1", "-2", "+x", " 3",
			"@@ -6,3 +6,3 @@", " 5", "-6", "+x", " 7",
		}},
	} {
		if got := unified(t, tc.before, tc.after, tc.context); got != strings.Join(tc.want, "\n") {
			t.Errorf("%s: got\n%s", tc.name, got)
		}
	}
}

func TestUnifiedTimeout(t *testing.T) {
	before := numbers(100)
	after := slices.Clone(before)
	slices.Reverse(after)
	if out, ok := Unified(strings.Join(before, "\n"), strings.Join(after, "\n"), 3, time.Now()); ok {
		t.Fatalf("completed after the deadline: %q", out)
	}
}

// lcsLength is the length of the longest common subsequence of a and b.
func lcsLength(a, b []string) int {
	table := make([][]int, len(a)+1)
	for i := range table {
		table[i] = make([]int, len(b)+1)
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			if a[i-1] == b[j-1] {
				table[i][j] = table[i-1][j-1] + 1
			} else {
				table[i][j] = max(table[i-1][j], table[i][j-1])
			}
		}
	}
	return table[len(a)][len(b)]
}

func TestUnifiedShortest(t *testing.T) {
	seed := 1
	random := func() float64 {
		seed = seed * 16807 % 2147483647
		return float64(seed) / 2147483647
	}
	randomLines := func() []string {
		out := make([]string, int(random()*30))
		for i := range out {
			out[i] = []string{"a", "b", "c", "d", ""}[int(random()*5)]
		}
		return out
	}
	toText := func(lines []string) string {
		var b strings.Builder
		for _, line := range lines {
			b.WriteString(line + "\n")
		}
		return b.String()
	}
	for run := range 500 {
		a, b := randomLines(), randomLines()
		var lines []string
		for _, line := range strings.Split(unified(t, toText(a), toText(b), math.MaxInt), "\n") {
			if line != "" && !strings.HasPrefix(line, "@@") {
				lines = append(lines, line)
			}
		}

		// A diff of identical lines has no hunks to rebuild from.
		if len(lines) == 0 {
			if !slices.Equal(a, b) {
				t.Fatalf("run %d: no diff of %q and %q", run, a, b)
			}
			continue
		}
		var before, after []string
		changes := 0
		for _, line := range lines {
			if line[0] != ' ' {
				changes++
			}
			if line[0] != '+' {
				before = append(before, line[1:])
			}
			if line[0] != '-' {
				after = append(after, line[1:])
			}
		}
		if !slices.Equal(before, a) || !slices.Equal(after, b) {
			t.Fatalf("run %d: %q into %q gave %q", run, a, b, lines)
		}
		if want := len(a) + len(b) - 2*lcsLength(a, b); changes != want {
			t.Fatalf("run %d: %d changes, want %d", run, changes, want)
		}
	}
}
