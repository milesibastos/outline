package content

import (
	"context"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// DocumentSummary is Document.getSummary: the document's stored summary, or
// else a line of its plain text (the first for a document with a version,
// the second otherwise, as the first is the title in older documents). A
// document without stored content is read from its state or text, as
// DocumentHelper.toPlainText does.
func DocumentSummary(ctx context.Context, conv Converter, doc *core.Record) (string, error) {
	if s := doc.GetString("summary"); s != "" {
		return s, nil
	}
	var stored Data
	if raw := doc.GetString("content"); raw != "" && raw != "null" {
		stored = Data(raw)
	}
	data, err := DocumentData(ctx, conv, stored, doc.GetString("state"), doc.GetString("text"))
	if err != nil {
		return "", err
	}
	text, err := conv.ProsemirrorToPlainText(ctx, data)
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
