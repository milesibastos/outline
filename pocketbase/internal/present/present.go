// Package present renders records in the shapes of the Node server's
// presenters (server/presenters), so the web app reads Go responses
// unchanged.
package present

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"math"
	"math/big"
	"strconv"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Time renders a date as JSON.stringify renders a Date (ISO 8601 in UTC
// with milliseconds), or null when it is not set.
func Time(dt types.DateTime) any {
	if dt.IsZero() {
		return nil
	}
	return dt.Time().UTC().Format("2006-01-02T15:04:05.000Z")
}

// Nullable renders an empty string, which is how PocketBase stores a NULL
// text column, as null.
func Nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// JSON returns a JSON field's value, or null when it is empty.
func JSON(rec *core.Record, field string) any {
	if records.IsNull(rec, field) {
		return nil
	}
	return json.RawMessage(rec.GetString(field))
}

// palette is shared/utils/color.ts's palette: the brand colors, then the
// same colors darkened by 20%.
var palette = []string{
	"#FF5C80", "#3633FF", "#9E5CF7", "#FF4DFA", "#2930FF", "#3ad984", "#F5BE31",
	"#f50036", "#0300cc", "#670be2", "#e600e0", "#0006c2", "#1c9152", "#b78609",
}

// StringToColor is stringToColor: a palette color picked by the md5 of
// input, read the way JavaScript's parseInt reads it (rounded to a double).
func StringToColor(input string) string {
	sum := md5.Sum([]byte(input))
	n, _ := new(big.Int).SetString(hex.EncodeToString(sum[:]), 16)
	f, _ := new(big.Float).SetInt(n).Float64()
	return palette[int(math.Mod(f, float64(len(palette))))]
}

// User is presentUser without details. A nil user renders as null.
func User(u *core.Record) map[string]any {
	if u == nil {
		return nil
	}
	return map[string]any{
		"id":           u.Id,
		"name":         u.GetString("name"),
		"avatarUrl":    avatarURL(u.GetString("avatarUrl")),
		"color":        StringToColor(u.Id),
		"role":         u.GetString("role"),
		"isSuspended":  !u.GetDateTime("suspendedAt").IsZero(),
		"createdAt":    Time(u.GetDateTime("createdAt")),
		"updatedAt":    Time(u.GetDateTime("updatedAt")),
		"deletedAt":    Time(u.GetDateTime("deletedAt")),
		"lastActiveAt": Time(u.GetDateTime("lastActiveAt")),
		"timezone":     Nullable(u.GetString("timezone")),
	}
}

// avatarURL drops the generated avatars of an old service, as User.avatarUrl.
func avatarURL(url string) any {
	if url == "" || strings.HasPrefix(url, "https://tiley.herokuapp.com") {
		return nil
	}
	return url
}

// Membership is presentMembership, for a user_permissions record.
func Membership(m *core.Record) map[string]any {
	return map[string]any{
		"id":           m.Id,
		"userId":       m.GetString("userId"),
		"documentId":   Nullable(m.GetString("documentId")),
		"collectionId": Nullable(m.GetString("outlineCollectionId")),
		"permission":   m.GetString("permission"),
		"createdById":  m.GetString("createdById"),
		"sourceId":     Nullable(m.GetString("sourceId")),
		"index":        Nullable(m.GetString("index")),
	}
}

// GroupMembership is presentGroupMembership, for a group_permissions record.
func GroupMembership(m *core.Record) map[string]any {
	return map[string]any{
		"id":           m.Id,
		"groupId":      m.GetString("groupId"),
		"documentId":   Nullable(m.GetString("documentId")),
		"collectionId": Nullable(m.GetString("outlineCollectionId")),
		"permission":   m.GetString("permission"),
		"sourceId":     Nullable(m.GetString("sourceId")),
	}
}

// Groups is presentGroup for each group. Member counts (Group.memberCount:
// members who are not suspended) and external groups are read in one query
// each.
func Groups(app core.App, groups []*core.Record) ([]any, error) {
	out := make([]any, len(groups))
	if len(groups) == 0 {
		return out, nil
	}
	ids := make([]any, len(groups))
	for i, g := range groups {
		ids[i] = g.Id
	}
	var rows []struct {
		GroupID string `db:"groupId"`
		Count   int    `db:"count"`
	}
	err := app.DB().Select("gu.groupId", "count(*) AS count").From("group_users gu").
		InnerJoin("users u", dbx.NewExp("u.id = gu.userId AND u.suspendedAt = '' AND u.deletedAt = ''")).
		Where(dbx.In("gu.groupId", ids...)).GroupBy("gu.groupId").All(&rows)
	if err != nil {
		return nil, err
	}
	external, err := externalGroups(app, ids)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(rows))
	for _, r := range rows {
		counts[r.GroupID] = r.Count
	}
	for i, g := range groups {
		m := map[string]any{
			"id":              g.Id,
			"name":            g.GetString("name"),
			"description":     Nullable(g.GetString("description")),
			"icon":            Nullable(g.GetString("icon")),
			"color":           Nullable(g.GetString("color")),
			"externalId":      Nullable(g.GetString("externalId")),
			"memberCount":     counts[g.Id],
			"disableMentions": g.GetBool("disableMentions"),
			"createdAt":       Time(g.GetDateTime("createdAt")),
			"updatedAt":       Time(g.GetDateTime("updatedAt")),
		}
		if eg, ok := external[g.Id]; ok {
			m["externalGroup"] = eg
		}
		out[i] = m
	}
	return out, nil
}

// APIVersion reads the x-api-version header the web app sends ("4"). The
// presenters return ProseMirror data from version 3 on, and markdown text
// before it (API clients that send no header).
func APIVersion(header string) int {
	v, _ := strconv.Atoi(header)
	return v
}
