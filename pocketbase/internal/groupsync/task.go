package groupsync

import (
	"context"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/userauth"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Task is the name of SyncUserGroupsTask.
const Task = "SyncUserGroupsTask"

// Props are SyncUserGroupsTask's.
type Props struct {
	// UserAuthenticationID is the user_authentications record holding the
	// provider's access token.
	UserAuthenticationID string `json:"userAuthenticationId"`
}

// JobKey queues one sync per authentication at a time, as the task's
// schedule sets the job id.
func (p Props) JobKey() string { return "sync-user-groups:" + p.UserAuthenticationID }

// Enqueuer queues tasks: the app's job queue.
type Enqueuer interface {
	EnqueueWith(app core.App, task string, props any, opts jobs.Options) error
}

// Schedule queues SyncUserGroupsTask for the authentication when group sync
// is turned on for its provider (an authentication_providers record).
func Schedule(app core.App, q Enqueuer, provider *core.Record, authenticationID string) error {
	if !Enabled(provider) {
		return nil
	}
	return q.EnqueueWith(app, Task, Props{UserAuthenticationID: authenticationID}, jobs.Options{})
}

// RegisterTasks registers SyncUserGroupsTask on q. secretKey (SECRET_KEY)
// decrypts the stored access tokens. providers are the group sync providers
// by authentication provider name (PluginManager's GroupSyncProvider hooks).
func RegisterTasks(q *jobs.Queue, secretKey string, providers map[string]Provider) {
	jobs.Define(q, Task, jobs.TaskOptions{MaxAttempts: 3, Priority: jobs.PriorityBackground},
		func(ctx context.Context, app core.App, p Props) error {
			return syncUserGroups(ctx, app, secretKey, providers, p.UserAuthenticationID)
		})
}

// syncUserGroups is SyncUserGroupsTask.perform: it fetches the user's groups
// from the provider of the authentication and syncs them. It does nothing
// when the authentication has no access token, the user is suspended, group
// sync is off for the provider, the provider does not support it, or the
// workspace is not entitled to it. A provider error is returned, so the task
// is retried.
func syncUserGroups(ctx context.Context, app core.App, secretKey string, providers map[string]Provider, authenticationID string) error {
	authentication, err := records.FindByPk(app, "user_authentications", authenticationID, true)
	if authentication == nil || err != nil {
		return err
	}
	accessToken, err := userauth.AccessToken(authentication, secretKey)
	if accessToken == "" || err != nil {
		return err
	}
	provider, err := records.FindByPk(app, "authentication_providers", authentication.GetString("authenticationProviderId"), true)
	if provider == nil || err != nil {
		return err
	}
	syncProvider := providers[provider.GetString("name")]
	if syncProvider == nil || !Enabled(provider) {
		return nil
	}
	user, err := records.FindByPk(app, "users", authentication.GetString("userId"), false)
	if user == nil || err != nil || !user.GetDateTime("suspendedAt").IsZero() {
		return err
	}
	team, err := records.FindByPk(app, "teams", user.GetString("teamId"), false)
	if team == nil || err != nil {
		return err
	}
	if !policy.NewActor(user, team).Entitled(policy.FeatureGroupSync) {
		return nil
	}

	var settings map[string]any
	_ = provider.UnmarshalJSONField("settings", &settings)
	groups, err := syncProvider.FetchUserGroups(ctx, accessToken, settings)
	if err != nil {
		return err
	}
	return app.RunInTransaction(func(tx core.App) error {
		_, err := Sync(ctx, tx, user, team, provider, groups)
		return err
	})
}
