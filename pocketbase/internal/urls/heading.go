package urls

import (
	_ "embed"
	"encoding/json"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// HeadingSlug is headingToSlug in shared/editor/lib/headingToSlug.ts: the
// anchor of a heading with this text, before numbering duplicates. It maps
// characters with the slugify library's table, which headingToSlug uses and
// which differs from the slug library's table of Slugify (eg. "&" is "and"),
// and keeps characters outside it, such as letters of other scripts.
func HeadingSlug(text string) string {
	var b strings.Builder

	// slugify normalizes the text to NFC first.
	for _, r := range norm.NFC.String(strings.ToValidUTF8(text, "�")) {
		v, ok := slugifyCharmap[r]
		if !ok {
			v = string(r)
		}
		writeHeadingChars(&b, v)
	}
	slug := strings.ToLower(strings.Join(strings.FieldsFunc(b.String(), isJSSpace), "-"))
	return "h-" + EscapeHTML(slug)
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

// headingRemoved are the characters safeSlugify removes from a heading.
const headingRemoved = "!\"#$%&'.()*+,/:;<=>?@[]\\^_`{|}~"

// EscapeHTML is es-toolkit's escape, and the escape-html package: the five
// characters that matter in HTML text and quoted attributes as entities.
func EscapeHTML(s string) string { return htmlEscaper.Replace(s) }

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")

//go:embed slugify_charmap.json
var slugifyCharmapJSON []byte

// slugifyCharmap is the slugify library's (slugify@1.6) charMap, exported
// from Node into slugify_charmap.json. A character mapped to "" is dropped.
var slugifyCharmap = func() map[rune]string {
	var parsed map[string]string
	if err := json.Unmarshal(slugifyCharmapJSON, &parsed); err != nil {
		panic(err)
	}
	out := make(map[rune]string, len(parsed))
	for k, v := range parsed {
		out[[]rune(k)[0]] = v
	}
	return out
}()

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
