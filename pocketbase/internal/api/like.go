package api

import (
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/pocketbase/dbx"
)

// LikeContains is a column iLike QueryHelper.likeContains(query): the
// column contains query, ignoring ASCII case as SQLite's LIKE does.
func LikeContains(column, query string) dbx.Expression {
	return likeContains("[["+column+"]]", query)
}

// likeContains is target LIKE '%query%', with query's wildcards escaped.
// dbx.Like escapes with backslashes but names no escape character, which
// SQLite's LIKE needs, so "_" and "%" would never match literally. Each
// call binds its pattern under its own parameter name, so several of them
// can be combined in one query.
func likeContains(target, query string) dbx.Expression {
	param := "likeContains" + strconv.FormatUint(likeParams.Add(1), 10)
	return dbx.NewExp(target+" LIKE {:"+param+"} ESCAPE '\\'",
		dbx.Params{param: "%" + likeEscaper.Replace(query) + "%"})
}

// likeEscaper escapes LIKE's wildcards for ESCAPE '\'.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// likeParams numbers the parameters of likeContains, as dbx merges the
// parameters of a query's expressions into one map by name.
var likeParams atomic.Uint64
