package files

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// This file ports the content-disposition package, which the Node server
// uses for every Content-Disposition header it writes.

var (
	// latin1Text is TEXT_REGEXP: a name that fits a quoted ISO-8859-1
	// string.
	latin1Text = regexp.MustCompile(`^[\x20-\x7e\x{80}-\x{ff}]+$`)

	// hexEscape is HEX_ESCAPE_REGEXP: a name that looks percent-encoded
	// gets the extended parameter, so clients do not decode it.
	hexEscape = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)
)

// ContentDisposition is contentDisposition(fileName, { type: kind }): the
// header value with the file's base name quoted, and the name in UTF-8 as
// filename* when it is not plain ISO-8859-1. An empty name gives kind
// alone.
func ContentDisposition(kind, fileName string) string {
	if fileName == "" {
		return kind
	}
	name := path.Base(fileName)
	quotable := latin1Text.MatchString(name)
	fallback, hasFallback := latin1Fallback(name)

	var b strings.Builder
	b.WriteString(kind)
	if quotable || hasFallback {
		if hasFallback {
			b.WriteString("; filename=" + quote(fallback))
		} else {
			b.WriteString("; filename=" + quote(latin1Bytes(name)))
		}
	}
	if hasFallback || !quotable || hexEscape.MatchString(name) {
		b.WriteString("; filename*=UTF-8''" + encodeAttr(name))
	}
	return b.String()
}

// latin1Fallback is getlatin1: the name with every UTF-16 code unit
// outside printable ISO-8859-1 replaced by "?", as ISO-8859-1 bytes, and
// whether any was replaced.
func latin1Fallback(name string) (string, bool) {
	var b strings.Builder
	replaced := false
	for _, r := range name {
		switch {
		case r >= 0x20 && r <= 0x7e, r >= 0xa0 && r <= 0xff:
			b.WriteByte(byte(r))
		case r > 0xffff:
			// A surrogate pair in JavaScript's strings.
			b.WriteString("??")
			replaced = true
		default:
			b.WriteByte('?')
			replaced = true
		}
	}
	return b.String(), replaced
}

// latin1Bytes writes a name that is all ISO-8859-1 as ISO-8859-1 bytes,
// which is how Node sends a header string.
func latin1Bytes(name string) string {
	var b strings.Builder
	for _, r := range name {
		b.WriteByte(byte(r))
	}
	return b.String()
}

// quote is qstring: a quoted string with quotes and backslashes escaped.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// encodeAttr is ustring's encoding: every byte that is not an RFC 5987
// attr-char, percent-encoded.
func encodeAttr(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
