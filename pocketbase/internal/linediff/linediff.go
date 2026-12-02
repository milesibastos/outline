// Package linediff ports shared/utils/LineDiffHelper.ts: unified diffs of
// the lines of two texts, which the MCP tools show document changes with.
package linediff

import (
	"fmt"
	"strings"
	"time"
)

// Unified returns the hunks of a unified diff between the lines of before
// and after, without file headers, with context unchanged lines around each
// change. Lines are compared as integer ids with Myers' O(ND) algorithm,
// and lines found on one side only are marked as changed before the diff
// runs. It returns "" when the lines are identical, and false when the
// diff did not complete before the deadline (the zero time for none).
func Unified(before, after string, context int, deadline time.Time) (string, bool) {
	a, b := splitLines(before), splitLines(after)
	removed, added, ok := diff(a, b, deadline)
	if !ok {
		return "", false
	}
	return formatHunks(a, b, removed, added, context), true
}

// splitLines splits text into lines; a trailing newline does not start a
// new line.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// diff finds the lines removed from a and the lines added in b.
func diff(a, b []string, deadline time.Time) (removed, added []bool, ok bool) {
	removed, added = make([]bool, len(a)), make([]bool, len(b))

	// Unchanged lines at the start and end are skipped before lines get ids.
	start, aEnd, bEnd := 0, len(a), len(b)
	for start < aEnd && start < bEnd && a[start] == b[start] {
		start++
	}
	for aEnd > start && bEnd > start && a[aEnd-1] == b[bEnd-1] {
		aEnd--
		bEnd--
	}
	ids := map[string]int{}
	toIDs := func(lines []string) []int {
		out := make([]int, len(lines))
		for i, line := range lines {
			id, seen := ids[line]
			if !seen {
				id = len(ids)
				ids[line] = id
			}
			out[i] = id
		}
		return out
	}
	aIDs, bIDs := toIDs(a[start:aEnd]), toIDs(b[start:bEnd])
	inA, inB := make([]bool, len(ids)), make([]bool, len(ids))
	for _, id := range aIDs {
		inA[id] = true
	}
	for _, id := range bIDs {
		inB[id] = true
	}

	// A line that is on one side only cannot match, so the diff skips it.
	var aShared, bShared, x, y []int
	for i, id := range aIDs {
		if inB[id] {
			aShared, x = append(aShared, i), append(x, id)
		} else {
			removed[start+i] = true
		}
	}
	for j, id := range bIDs {
		if inA[id] {
			bShared, y = append(bShared, j), append(y, id)
		} else {
			added[start+j] = true
		}
	}
	m := &myers{x: x, y: y, removed: make([]bool, len(x)), added: make([]bool, len(y)), deadline: deadline}
	if !m.compare(0, len(x), 0, len(y)) {
		return nil, nil, false
	}
	for i, r := range m.removed {
		removed[start+aShared[i]] = r
	}
	for j, r := range m.added {
		added[start+bShared[j]] = r
	}
	return removed, added, true
}

// myers is Myers' linear space diff of x and y, marking the removed and
// added entries.
type myers struct {
	x, y           []int
	removed, added []bool
	deadline       time.Time
}

// compare marks the shortest edit of x[a0:a1] into y[b0:b1]. It reports
// false when the deadline passed.
func (m *myers) compare(a0, a1, b0, b1 int) bool {
	for a0 < a1 && b0 < b1 && m.x[a0] == m.y[b0] {
		a0, b0 = a0+1, b0+1
	}
	for a1 > a0 && b1 > b0 && m.x[a1-1] == m.y[b1-1] {
		a1, b1 = a1-1, b1-1
	}
	switch {
	case a0 == a1:
		for j := b0; j < b1; j++ {
			m.added[j] = true
		}
		return true
	case b0 == b1:
		for i := a0; i < a1; i++ {
			m.removed[i] = true
		}
		return true
	}
	x, y, ok := m.split(a0, a1, b0, b1)
	return ok && m.compare(a0, x, b0, y) && m.compare(x, a1, y, b1)
}

