package content

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/milesibastos/outline/pocketbase/internal/linediff"
)

// Equal reports whether two JSON documents hold the same value
// (fast-deep-equal). The sidecar sends canonical content and it is stored
// verbatim, so unchanged content is usually byte for byte the same.
func Equal(a, b Data) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// MarkdownDiff is DocumentHelper.toMarkdownDiff: the unified diff of the
// raw markdown of two contents, where nil content is empty, with
// contextLines unchanged lines around each change. Patch edits match
// against the raw serializer output, so it is not normalized. ok is false
// when the diff did not complete within timeout.
func MarkdownDiff(ctx context.Context, conv Converter, before, after Data, contextLines int, timeout time.Duration) (diff string, ok bool, err error) {
	if Equal(before, after) {
		return "", true, nil
	}
	texts := make([]string, 2)
	g, ctx := errgroup.WithContext(ctx)
	for i, data := range []Data{before, after} {
		if data == nil {
			continue
		}
		g.Go(func() (err error) {
			texts[i], err = conv.ProsemirrorToRawMarkdown(ctx, data)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return "", false, err
	}
	diff, ok = linediff.Unified(texts[0], texts[1], contextLines, time.Now().Add(timeout))
	return diff, ok, nil
}
