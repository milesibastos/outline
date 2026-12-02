package teams

import (
	"database/sql"
	"encoding/json"
	"errors"
	"sort"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// maxGroupSyncScopes, and the length of a claim or scope, are
// AuthenticationProviderSettingsSchema's limits.
const (
	maxGroupSyncScopes = 20
	maxSettingLength   = 255
)

// findProvider returns the authentication provider with the id in the body,
// authorized for the action. A missing provider is an authorization error,
// as authorize() gives for a null model.
func findProvider(r *service.Request, app core.App, b api.Body, action string) (*core.Record, error) {
	id, err := b.UUID("id")
	if err != nil {
		return nil, err
	}
	p, err := app.FindRecordById("authentication_providers", id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, api.AuthorizationError()
	}
	if err != nil {
		return nil, err
	}
	if !r.Actor.CanAuthenticationProvider(action, p) {
		return nil, api.AuthorizationError()
	}
	return p, nil
}

func providerResponse(r *service.Request, p *core.Record) error {
	return api.OK(r.E, map[string]any{
		"data":     present.AuthenticationProvider(p),
		"policies": policy.AuthenticationProviderPolicies(r.Actor, []*core.Record{p}),
	})
}

// providerInfo is authenticationProviders.info.
func (h *handlers) providerInfo(r *service.Request, b api.Body) error {
	p, err := findProvider(r, r.E.App, b, "read")
	if err != nil {
		return err
	}
	return providerResponse(r, p)
}

// providerSettings is AuthenticationProviderSettingsSchema.
type providerSettings struct {
	GroupSyncEnabled *bool   `json:"groupSyncEnabled,omitempty"`
	GroupClaim       *string `json:"groupClaim,omitempty"`

	// GroupSyncScopes is a pointer so that the merge keeps an empty list,
	// which clears the scopes, apart from a missing one.
	GroupSyncScopes *[]string `json:"groupSyncScopes,omitempty"`
}

func readSettings(b api.Body) (*providerSettings, error) {
	s, ok, err := api.Get[providerSettings](b, "settings")
	if err != nil || !ok {
		return nil, err
	}
	if s.GroupClaim != nil && len(*s.GroupClaim) > maxSettingLength {
		return nil, api.ValidationError("settings.groupClaim: Too big: expected string to have <=%d characters", maxSettingLength)
	}
	if s.GroupSyncScopes == nil {
		return &s, nil
	}
	if len(*s.GroupSyncScopes) > maxGroupSyncScopes {
		return nil, api.ValidationError("settings.groupSyncScopes: Too big: expected array to have <=%d items", maxGroupSyncScopes)
	}
	for _, scope := range *s.GroupSyncScopes {
		if len(scope) > maxSettingLength {
			return nil, api.ValidationError("settings.groupSyncScopes: Too big: expected string to have <=%d characters", maxSettingLength)
		}
	}
	return &s, nil
}

// providerUpdate is authenticationProviders.update: it turns a provider on
// or off, and merges its settings.
func (h *handlers) providerUpdate(r *service.Request, b api.Body) error {
	// Both are optional() in the schema, which refuses null.
	for _, key := range []string{"isEnabled", "settings"} {
		if b.IsNull(key) {
			return api.ValidationError("%s: Invalid input", key)
		}
	}
	enabled, enabledSet, err := api.Get[bool](b, "isEnabled")
	if err != nil {
		return err
	}
	settings, err := readSettings(b)
	if err != nil {
		return err
	}
	var p *core.Record
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if p, err = findProvider(r, tx, b, "update"); err != nil {
			return err
		}
		if settings != nil && settings.GroupSyncEnabled != nil && *settings.GroupSyncEnabled && !groupSyncEnabled(p) {
			if !r.Actor.CanTeam("externalGroupSync", h.cfg.CloudHosted) {
				return api.AuthorizationError()
			}

			// No group sync provider is registered (PluginManager.getGroupSyncProvider).
			return api.InvalidRequestError("Group sync is not available for this provider")
		}

		if enabledSet {
			if !enabled {
				if err := checkCanBeDisabled(tx, p); err != nil {
					return err
				}
			}
			p.Set("enabled", enabled)
		}
		if settings != nil {
			merged := map[string]any{}
			_ = p.UnmarshalJSONField("settings", &merged)
			raw, _ := json.Marshal(settings)
			_ = json.Unmarshal(raw, &merged)
			p.Set("settings", merged)
		}
		if !records.Changed(p) {
			return nil
		}
		return tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), p)
	})
	if err != nil {
		return err
	}
	return providerResponse(r, p)
}

