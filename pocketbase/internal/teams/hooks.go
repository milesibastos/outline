package teams

import (
	"slices"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// maxPreviousSubdomains is how many old subdomains a workspace keeps.
const maxPreviousSubdomains = 3

// bindHooks binds the Team model's update hooks.
func bindHooks(app core.App, deps service.Deps) {
	app.OnRecordUpdate("teams").BindFunc(func(e *core.RecordEvent) error {
		orig := e.Record.Original()
		savePreviousSubdomain(e.Record, orig.GetString("subdomain"))
		if err := e.Next(); err != nil {
			return err
		}
		return files.DeleteReplacedAvatar(e.App, deps.Jobs, e.Record.Id, "", orig.GetString("avatarUrl"), e.Record.GetString("avatarUrl"))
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
