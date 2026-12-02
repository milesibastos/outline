// Package natural sorts names like the web app's naturalSort and
// Intl.Collator with numeric and base sensitivity.
package natural

import (
	"strings"
	"unicode"
)

// Compare orders names like Intl.Collator with numeric and base
// sensitivity: case-insensitive, with digit runs compared as numbers. Empty
// names sort last.
func Compare(a, b string) int {
	if a == "" || b == "" {
		return boolInt(a == "") - boolInt(b == "")
	}
	x, y := []rune(strings.ToLower(a)), []rune(strings.ToLower(b))
	for len(x) > 0 && len(y) > 0 {
		if unicode.IsDigit(x[0]) && unicode.IsDigit(y[0]) {
			i, j := digitRun(x), digitRun(y)
			nx, ny := strings.TrimLeft(string(x[:i]), "0"), strings.TrimLeft(string(y[:j]), "0")
			if len(nx) != len(ny) {
				return len(nx) - len(ny)
			}
			if c := strings.Compare(nx, ny); c != 0 {
				return c
			}
			x, y = x[i:], y[j:]
			continue
		}
		if x[0] != y[0] {
			return int(x[0]) - int(y[0])
		}
		x, y = x[1:], y[1:]
	}
	return len(x) - len(y)
}

func digitRun(r []rune) int {
	i := 0
	for i < len(r) && unicode.IsDigit(r[i]) {
		i++
	}
	return i
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
