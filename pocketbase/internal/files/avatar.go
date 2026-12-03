package files

import (
	"regexp"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
)

// Enqueuer schedules background tasks.
type Enqueuer interface {
	Enqueue(app core.App, task string, props any) error
}

// DeleteReplacedAvatar is the deletePreviousAvatar hook of User and Team:
// when an update replaced the avatar previous with current, and previous
// points at an attachment of the team (and of the user userID, unless it is
// empty), it queues DeleteAttachmentTask for it on q.
func DeleteReplacedAvatar(app core.App, q Enqueuer, teamID, userID, previous, current string) error {
	if previous == current {
		return nil
	}
	m := avatarAttachment.FindStringSubmatch(previous)
	if m == nil {
		return nil
	}
	id := strings.ToLower(m[1])
	where := dbx.HashExp{"id": id, "teamId": teamID}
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
