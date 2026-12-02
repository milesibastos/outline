package content

import (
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

// Public returns data transformed for a public share, in one pass. Fields
// it does not know are kept as they are.
func Public(data Data, opts PublicOptions) (Data, error) {
	var rewrites []Rewrite
	if len(opts.SignedURLs) > 0 {
		rewrites = append(rewrites, SignAttachmentURLs(opts.SignedURLs))
	}
	if opts.InternalURLBase != "" {
		rewrites = append(rewrites, ReplaceInternalURLs(opts.InternalURLBase))
	}
	if len(opts.RemoveMarks) > 0 {
		rewrites = append(rewrites, RemoveMarks(opts.RemoveMarks...))
	}
	return Apply(data, rewrites...)
}

// SignAttachmentURLs is ProsemirrorHelper.signAttachmentUrls: a node's src,
// else its href, else the href of each of its marks, pointing at an
// attachment in signed, is replaced by the signed URL.
func SignAttachmentURLs(signed map[string]string) Rewrite {
	sign := func(attrs map[string]any, key string) {
		href, _ := attrs[key].(string)
		if m := attachmentRedirectRe.FindStringSubmatch(href); m != nil {
			if url, ok := signed[strings.ToLower(m[1])]; ok {
				attrs[key] = url
			}
		}
	}
	return func(n map[string]any) {
		attrs, _ := n["attrs"].(map[string]any)
		switch {
		case truthy(attrs["src"]):
			sign(attrs, "src")
		case truthy(attrs["href"]):
			sign(attrs, "href")
		default:
			for _, m := range markAttrs(n["marks"]) {
				sign(m, "href")
			}
		}
	}
}

// ReplaceInternalURLs is ProsemirrorHelper.replaceInternalUrls: links to
// documents and collections, the node's own or else its marks', move under
// base.
func ReplaceInternalURLs(base string) Rewrite {
	replace := func(attrs map[string]any) {
		if href, ok := attrs["href"].(string); ok && (strings.HasPrefix(href, "/doc/") || strings.HasPrefix(href, "/collection/")) {
			attrs["href"] = base + href
		}
	}
	return func(n map[string]any) {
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

// truthy is JavaScript truthiness for the attribute values tested here:
// a string, or anything else that is set.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	}
	return true
}
