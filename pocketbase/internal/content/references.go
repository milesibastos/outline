package content

import (
	"bytes"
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

// RemoveMarks is ProsemirrorHelper.removeMarks: the content without marks
// of the given types, on nodes and in their attrs.marks.
func RemoveMarks(data Data, types ...string) (Data, error) {
	return transform(data, func(n map[string]any) {
		removed := func(m any) bool {
			mark, _ := m.(map[string]any)
			t, _ := mark["type"].(string)
			return slices.Contains(types, t)
		}
		if marks, ok := n["marks"].([]any); ok {
			if marks = slices.DeleteFunc(marks, removed); len(marks) > 0 {
				n["marks"] = marks
			} else {
				delete(n, "marks")
			}
		}
		if attrs, ok := n["attrs"].(map[string]any); ok {
			if marks, ok := attrs["marks"].([]any); ok {
				if marks = slices.DeleteFunc(marks, removed); len(marks) > 0 {
					attrs["marks"] = marks
				} else {
					delete(attrs, "marks")
				}
			}
		}
	})
}

// ReplaceDocumentReferences is ProsemirrorHelper.replaceDocumentReferences:
// document mentions and links to the documents of refs, keyed by id and by
// urlId, point at their replacements instead. A link that shows its own url
// as text keeps showing it.
func ReplaceDocumentReferences(data Data, refs map[string]DocumentReference) (Data, error) {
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
		ref, ok := refs[m[1]]
		if !ok {
			if _, urlID := urls.ParseID(m[1]); urlID != "" {
				ref, ok = refs[urlID]
			}
		}
		if !ok {
			return href
		}
		return origin + ref.Path + m[2]
	}
	return transform(data, func(n map[string]any) {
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
	})
}

// transform calls fn on every node of the content, parents first, and
// returns the changed content.
func transform(data Data, fn func(n map[string]any)) (Data, error) {
	// Numbers are kept as written.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	var walk func(n map[string]any)
	walk = func(n map[string]any) {
		fn(n)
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
