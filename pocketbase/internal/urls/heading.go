package urls

import (
	"strconv"
	"strings"
)

// headingRemoved are the characters safeSlugify removes from a heading.
const headingRemoved = "!\"#$%&'.()*+,/:;<=>?@[]\\^_`{|}~"

// htmlEscaper is es-toolkit's escape.
var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")

// HeadingSlug is headingToSlug in shared/editor/lib/headingToSlug.ts: the
// anchor of a heading with this text, before numbering duplicates. Unlike
// Slugify it keeps characters outside the slug library's map, such as
// letters of other scripts.
func HeadingSlug(text string) string {
	runes := []rune(strings.ToValidUTF8(text, "�"))
	var b strings.Builder
next:
	for i := 0; i < len(runes); i++ {
		for _, n := range multicharLengths {
			if i+n <= len(runes) {
				if v, ok := multicharmap[string(runes[i:i+n])]; ok {
					writeHeadingChars(&b, v)
					i += n - 1
					continue next
				}
			}
		}
		v, ok := charmap[runes[i]]
		if !ok {
			v = string(runes[i])
		}
		writeHeadingChars(&b, v)
	}
	slug := strings.ToLower(strings.Join(strings.FieldsFunc(b.String(), isJSSpace), "-"))
	return "h-" + htmlEscaper.Replace(slug)
}

// writeHeadingChars appends a mapped character as slugify does: the
// replacement "-" becomes a space, and removed characters are dropped.
func writeHeadingChars(b *strings.Builder, s string) {
	if s == "-" {
		b.WriteByte(' ')
		return
	}
	for _, r := range s {
		if !strings.ContainsRune(headingRemoved, r) {
			b.WriteRune(r)
		}
	}
}

// HeadingSlugger is HeadingSlugger: it numbers the slugs of headings with
// the same text, in document order.
type HeadingSlugger struct {
	counts map[string]int
	used   map[string]bool
}

// Slug returns the anchor of the next heading with text.
func (s *HeadingSlugger) Slug(text string) string {
	if s.counts == nil {
		s.counts, s.used = map[string]int{}, map[string]bool{}
	}
	base := HeadingSlug(text)
	index := s.counts[base]
	id := base
	if index > 0 {
		id = base + "-" + strconv.Itoa(index)
	}
	// A heading whose text ends in a number can match a suffixed duplicate.
	for s.used[id] {
		index++
		id = base + "-" + strconv.Itoa(index)
	}
	s.counts[base] = index + 1
	s.used[id] = true
	return id
}
