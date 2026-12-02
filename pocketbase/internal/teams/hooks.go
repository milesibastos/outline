package teams

import (
	"regexp"
	"slices"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// maxPreviousSubdomains is how many old subdomains a workspace keeps.
const maxPreviousSubdomains = 3

// avatarAttachment matches the attachment of an avatar URL, by redirect or
// public URL (parseAttachmentIds with includePublic).
var avatarAttachment = regexp.MustCompile(`(?i)(?:/api/attachments\.redirect\?id=|public/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/)([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)

// bindHooks binds the Team model's update hooks.
func bindHooks(app core.App, deps service.Deps) {
	app.OnRecordUpdate("teams").BindFunc(func(e *core.RecordEvent) error {
		orig := e.Record.Original()
		savePreviousSubdomain(e.Record, orig.GetString("subdomain"))
		previousAvatar := orig.GetString("avatarUrl")
		if err := e.Next(); err != nil {
			return err
		}
		if previousAvatar == "" || previousAvatar == e.Record.GetString("avatarUrl") {
			return nil
		}
		return deletePreviousAvatar(e.App, deps, e.Record.Id, previousAvatar)
	})
}

// savePreviousSubdomain is Team.savePreviousSubdomain: a workspace keeps
// its last three subdomains, so links to them still find it.
func savePreviousSubdomain(team *core.Record, previous string) {
	if previous == "" || previous == team.GetString("subdomain") {
		return
	}
	subdomains := team.GetStringSlice("previousSubdomains")
	if slices.Contains(subdomains, previous) {
		return
	}
	subdomains = append(subdomains, previous)
	team.Set("previousSubdomains", subdomains[max(0, len(subdomains)-maxPreviousSubdomains):])
}

// deletePreviousAvatar is Team.deletePreviousAvatar: a replaced avatar that
// was an attachment of the workspace is deleted.
func deletePreviousAvatar(app core.App, deps service.Deps, teamID, avatarURL string) error {
	m := avatarAttachment.FindStringSubmatch(avatarURL)
	if m == nil {
		return nil
	}
	id := strings.ToLower(m[1])
	n, err := app.CountRecords("attachments", dbx.HashExp{"id": id, "teamId": teamID})
	if err != nil || n == 0 {
		return err
	}
	return deps.Jobs.Enqueue(app, files.DeleteAttachmentTask, files.DeleteAttachmentProps{TeamID: teamID, AttachmentID: id})
}