func groupSyncEnabled(p *core.Record) bool {
	var s providerSettings
	_ = p.UnmarshalJSONField("settings", &s)
	return s.GroupSyncEnabled != nil && *s.GroupSyncEnabled
}

// checkCanBeDisabled is AuthenticationProvider.checkCanBeDisabled: a
// workspace without email sign-in keeps at least one enabled provider.
func checkCanBeDisabled(tx core.App, p *core.Record) error {
	team, err := tx.FindRecordById("teams", p.GetString("teamId"))
	if err != nil {
		return err
	}
	if auth.EmailSigninEnabled(tx, team) {
		return nil
	}
	others, err := tx.CountRecords("authentication_providers",
		dbx.HashExp{"teamId": p.GetString("teamId"), "enabled": true}, dbx.Not(dbx.HashExp{"id": p.Id}))
	if err != nil {
		return err
	}
	if others == 0 {
		return api.ValidationError("At least one authentication provider is required")
	}
	return nil
}

// providerStartGroupSync is authenticationProviders.startGroupSync. No
// provider has an admin setup flow for group sync here.
func (h *handlers) providerStartGroupSync(r *service.Request, b api.Body) error {
	p, err := findProvider(r, r.E.App, b, "update")
	if err != nil {
		return err
	}
	if !r.Actor.CanTeam("externalGroupSync", h.cfg.CloudHosted) {
		return api.AuthorizationError()
	}
	if !p.GetBool("enabled") || p.GetString("providerId") == "" {
		return api.InvalidRequestError("Authentication provider must be connected first")
	}
	return api.InvalidRequestError("Group sync setup is not available for this provider")
}

// providerDelete is authenticationProviders.delete. A self-hosted
// deployment keeps the provider disabled, as its environment would bring it
// back to the login screen; when cloud hosted it is deleted, so the admin
// can connect another workspace of the provider.
func (h *handlers) providerDelete(r *service.Request, b api.Body) error {
	err := r.E.App.RunInTransaction(func(tx core.App) error {
		p, err := findProvider(r, tx, b, "delete")
		if err != nil {
			return err
		}
		if p.GetBool("enabled") {
			if err := checkCanBeDisabled(tx, p); err != nil {
				return err
			}
			p.Set("enabled", false)
			if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), p); err != nil {
				return err
			}
		}
		if h.cfg.CloudHosted {
			return tx.Delete(p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// providerList is authenticationProviders.list: every sign-in provider the
// deployment offers, with the workspace's record of it when connected,
// enabled ones first.
func (h *handlers) providerList(r *service.Request, _ api.Body) error {
	if !r.Actor.CanTeam("read", h.cfg.CloudHosted) {
		return api.AuthorizationError()
	}
	connected, err := r.E.App.FindAllRecords("authentication_providers", dbx.HashExp{"teamId": r.Actor.TeamID()})
	if err != nil {
		return err
	}
	available, err := auth.SignInProviders(r.E.App)
	if err != nil {
		return err
	}
	data := make([]map[string]any, 0, len(available))
	for _, p := range available {
		item := map[string]any{
			"id":                     p.Name,
			"name":                   p.Name,
			"displayName":            p.DisplayName,
			"isEnabled":              false,
			"isConnected":            false,
			"groupSyncSupported":     false,
			"groupSyncUsesClaim":     false,
			"groupSyncRequiresSetup": false,
		}
		for _, row := range connected {
			if row.GetString("name") == p.Name {
				for k, v := range present.AuthenticationProvider(row) {
					item[k] = v
				}
				break
			}
		}
		data = append(data, item)
	}
	sort.SliceStable(data, func(i, j int) bool {
		return data[i]["isEnabled"] == true && data[j]["isEnabled"] != true
	})
	return api.OK(r.E, map[string]any{"data": data})
}
