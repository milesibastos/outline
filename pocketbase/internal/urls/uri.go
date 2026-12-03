package urls

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// IsJSSpace reports whether r matches \s in a JavaScript regular
// expression, which includes U+FEFF but not U+0085 as unicode.IsSpace does.
func IsJSSpace(r rune) bool {
	return r == 0xFEFF || (r != 0x85 && unicode.IsSpace(r))
}

// decodeURIReserved are the characters whose escapes DecodeURI keeps.
const decodeURIReserved = ";/?:@&=+$,#"

var errURIMalformed = errors.New("URI malformed")

// DecodeURI is JavaScript's decodeURI: escapes of UTF-8 are decoded, apart
// from those of reserved characters. A malformed escape is an error.
func DecodeURI(s string) (string, error) {
	if !strings.Contains(s, "%") {
		return s, nil
	}
	// escaped reads the byte escaped at s[at:at+3].
	escaped := func(at int) (byte, bool) {
		if at+3 > len(s) || s[at] != '%' {
			return 0, false
		}
		hi, ok1 := unhex(s[at+1])
		lo, ok2 := unhex(s[at+2])
		return hi<<4 | lo, ok1 && ok2
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '%' {
			b.WriteByte(s[i])
			i++
			continue
		}
		first, ok := escaped(i)
		if !ok {
			return "", errURIMalformed
		}
		if first < utf8.RuneSelf {
			if strings.IndexByte(decodeURIReserved, first) >= 0 {
				b.WriteString(s[i : i+3])
			} else {
				b.WriteByte(first)
			}
			i += 3
			continue
		}
		var n int
		switch {
		case first&0xe0 == 0xc0:
			n = 2
		case first&0xf0 == 0xe0:
			n = 3
		case first&0xf8 == 0xf0:
			n = 4
		default:
			return "", errURIMalformed
		}
		buf := []byte{first}
		for k := 1; k < n; k++ {
			next, ok := escaped(i + 3*k)
			if !ok {
				return "", errURIMalformed
			}
			buf = append(buf, next)
		}
		if !utf8.Valid(buf) {
			return "", errURIMalformed
		}
		b.Write(buf)
		i += 3 * n
	}
	return b.String(), nil
}

func unhex(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}
