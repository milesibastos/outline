package present

import (
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	pbauth "github.com/pocketbase/pocketbase/tools/auth"
	"github.com/pocketbase/pocketbase/tools/types"
)

// GroupUser is presentGroupUser with includeUser: a group_users record with
// its user (nil renders null) and the user who added them (left out when
// nil).
func GroupUser(gu, user, createdBy *core.Record) map[string]any {
	out := map[string]any{
		"id":          gu.GetString("userId") + "-" + gu.GetString("groupId"),
		"userId":      gu.GetString("userId"),
		"groupId":     gu.GetString("groupId"),
		"permission":  gu.GetString("permission"),
		"createdById": gu.GetString("createdById"),
		"createdAt":   Time(gu.GetDateTime("createdAt")),
		"user":        User(user),
	}
	if createdBy != nil {
		out["createdBy"] = User(createdBy)
	}
	return out
}

// externalGroups returns presentExternalGroup for the first external group
// of each group that is synced from an authentication provider, by group id.
func externalGroups(app core.App, ids []any) (map[string]map[string]any, error) {
	var rows []struct {
		ID                       string `db:"id"`
		ExternalID               string `db:"externalId"`
		Name                     string `db:"name"`
		GroupID                  string `db:"groupId"`
		Provider                 string `db:"provider"`
		AuthenticationProviderID string `db:"authenticationProviderId"`
		LastSyncedAt             string `db:"lastSyncedAt"`
		CreatedAt                string `db:"createdAt"`
		UpdatedAt                string `db:"updatedAt"`
	}
	err := app.DB().Select("eg.id", "eg.externalId", "eg.name", "eg.groupId", "ap.name AS provider",
		"eg.authenticationProviderId", "eg.lastSyncedAt", "eg.createdAt", "eg.updatedAt").
		From("external_groups eg").
		LeftJoin("authentication_providers ap", dbx.NewExp("ap.id = eg.authenticationProviderId")).
		Where(dbx.In("eg.groupId", ids...)).
		OrderBy("eg.createdAt", "eg.id").
		All(&rows)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]any{}
	for _, r := range rows {
		if _, ok := out[r.GroupID]; ok {
			continue
		}
		out[r.GroupID] = map[string]any{
			"id":                       r.ID,
			"externalId":               r.ExternalID,
			"name":                     r.Name,
			"groupId":                  r.GroupID,
			"provider":                 Nullable(r.Provider),
			"displayName":              providerDisplayName(r.Provider),
			"authenticationProviderId": r.AuthenticationProviderID,
			"lastSyncedAt":             dateString(r.LastSyncedAt),
			"createdAt":                dateString(r.CreatedAt),
			"updatedAt":                dateString(r.UpdatedAt),
		}
	}
	return out, nil
}

// providerDisplayName is AuthenticationProvider.displayName: the name of the
// registered sign-in provider, or the raw provider name.
func providerDisplayName(name string) any {
	if name == "" {
		return nil
	}
	if p, err := pbauth.NewProviderByName(name); err == nil && p.DisplayName() != "" {
		return p.DisplayName()
	}
	return name
}

// dateString renders a date column read as text like Time.
func dateString(s string) any {
	dt, err := types.ParseDateTime(s)
	if err != nil {
		return nil
	}
	return Time(dt)
}
