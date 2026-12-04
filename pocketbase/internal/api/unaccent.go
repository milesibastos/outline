package api

import (
	"database/sql/driver"
	_ "embed"
	"strconv"
	"strings"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/dbx"
	"modernc.org/sqlite"
)

// Unaccent lowercases s and removes its accents, as unaccent(LOWER(s))
// does in Postgres: each character with a rule in Postgres' unaccent.rules
// is replaced by its rule's text, or removed when the rule has none, and
// other characters are kept. Like Postgres, it does not normalize s, and it
// applies each rule once, so its output may hold capitals (ʀ becomes R).
func Unaccent(s string) string {
	s = strings.ToLower(s)
	if isASCII(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if to, ok := unaccentRules[r]; ok {
			b.WriteString(to)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// UnaccentContains is unaccent(LOWER(column)) like
// unaccent(LOWER(QueryHelper.likeContains(query))): the column contains
// query, ignoring case and accents. Both sides are folded by Unaccent, so
// it compares with instr rather than LIKE: instr needs no escaping, and
// SQLite's LIKE fails on patterns longer than 50,000 bytes. Each call binds
// its text under its own parameter name, so several of them can be
// combined in one query.
func UnaccentContains(column, query string) dbx.Expression {
	param := "unaccentContains" + strconv.FormatUint(likeParams.Add(1), 10)
	return dbx.NewExp("instr("+unaccentLower+"([["+column+"]]), {:"+param+"}) > 0",
		dbx.Params{param: Unaccent(query)})
}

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

// unaccentRulesFile is PostgreSQL 16's contrib/unaccent/unaccent.rules,
// unchanged: one character per line, then the text it becomes, if any.
// Every source is a single non-ASCII character.
//
//go:embed unaccent.rules
var unaccentRulesFile string

// unaccentRules are the rules of unaccentRulesFile by character. As
// Postgres does, a target is the first word after the source, so leading
// spaces are dropped (" 1/4" is "1/4").
var unaccentRules = func() map[rune]string {
	rules := map[rune]string{}
	for _, line := range strings.Split(unaccentRulesFile, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		r, size := utf8.DecodeRuneInString(fields[0])
		if size != len(fields[0]) {
			panic("unaccent.rules: source is not one character: " + line)
		}
		to := ""
		if len(fields) > 1 {
			to = fields[1]
		}
		rules[r] = to
	}
	return rules
}()

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
