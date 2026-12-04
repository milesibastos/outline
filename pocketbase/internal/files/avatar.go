package files

import (
	"regexp"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// Enqueuer schedules background tasks.
type Enqueuer interface {
	Enqueue(app core.App, task string, props any) error
}

// DeleteReplacedAvatar is the deletePreviousAvatar hook of User and Team:
// when an update replaced the avatar previous with current, and previous
// points at an attachment of the team (and of the user userID, unless it is
// empty), it queues DeleteAttachmentTask for it on q.
//
// Unlike Node, an avatar that still shows the same attachment under another
// URL (another letter case, an absolute URL) is not replaced, and an
// attachment of a document is never deleted as an avatar.
func DeleteReplacedAvatar(app core.App, q Enqueuer, teamID, userID, previous, current string) error {
	if previous == current {
		return nil
	}
	id := avatarAttachmentID(previous)
	if id == "" || id == avatarAttachmentID(current) {
		return nil
	}
	where := dbx.HashExp{"id": id, "teamId": teamID, "documentId": ""}
	if userID != "" {
		where["userId"] = userID
	}
	n, err := app.CountRecords("attachments", where)
	if err != nil || n == 0 {
		return err
	}
	return q.Enqueue(app, DeleteAttachmentTask, DeleteAttachmentProps{TeamID: teamID, AttachmentID: id})
}

// avatarAttachment matches the attachment of an avatar URL, by redirect or
// public URL (parseAttachmentIds with includePublic).
var avatarAttachment = regexp.MustCompile(`(?i)(?:/api/attachments\.redirect\?id=|public/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/)([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)

// avatarAttachmentID is the lowercase id of the attachment an avatar URL
// points at, or "" when it points at none.
func avatarAttachmentID(url string) string {
	if m := avatarAttachment.FindStringSubmatch(url); m != nil {
		return strings.ToLower(m[1])
	}
	return ""
}
