package content

import (
	"context"
	"slices"
	"strings"

	"github.com/pocketbase/pocketbase/core"
)

// DocumentSummary is Document.getSummary: the document's stored summary, or
// else a line of its plain text (the first for a document with a version,
// the second otherwise, as the first is the title in older documents).
func DocumentSummary(ctx context.Context, conv Converter, doc *core.Record) (string, error) {
	if s := doc.GetString("summary"); s != "" {
		return s, nil
	}
	text, err := conv.ProsemirrorToPlainText(ctx, Data(doc.GetString("content")))
	if err != nil {
		return "", err
	}
	lines := slices.DeleteFunc(strings.Split(text, "\n"), func(s string) bool { return s == "" })
	i := 1
	if doc.GetInt("version") != 0 {
		i = 0
	}
	if i < len(lines) {
		return lines[i], nil
	}
	return "", nil
}

// DisplayTitle is Document.displayTitle: the title, or "Untitled".
func DisplayTitle(doc *core.Record) string {
	if t := doc.GetString("title"); t != "" {
		return t
	}
	return "Untitled"
}
