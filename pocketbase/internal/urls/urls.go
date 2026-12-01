// Package urls builds the frontend paths of documents and collections, and
// their urlIds, as the Node server does (server/utils/slugify.ts,
// server/utils/url.ts, Document.getPath and Collection.getPath).
package urls

import (
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"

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
	seen := map[int]bool{}
	var out []int
	for k := range multicharmap {
		n := len([]rune(k))
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] > out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}()

// isJSSpace reports whether r matches \s in a JavaScript regular expression.
func isJSSpace(r rune) bool {
	return unicode.IsSpace(r) || r == 0xFEFF
}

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
	runes := []rune(strings.ToValidUTF8(text, "�"))
	var b strings.Builder
	for i := 0; i < len(runes); i++ {
		matched := false
		for _, n := range multicharLengths {
			if i+n <= len(runes) {
				if v, ok := multicharmap[string(runes[i:i+n])]; ok {
					b.WriteString(v)
					i += n - 1
					matched = true
					break
				}
			}
		}
		if matched {
			continue
		}
		r := runes[i]
		switch {
		case charmap[r] != "":
			b.WriteString(strings.Replace(charmap[r], "-", " ", 1))
		case r == '-':
			b.WriteByte(' ')
		case r < unicode.MaxASCII && (r == '_' || r == '.' || r == '~' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'):
			b.WriteRune(r)
		case isJSSpace(r):
			b.WriteRune(r)
		}
	}
	s := strings.ReplaceAll(b.String(), ".", "")
	s = strings.TrimFunc(s, isJSSpace)
	s = strings.Join(strings.FieldsFunc(s, isJSSpace), "-")
	return strings.ToLower(s)
}

const urlIDChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// NewURLID returns a random 10 character urlId, like generateUrlId.
func NewURLID() string {
	buf := make([]byte, 10)
	_, _ = rand.Read(buf)
	for i, x := range buf {
		buf[i] = urlIDChars[int(x)%len(urlIDChars)]
	}
	return string(buf)
}

// slugURL matches UrlHelper.SLUG_URL_REGEX: an optional slug and a urlId.
var slugURL = regexp.MustCompile(`^(?:[0-9a-zA-Z-_~]*-)?([a-zA-Z0-9]{10,15})$`)

// ParseID tells how a model's findByPk reads id: as a uuid (lowercased), or
// as a "slug-urlId" path segment, returning the urlId. Both are empty when id
// is neither.
func ParseID(id string) (uuidID, urlID string) {
	if len(id) == 36 && uuid.Validate(id) == nil {
		return strings.ToLower(id), ""
	}
	if m := slugURL.FindStringSubmatch(id); m != nil {
		return "", m[1]
	}
	return "", ""
}

func path(prefix, title, urlID string) string {
	slug := ""
	if title != "" {
		slug = Slugify(title)
	}
	if slug == "" {
		slug = "untitled"
	}
	return prefix + slug + "-" + urlID
}

// DocumentPath is Document.getPath: /doc/<slug>-<urlId>.
func DocumentPath(title, urlID string) string { return path("/doc/", title, urlID) }

// CollectionPath is Collection.getPath: /collection/<slug>-<urlId>.
func CollectionPath(name, urlID string) string { return path("/collection/", name, urlID) }
