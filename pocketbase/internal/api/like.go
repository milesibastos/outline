package api

import (
	"strings"

	"github.com/pocketbase/dbx"
)

// likeEscaper escapes LIKE's wildcards for ESCAPE '\'.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// LikeContains is a column iLike QueryHelper.likeContains(query): the
// column contains query, ignoring ASCII case as SQLite's LIKE does.
// dbx.Like escapes with backslashes but names no escape character, which
// SQLite's LIKE needs, so "_" and "%" would never match literally.
func LikeContains(column, query string) dbx.Expression {
	return dbx.NewExp("[["+column+"]] LIKE {:likeContains} ESCAPE '\\'",
		dbx.Params{"likeContains": "%" + likeEscaper.Replace(query) + "%"})
}