// split finds the middle snake of x[a0:a1] and y[b0:b1], which have no
// common first or last entry, and returns a point on a shortest edit path
// that is neither its start nor its end.
func (m *myers) split(a0, a1, b0, b1 int) (int, int, bool) {
	n, mm := a1-a0, b1-b0
	delta := n - mm
	odd := delta%2 != 0
	limit := (n + mm + 1) / 2
	off := limit + 1

	// forward[k] is the furthest x on diagonal k = x-y from the start, and
	// backward[k] the furthest from the end, on the reversed sequences.
	forward, backward := make([]int, 2*off+1), make([]int, 2*off+1)
	for d := 0; d <= limit; d++ {
		// The diff stops once the deadline is reached, as Date.now() >=
		// deadline in LineDiffHelper.
		if !m.deadline.IsZero() && !time.Now().Before(m.deadline) {
			return 0, 0, false
		}
		for k := -d; k <= d; k += 2 {
			x := forward[off+k-1] + 1
			if k == -d || k != d && forward[off+k-1] < forward[off+k+1] {
				x = forward[off+k+1]
			}
			y := x - k
			xs, ys := x, y
			for x < n && y < mm && m.x[a0+x] == m.y[b0+y] {
				x, y = x+1, y+1
			}
			forward[off+k] = x
			if r := delta - k; odd && r >= -(d-1) && r <= d-1 && x+backward[off+r] >= n {
				return a0 + xs, b0 + ys, true
			}
		}
		for k := -d; k <= d; k += 2 {
			x := backward[off+k-1] + 1
			if k == -d || k != d && backward[off+k-1] < backward[off+k+1] {
				x = backward[off+k+1]
			}
			y := x - k
			xs, ys := x, y
			for x < n && y < mm && m.x[a1-1-x] == m.y[b1-1-y] {
				x, y = x+1, y+1
			}
			backward[off+k] = x
			if r := delta - k; !odd && r >= -d && r <= d && x+forward[off+r] >= n {
				return a1 - xs, b1 - ys, true
			}
		}
	}
	panic("linediff: no middle snake")
}

// The edit script operations.
const (
	unchanged = iota
	removedOp
	addedOp
)

// formatHunks formats the changed lines as unified diff hunks without file
// headers, joined by newlines.
func formatHunks(a, b []string, removed, added []bool, context int) string {
	// The edit script has an operation for each entry, and the number of
	// before and after lines that come before the entry.
	length := len(a)
	for _, flag := range added {
		if flag {
			length++
		}
	}
	ops := make([]int, length)
	aCounts, bCounts := make([]int, length+1), make([]int, length+1)
	i, j := 0, 0
	for entry := range length {
		aCounts[entry], bCounts[entry] = i, j
		switch {
		case i < len(a) && removed[i]:
			ops[entry] = removedOp
			i++
		case j < len(b) && added[j]:
			ops[entry] = addedOp
			j++
		default:
			ops[entry] = unchanged
			i, j = i+1, j+1
		}
	}
	aCounts[length], bCounts[length] = i, j

	// An empty range starts at the line before it, as in unified diff output.
	span := func(counts []int, start, end int) string {
		first, lines := counts[start], counts[end]-counts[start]
		if lines > 0 {
			first++
		}
		return fmt.Sprintf("%d,%d", first, lines)
	}
	line := func(entry int) string {
		switch ops[entry] {
		case addedOp:
			return "+" + b[bCounts[entry]]
		case removedOp:
			return "-" + a[aCounts[entry]]
		}
		return " " + a[aCounts[entry]]
	}

	// Any context beyond the whole text is the whole text.
	context = min(context, length)
	var hunks []string
	for position := 0; position < length; {
		first := position
		for first < length && ops[first] == unchanged {
			first++
		}
		if first == length {
			break
		}

		// Changes separated by up to two contexts of unchanged lines share
		// a hunk.
		last := first
		for entry := first + 1; entry < length && entry-last-1 <= 2*context; entry++ {
			if ops[entry] != unchanged {
				last = entry
			}
		}
		start, end := max(position, first-context), min(length, last+1+context)
		hunks = append(hunks, "@@ -"+span(aCounts, start, end)+" +"+span(bCounts, start, end)+" @@")
		for entry := start; entry < end; entry++ {
			hunks = append(hunks, line(entry))
		}
		position = end
	}
	return strings.Join(hunks, "\n")
}
