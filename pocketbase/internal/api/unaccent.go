package api

import (
	"database/sql/driver"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/pocketbase/dbx"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
	"modernc.org/sqlite"
)

// unaccentLower is the SQLite function of UnaccentContains: Postgres'
// unaccent(LOWER(text)), which SQLite lacks, as its lower() folds ASCII
// only and it has no unaccent. It is registered with PocketBase's default
// driver (modernc.org/sqlite) for every connection, so it exists only
// inside this binary and must never be used in stored schema (indexes,
// views or triggers).
const unaccentLower = "unaccent_lower"

func init() {
	sqlite.MustRegisterDeterministicScalarFunction(unaccentLower, 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		switch v := args[0].(type) {
		case string:
			return Unaccent(v), nil
		case []byte:
			return Unaccent(string(v)), nil
		default:
			return v, nil
		}
	})
}

// unaccentLetters are the letters of Postgres' unaccent rules that do not
// decompose into a base letter and marks.
const unaccentLetters = "ßæœøłđðþıŧħ"

var unaccentReplacer = strings.NewReplacer(
	"ß", "ss", "æ", "ae", "œ", "oe", "ø", "o", "ł", "l", "đ", "d", "ð", "d", "þ", "th", "ı", "i", "ŧ", "t", "ħ", "h",
)

// stripMarks removes the combining marks of decomposed text. A chain is
// not safe for concurrent use and is costly to build for each row, so they
// are pooled.
var stripMarks = sync.Pool{New: func() any {
	return transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
}}

// Unaccent lowercases s and removes its accents, as unaccent(LOWER(s))
// does in Postgres.
func Unaccent(s string) string {
	if isASCII(s) {
		return strings.ToLower(s)
	}
	s = strings.ToLower(s)
	t := stripMarks.Get().(transform.Transformer)
	if out, _, err := transform.String(t, s); err == nil {
		s = out
	}
	stripMarks.Put(t)
	if strings.ContainsAny(s, unaccentLetters) {
		s = unaccentReplacer.Replace(s)
	}
	return s
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// UnaccentContains is unaccent(LOWER(column)) like
// unaccent(LOWER(QueryHelper.likeContains(query))): the column contains
// query, ignoring case and accents.
func UnaccentContains(column, query string) dbx.Expression {
	return likeContains(unaccentLower+"([["+column+"]])", Unaccent(query))
}
