package present

import (
	"fmt"
	"math"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// The unfurl presenters of server/presenters/unfurl.ts. Their fields are
// computed by the caller; strings are in English, as date-fns' locales,
// which the Node presenter formats times with, are not ported.

// UnfurlDocument is presentDocument. thumbnailURL and lastActivity are left
// out when empty.
func UnfurlDocument(doc *core.Record, url, summary, thumbnailURL, lastActivity string) map[string]any {
	out := map[string]any{
		"url":     url,
		"type":    "document",
		"id":      doc.Id,
		"title":   displayTitle(doc),
		"summary": summary,
	}
	if thumbnailURL != "" {
		out["thumbnailUrl"] = thumbnailURL
	}
	if lastActivity != "" {
		out["lastActivityByViewer"] = lastActivity
	}
	return out
}

// UnfurlMention is presentMention: email is nil unless the viewer may read
// it.
func UnfurlMention(user *core.Record, email any, lastActive string) map[string]any {
	return map[string]any{
		"type":       "mention",
		"name":       user.GetString("name"),
		"email":      email,
		"avatarUrl":  avatarURL(user.GetString("avatarUrl")),
		"color":      StringToColor(user.Id),
		"lastActive": lastActive,
	}
}

// UnfurlGroup is presentGroup, with the first members' avatars.
func UnfurlGroup(group *core.Record, memberCount int, users []*core.Record) map[string]any {
	members := make([]map[string]any, len(users))
	for i, u := range users {
		members[i] = map[string]any{
			"id":        u.Id,
			"name":      u.GetString("name"),
			"avatarUrl": avatarURL(u.GetString("avatarUrl")),
			"color":     StringToColor(u.Id),
		}
	}
	return map[string]any{
		"type":        "group",
		"name":        group.GetString("name"),
		"description": Nullable(group.GetString("description")),
		"memberCount": memberCount,
		"users":       members,
	}
}

// TimeAgo is date-fns formatDistanceToNowStrict(t, { addSuffix: true }) in
// English, eg "5 minutes ago" or "in 2 days".
func TimeAgo(t, now time.Time) string {
	ms := float64(now.Sub(t).Milliseconds())
	minutes := math.Abs(ms) / float64(time.Minute.Milliseconds())
	var n float64
	var unit string
	switch {
	case minutes < 1:
		n, unit = math.Abs(ms)/1000, "second"
	case minutes < 60:
		n, unit = minutes, "minute"
	case minutes < 24*60:
		n, unit = minutes/60, "hour"
	case minutes < 30*24*60:
		n, unit = minutes/(24*60), "day"
	case minutes < 365*24*60:
		n, unit = minutes/(30*24*60), "month"
	default:
		n, unit = minutes/(365*24*60), "year"
	}
	count := int(math.Round(n))
	if unit == "month" && count == 12 {
		count, unit = 1, "year"
	}
	if count != 1 {
		unit += "s"
	}
	if ms < 0 {
		return fmt.Sprintf("in %d %s", count, unit)
	}
	return fmt.Sprintf("%d %s ago", count, unit)
}

// displayTitle is Document.displayTitle.
func displayTitle(doc *core.Record) string {
	if title := doc.GetString("title"); title != "" {
		return title
	}
	return "Untitled"
}

// The types of the unfurls of plugins (UnfurlResourceType).
const (
	UnfurlTypeURL     = "url"
	UnfurlTypeIssue   = "issue"
	UnfurlTypePR      = "pull"
	UnfurlTypeProject = "project"
)

// UnfurlExternal is presentUnfurl for the unfurls of plugins: issues, pull
// requests and projects are passed on as the plugin made them, and URLs
// (presentURL) keep only their own fields, so that no other metadata is
// exposed.
func UnfurlExternal(u map[string]any) map[string]any {
	switch u["type"] {
	case UnfurlTypeIssue, UnfurlTypePR, UnfurlTypeProject:
		return u
	}
	out := map[string]any{"type": UnfurlTypeURL}
	for _, k := range []string{"url", "title", "description", "color", "thumbnailUrl", "faviconUrl"} {
		if v, ok := u[k]; ok {
			out[k] = v
		}
	}
	return out
}
