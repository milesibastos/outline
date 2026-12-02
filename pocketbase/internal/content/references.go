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
		key := cmp.Or(urls.ParseID(m[1]))
		ref, ok := refs[key]
		if key == "" || !ok {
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

// DocumentIDs is ProsemirrorHelper.parseDocumentIds: the documents that
// document mentions and links point at, each once, in document order. A
// mention gives an id, a link the segment after /doc/, an id or a slug.
func DocumentIDs(data Data) []string {
	var doc referenceNode
	if json.Unmarshal(data, &doc) != nil {
		return nil
	}
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	var walk func(n referenceNode)
	walk = func(n referenceNode) {
		if n.Type == "mention" && n.Attrs.Type == "document" {
			add(n.Attrs.ModelID)
		}
		if n.Type == "text" {
			for _, m := range n.Marks {
				if m.Type == "link" {
					add(documentSlug(m.Attrs.Href))
				}
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(doc)
	return ids
}

type referenceNode struct {
	Type  string `json:"type"`
	Attrs struct {
		Type    string `json:"type"`
		ModelID string `json:"modelId"`
	} `json:"attrs"`
	Marks []struct {
		Type  string `json:"type"`
		Attrs struct {
			Href string `json:"href"`
		} `json:"attrs"`
	} `json:"marks"`
	Content []referenceNode `json:"content"`
}

// documentSlug is parseDocumentSlug: the path segment after "doc" in a URL
// on any host, or a path on this one. Without a "doc" segment it is the
// first segment, which is empty for a hierarchical path, and it is empty
// when href is not a URL.
func documentSlug(href string) string {
	if strings.HasPrefix(href, "/") {
		href = "http://localhost" + href
	}
	u, err := url.Parse(href)
	if err != nil || u.Scheme == "" {
		return ""
	}
	path := u.Opaque
	if path == "" {
		path = u.EscapedPath()
	}
	split := strings.Split(path, "/")
	i := slices.Index(split, "doc") + 1
	if i >= len(split) {
		return ""
	}
	return split[i]
}
