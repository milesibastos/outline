package content

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// DocumentReference is where links to a document should point instead:
// another document's id and path.
type DocumentReference struct {
	ID   string
	Path string
}

// docPathRe matches a document's path, /doc/<id or slug-urlId> and the rest.
var docPathRe = regexp.MustCompile(`^/doc/([^/?#]+)(.*)$`)

// Rewrite changes a ProseMirror node in place. Apply runs rewrites over
// every node of some content.
type Rewrite func(node map[string]any)

// RemoveMarks is ProsemirrorHelper.removeMarks: it drops marks of the given
// types, on nodes and in their attrs.marks.
func RemoveMarks(types ...string) Rewrite {
	filter := func(m map[string]any) {
		marks, ok := m["marks"].([]any)
		if !ok {
			return
		}
		marks = slices.DeleteFunc(marks, func(m any) bool {
			mark, _ := m.(map[string]any)
			t, _ := mark["type"].(string)
			return slices.Contains(types, t)
		})
		if len(marks) > 0 {
			m["marks"] = marks
		} else {
			delete(m, "marks")
		}
	}
	return func(n map[string]any) {
		filter(n)
		if attrs, ok := n["attrs"].(map[string]any); ok {
			filter(attrs)
		}
	}
}

// ReplaceDocumentReferences is ProsemirrorHelper.replaceDocumentReferences:
// document mentions and links to the documents of refs, keyed by id and by
// urlId, point at their replacements instead. A link that shows its own url
// as text keeps showing it.
func ReplaceDocumentReferences(refs map[string]DocumentReference) Rewrite {
	replaceHref := func(href string) string {
		origin, path := "", href
		if !strings.HasPrefix(href, "/") {
			u, err := url.Parse(href)
			if err != nil || u.Scheme != "http" && u.Scheme != "https" {
				return href
			}
			origin = u.Scheme + "://" + u.Host
			path = u.EscapedPath()
			if u.RawQuery != "" {
				path += "?" + u.RawQuery
			}
			if u.Fragment != "" {
				path += "#" + u.EscapedFragment()
			}
		}
		m := docPathRe.FindStringSubmatch(path)
		if m == nil {
			return href
		}
		// The segment is a document id or a slug-urlId pair.
		uuidID, urlID := urls.ParseID(m[1])
		ref, ok := refs[cmp.Or(uuidID, urlID)]
		if !ok {
			return href
		}
		return origin + ref.Path + m[2]
	}
	return func(n map[string]any) {
		if attrs, ok := n["attrs"].(map[string]any); ok && n["type"] == "mention" && attrs["type"] == "document" {
			if id, ok := attrs["modelId"].(string); ok {
				if ref, ok := refs[id]; ok {
					attrs["modelId"] = ref.ID
				}
			}
		}
		marks, _ := n["marks"].([]any)
		for _, m := range marks {
			mark, _ := m.(map[string]any)
			attrs, _ := mark["attrs"].(map[string]any)
			href, ok := attrs["href"].(string)
			if mark["type"] != "link" || !ok {
				continue
			}
			replaced := replaceHref(href)
			if n["text"] == href {
				n["text"] = replaced
			}
			attrs["href"] = replaced
		}
	}
}

// Apply runs the rewrites on every node of the content, parents first, in
// one pass, and returns the changed content.
func Apply(data Data, rewrites ...Rewrite) (Data, error) {
	// Numbers are kept as written.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	var walk func(n map[string]any)
	walk = func(n map[string]any) {
		for _, rewrite := range rewrites {
			rewrite(n)
		}
		children, _ := n["content"].([]any)
		for _, c := range children {
			if child, ok := c.(map[string]any); ok {
				walk(child)
			}
		}
	}
	walk(doc)
	return json.Marshal(doc)
}
