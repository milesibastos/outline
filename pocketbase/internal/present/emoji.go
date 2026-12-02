package present

import (
	"github.com/pocketbase/pocketbase/core"
)

// Emoji is presentEmoji: a custom emoji with its image's URL and creator.
// url is the image attachment's URL, empty when the attachment is missing.
func Emoji(emoji *core.Record, url string, createdBy *core.Record) map[string]any {
	out := map[string]any{
		"id":          emoji.Id,
		"name":        emoji.GetString("name"),
		"teamId":      emoji.GetString("teamId"),
		"createdById": emoji.GetString("createdById"),
		"createdAt":   Time(emoji.GetDateTime("createdAt")),
		"updatedAt":   Time(emoji.GetDateTime("updatedAt")),
	}
	if url != "" {
		out["url"] = url
	}
	if createdBy != nil {
		out["createdBy"] = User(createdBy)
	}
	return out
}
