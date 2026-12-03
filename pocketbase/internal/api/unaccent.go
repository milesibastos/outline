package api

import (
	"database/sql/driver"
	"strconv"
	"strings"
	"unicode"

	"github.com/pocketbase/dbx"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
	"modernc.org/sqlite"
)

// unaccentLower is the SQLite function of UnaccentContains: Postgres'
// unaccent(LOWER(text)), which SQLite lacks, as its lower() folds ASCII
// only and it has no unaccent.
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
var unaccentLetters = strings.NewReplacer(
	"ß", "ss", "æ", "ae", "œ", "oe", "ø", "o", "ł", "l", "đ", "d", "ð", "d", "þ", "th", "ı", "i", "ŧ", "t", "ħ", "h",
)

// Unaccent lowercases s and removes its accents, as unaccent(LOWER(s))
// does in Postgres.
func Unaccent(s string) string {
	s = strings.ToLower(s)
	if out, _, err := transform.String(transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC), s); err == nil {
		s = out
	}
	return unaccentLetters.Replace(s)
}

// UnaccentContains is unaccent(LOWER(column)) like
// unaccent(LOWER(QueryHelper.likeContains(query))): the column contains
// query, ignoring case and accents.
func UnaccentContains(column, query string) dbx.Expression {
	param := "unaccentContains" + strconv.FormatUint(likeParams.Add(1), 10)
	return dbx.NewExp(unaccentLower+"([["+column+"]]) LIKE {:"+param+"} ESCAPE '\\'",
		dbx.Params{param: "%" + likeEscaper.Replace(Unaccent(query)) + "%"})
}
