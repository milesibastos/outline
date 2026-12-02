package repo

import "strings"

// likeEscaper escapes LIKE's wildcards for ESCAPE '\'.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// LikeContains is QueryHelper.likeContains: a LIKE pattern, for ESCAPE '\',
// that matches s anywhere.
func LikeContains(s string) string {
	return "%" + likeEscaper.Replace(s) + "%"
}
