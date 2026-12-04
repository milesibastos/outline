// Package urls builds the frontend paths of documents and collections, and
// their urlIds, as the Node server does (server/utils/slugify.ts,
// server/utils/url.ts, Document.getPath and Collection.getPath).
package urls

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/google/uuid"
)

//go:embed charmap.json
var charmapJSON []byte

// charmap and multicharmap are the slug library's (slug@11, rfc3986 mode)
// transliteration tables, exported from Node into charmap.json.
var charmap, multicharmap = func() (map[rune]string, map[string]string) {
	var parsed struct {
		Charmap      map[string]string `json:"charmap"`
		Multicharmap map[string]string `json:"multicharmap"`
	}
	if err := json.Unmarshal(charmapJSON, &parsed); err != nil {
		panic(err)
	}
	single := make(map[rune]string, len(parsed.Charmap))
	for k, v := range parsed.Charmap {
		single[[]rune(k)[0]] = v
	}
	return single, parsed.Multicharmap
}()

// multicharLengths lists the rune lengths of multicharmap's keys, longest
// first, so the longest match wins.
var multicharLengths = func() []int {
	var out []int
	for k := range multicharmap {
		out = append(out, len([]rune(k)))
	}
	slices.Sort(out)
	slices.Reverse(out)
	return slices.Compact(out)
}()

// Slugify converts text to the kebab-case slug used in frontend paths, like
// Outline's slugify. Unlike Outline it does not convert Chinese characters to
// Pinyin first, so a title written only in Han characters gets the slug
// library's fallback (a slug of the title's base64).
func Slugify(text string) string {
	if s := slugify(text); s != "" {
		return s
	}
	return slugify(base64.StdEncoding.EncodeToString([]byte(text)))
}

func slugify(text string) string {
	runes := []rune(strings.ToValidUTF8(text, "\uFFFD"))
	var b strings.Builder
next:
	for i := 0; i < len(runes); i++ {
		for _, n := range multicharLengths {
			if i+n <= len(runes) {
				if v, ok := multicharmap[string(runes[i:i+n])]; ok {
					b.WriteString(v)
					i += n - 1
					continue next
				}
			}
		}
		r := runes[i]
		switch {
		case charmap[r] != "":
			b.WriteString(strings.Replace(charmap[r], "-", " ", 1))
		case r == '-':
			b.WriteByte(' ')
		case r == '_' || r == '.' || r == '~' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z', IsJSSpace(r):
			b.WriteRune(r)
		}
	}
	s := strings.ReplaceAll(b.String(), ".", "")
	return strings.ToLower(strings.Join(strings.FieldsFunc(s, IsJSSpace), "-"))
}

// NewURLID returns a random 10 character alphanumeric urlId, like
// generateUrlId.
func NewURLID() string { return security.RandomStringWithAlphabet(urlIDLength, urlIDAlphabet) }

// URLIDFrom is a urlId derived from seed: always the same for one seed.
func URLIDFrom(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	id := make([]byte, urlIDLength)
	for i := range id {
		id[i] = urlIDAlphabet[int(sum[i])%len(urlIDAlphabet)]
	}
	return string(id)
}

const (
	urlIDLength   = 10
	urlIDAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

// slugURL matches UrlHelper.SLUG_URL_REGEX: an optional slug and a urlId.
var slugURL = regexp.MustCompile(`^(?:[0-9a-zA-Z-_~]*-)?([a-zA-Z0-9]{10,15})$`)

// ParseID tells how a model's findByPk reads id: as a uuid (lowercased), or
// as a "slug-urlId" path segment, returning the urlId. Both are empty when id
// is neither.
func ParseID(id string) (uuidID, urlID string) {
	if u, ok := CanonicalUUID(id); ok {
		return u, ""
	}
	if m := slugURL.FindStringSubmatch(id); m != nil {
		return "", m[1]
	}
	return "", ""
}

func path(prefix, title, urlID string) string {
	slug := "untitled"
	if title != "" {
		slug = Slugify(title)
	}
	return prefix + slug + "-" + urlID
}

// CanonicalUUID returns s in the lowercase, hyphenated form ids are stored
// in, and whether s is a UUID in that layout (in any letter case), like
// z.uuid().
func CanonicalUUID(s string) (string, bool) {
	if len(s) != 36 || uuid.Validate(s) != nil {
		return "", false
	}
	return strings.ToLower(s), true
}

// DocumentPath is Document.getPath: /doc/<slug>-<urlId>.
func DocumentPath(title, urlID string) string { return path("/doc/", title, urlID) }

// TemplatePath is Template.path: /settings/templates/<slug>-<urlId>.
func TemplatePath(title, urlID string) string { return path("/settings/templates/", title, urlID) }

// CollectionPath is Collection.getPath: /collection/<slug>-<urlId>.
func CollectionPath(name, urlID string) string { return path("/collection/", name, urlID) }

// encodeURIKept are the characters besides ASCII letters and digits that
// encodeURI leaves as they are.
const encodeURIKept = ";,/?:@&=+$-_.!~*'()#"

// EncodeURI is JavaScript's encodeURI: s with every byte of its UTF-8 form
// percent-encoded, except for letters, digits and encodeURIKept.
func EncodeURI(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte(encodeURIKept, c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// containsURLPattern is the pattern of containsUrl in shared/utils/urls.ts.
// The negated class is JavaScript's \s, which also covers Unicode spaces;
// Go's \s is ASCII only.
var containsURLPattern = regexp.MustCompile(`(www\.|file:|http:|https:)[^\t\n\v\f\r \x{00a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]+\w`)

// ContainsURL is containsUrl: whether text holds something that looks like
// a URL, which the NotContainsUrl validator rejects in names.
func ContainsURL(text string) bool { return containsURLPattern.MatchString(text) }
