package present

import (
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// Emoji is presentEmoji: a custom emoji with its image's URL and creator.
func Emoji(emoji, attachment, createdBy *core.Record) map[string]any {
	out := map[string]any{
		"id":          emoji.Id,
		"name":        emoji.GetString("name"),
		"teamId":      emoji.GetString("teamId"),
		"createdById": emoji.GetString("createdById"),
		"createdAt":   Time(emoji.GetDateTime("createdAt")),
		"updatedAt":   Time(emoji.GetDateTime("updatedAt")),
	}
	if attachment != nil {
		out["url"] = AttachmentURL(attachment)
	}
	if createdBy != nil {
		out["createdBy"] = User(createdBy)
	}
	return out
}

// AttachmentURL is Attachment.url: the redirect for a private attachment,
// which signs a download for the session, and the file's own URL for a
// public one.
func AttachmentURL(a *core.Record) string {
	switch a.GetString("acl") {
	case "public-read", "public-read-write":
		return files.URLForKey(a.GetString("key"))
	}
	return "/api/attachments.redirect?id=" + a.Id
}
