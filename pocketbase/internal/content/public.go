package content

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// PublicOptions are the transformations DocumentHelper.toJSON applies to
// content shown on a public share.
type PublicOptions struct {
	// SignedURLs maps attachment ids (lowercase) to signed URLs that replace
	// the attachments' redirect URLs (signAttachmentUrls).
	SignedURLs map[string]string

	// InternalURLBase prefixes the document and collection links, as
	// "/s/<shareId>" (replaceInternalUrls). It must not end with a slash.
	InternalURLBase string

	// RemoveMarks are the mark types to drop (removeMarks).
	RemoveMarks []string
}

// Public returns data transformed for a public share. Fields it does not
// know are kept as they are.
func Public(data Data, opts PublicOptions) (Data, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	if len(opts.SignedURLs) > 0 {
		walk(doc, func(n map[string]any) { signAttachmentURLs(n, opts.SignedURLs) })
	}
	if opts.InternalURLBase != "" {
		walk(doc, func(n map[string]any) { replaceInternalURLs(n, opts.InternalURLBase) })
	}
	if len(opts.RemoveMarks) > 0 {
		walk(doc, func(n map[string]any) { removeMarks(n, opts.RemoveMarks) })
	}
	return json.Marshal(doc)
}

// walk calls fn for n and each of its descendants.
func walk(n map[string]any, fn func(map[string]any)) {
	fn(n)
	children, _ := n["content"].([]any)
	for _, c := range children {
		if child, ok := c.(map[string]any); ok {
			walk(child, fn)
		}
	}
}

// signAttachmentURLs is ProsemirrorHelper.signAttachmentUrls for one node:
// its src, else its href, else the href of each of its marks.
func signAttachmentURLs(n map[string]any, signed map[string]string) {
	sign := func(v any) any {
		href, _ := v.(string)
		if m := attachmentRedirectRe.FindStringSubmatch(href); m != nil {
			if url, ok := signed[strings.ToLower(m[1])]; ok {
				return url
			}
		}
		return v
	}
	attrs, _ := n["attrs"].(map[string]any)
	switch {
	case truthy(attrs["src"]):
		attrs["src"] = sign(attrs["src"])
	case truthy(attrs["href"]):
		attrs["href"] = sign(attrs["href"])
	default:
		for _, m := range markAttrs(n["marks"]) {
			if truthy(m["href"]) {
				m["href"] = sign(m["href"])
			}
		}
	}
}

// replaceInternalURLs is ProsemirrorHelper.replaceInternalUrls for one node:
// links to documents and collections move under base.
func replaceInternalURLs(n map[string]any, base string) {
	replace := func(attrs map[string]any) {
		if href, ok := attrs["href"].(string); ok && (strings.HasPrefix(href, "/doc/") || strings.HasPrefix(href, "/collection/")) {
			attrs["href"] = base + href
		}
	}
	if attrs, _ := n["attrs"].(map[string]any); attrs != nil {
		if _, ok := attrs["href"].(string); ok {
			replace(attrs)
			return
		}
	}
	for _, m := range markAttrs(n["marks"]) {
		replace(m)
	}
}

// removeMarks is ProsemirrorHelper.removeMarks for one node: its marks and
// the marks in its attrs (images keep theirs there) lose the given types.
func removeMarks(n map[string]any, types []string) {
	keep := func(v any) []any {
		marks, _ := v.([]any)
		return slices.DeleteFunc(slices.Clone(marks), func(m any) bool {
			mark, _ := m.(map[string]any)
			t, _ := mark["type"].(string)
			return slices.Contains(types, t)
		})
	}
	if truthy(n["marks"]) {
		if rest := keep(n["marks"]); len(rest) > 0 {
			n["marks"] = rest
		} else {
			delete(n, "marks")
		}
	}
	if attrs, _ := n["attrs"].(map[string]any); attrs != nil && truthy(attrs["marks"]) {
		if rest := keep(attrs["marks"]); len(rest) > 0 {
			attrs["marks"] = rest
		} else {
			delete(attrs, "marks")
		}
	}
}

// markAttrs returns the attrs of each mark that has them.
func markAttrs(v any) []map[string]any {
	marks, _ := v.([]any)
	var out []map[string]any
	for _, m := range marks {
		mark, _ := m.(map[string]any)
		if attrs, ok := mark["attrs"].(map[string]any); ok {
			out = append(out, attrs)
		}
	}
	return out
}

// truthy is JavaScript truthiness for decoded JSON values.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		return err == nil && f != 0
	}
	return true
}
