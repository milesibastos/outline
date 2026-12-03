// Package groupsync syncs a user's group memberships from the
// authentication provider they sign in with: SyncUserGroupsTask
// (server/queues/tasks/SyncUserGroupsTask.ts), the groupsSyncer command
// (server/commands/groupsSyncer.ts) and the GroupSyncProvider interface
// plugins implement (server/utils/GroupSyncProvider.ts).
//
// No sign-in provider of this repository implements group sync, so the
// task only runs for providers given to RegisterTasks, and only for
// workspaces entitled to the groupSync plan feature.
package groupsync

import (
	"context"

	"github.com/pocketbase/pocketbase/core"
)

// ExternalGroup is a group reported by an external authentication provider
// (ExternalGroupData).
type ExternalGroup struct {
	// ID identifies the group in the provider's system.
	ID string
	// Name is the group's display name.
	Name string
	// Description is nil when the provider does not report descriptions,
	// which leaves the internal value untouched; an empty string clears it.
	Description *string
}

// Provider is implemented by the authentication provider plugins that
// support group sync (GroupSyncProvider).
type Provider interface {
	// UseGroupClaim tells whether the provider needs a configurable group
	// claim path.
	UseGroupClaim() bool

	// FetchUserGroups returns the groups the user is a member of, with the
	// user's OAuth access token and the provider's settings
	// (AuthenticationProvider.settings).
	FetchUserGroups(ctx context.Context, accessToken string, settings map[string]any) ([]ExternalGroup, error)
}

// Enabled tells whether group sync is turned on in the settings of an
// authentication_providers record.
func Enabled(provider *core.Record) bool {
	var s struct {
		GroupSyncEnabled bool `json:"groupSyncEnabled"`
	}
	_ = provider.UnmarshalJSONField("settings", &s)
	return s.GroupSyncEnabled
}
