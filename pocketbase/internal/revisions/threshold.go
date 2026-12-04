package revisions

import (
	"bytes"
	"context"
	"unicode/utf16"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"golang.org/x/sync/errgroup"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Data is DocumentHelper.toProsemirror for a revision: its stored content,
// or else its markdown text parsed.
func Data(ctx context.Context, conv content.Converter, rev *core.Record) (content.Data, error) {
	return content.DocumentData(ctx, conv, records.JSON(rev, "content"), "", rev.GetString("text"))
}

// ChangedOver is DocumentHelper.isChangeOverThreshold: whether the title
// and plain text of after differ from before's by more than threshold
// edits. It is false when either revision is missing.
func ChangedOver(ctx context.Context, conv content.Converter, before, after *core.Record, threshold int) (bool, error) {
	if before == nil || after == nil {
		return false, nil
	}
	a, err := Data(ctx, conv, before)
	if err != nil {
		return false, err
	}
	b, err := Data(ctx, conv, after)
	if err != nil {
		return false, err
	}

	// The same content has the same text, and a common suffix does not
	// change the distance, so only the titles are compared then.
	var texts [2]string
	if !bytes.Equal(a, b) {
		g, ctx := errgroup.WithContext(ctx)
		for i, data := range []content.Data{a, b} {
			g.Go(func() (err error) {
				texts[i], err = conv.ProsemirrorToPlainText(ctx, data)
				return err
			})
		}
		if err := g.Wait(); err != nil {
			return false, err
		}
	}
	return editDistanceOver(before.GetString("title")+texts[0], after.GetString("title")+texts[1], threshold), nil
}

// editDistanceOver reports whether the Levenshtein distance between a and
// b, counted in UTF-16 code units like the ukkonen package, is over limit.
// Only the band of cells within limit of the diagonal is computed, after
// the common prefix and suffix are left out.
func editDistanceOver(a, b string, limit int) bool {
	for a != "" && b != "" {
		r, n := utf8.DecodeRuneInString(a)
		if s, m := utf8.DecodeRuneInString(b); r != s || n != m {
			break
		}
		a, b = a[n:], b[n:]
	}
	for a != "" && b != "" {
		r, n := utf8.DecodeLastRuneInString(a)
		if s, m := utf8.DecodeLastRuneInString(b); r != s || n != m {
			break
		}
		a, b = a[:len(a)-n], b[:len(b)-n]
	}
	x, y := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	if len(x) > len(y) {
		x, y = y, x
	}
	if len(y)-len(x) > limit {
		return true
	}

	// prev and cur are rows of the distances from a prefix of x to each
	// prefix of y. The cells either side of the band count as over limit.
	over := limit + 1
	prev, cur := make([]int, len(y)+1), make([]int, len(y)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(x); i++ {
		lo, hi := max(1, i-limit), min(len(y), i+limit)
		cur[lo-1] = over
		if lo == 1 {
			cur[0] = i
		}
		best := cur[lo-1]
		for j := lo; j <= hi; j++ {
			d := prev[j-1]
			if x[i-1] != y[j-1] {
				d = 1 + min(d, prev[j], cur[j-1])
			}
			cur[j] = d
			best = min(best, d)
		}
		if hi < len(y) {
			cur[hi+1] = over
		}
		if best > limit {
			return true
		}
		prev, cur = cur, prev
	}
	return prev[len(y)] > limit
}
