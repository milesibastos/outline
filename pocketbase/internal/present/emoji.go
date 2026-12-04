package present

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// Emoji is presentEmoji: a custom emoji with its image's URL (Attachment.url,
// files.AttachmentURL) and creator. url is left out when empty.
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
