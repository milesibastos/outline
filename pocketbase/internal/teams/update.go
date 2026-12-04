package teams

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// maxDomains is TeamValidation.maxDomains, the allowed domains a workspace
// keeps when cloud hosted.
const maxDomains = 10

// teamFields are the team settings teams.update takes as they are, by the
// kind of value: strings (null clears the optional ones), and booleans.
var (
	strs     = []string{"name", "description", "avatarUrl", "guidanceMCP", "defaultUserRole"}
	booleans = []string{
		"sharing", "guestSignin", "passkeysEnabled", "documentEmbeds",
		"memberCollectionCreate", "memberTeamCreate", "inviteRequired",
	}
)

// update is teams.update (and team.update): handleTeamUpdate with
// teamUpdater.
func (h *handlers) update(r *service.Request, b api.Body) error {
	if err := validateUpdate(b); err != nil {
		return err
	}
	if !r.Actor.CanTeam("update", h.cfg.CloudHosted) {
		return api.AuthorizationError()
	}
	var team *core.Record
	var domains []string
	err := r.E.App.RunInTransaction(func(tx core.App) error {
		var err error
		if team, err = tx.FindRecordById("teams", r.Actor.TeamID()); err != nil {
			return err
		}
		if domains, err = h.updateTeam(r, tx, team, b); err != nil {
			return err
		}
		if !records.Changed(team) {
			return nil
		}
		return tx.WithContext(r.Audited(reqctx.EventOptions{})).Save(team)
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"data":     auth.PresentTeam(r.E, h.cfg, team, domains),
		"policies": []policy.Policy{policy.TeamPolicy(policy.NewActor(r.Actor.User, team), h.cfg.CloudHosted)},
	})
}

// updateTeam is teamUpdater: it applies the body to team, without saving
// it, and saves the allowed domains. It returns the workspace's domains.
func (h *handlers) updateTeam(r *service.Request, tx core.App, team *core.Record, b api.Body) ([]string, error) {
	// team.fill(attributes)
	for _, key := range strs {
		if b.Has(key) {
			v, _ := b.String(key)
			team.Set(key, v)
		}
	}
	for _, key := range booleans {
		if b.Has(key) {
			v, _ := b.Bool(key, false)
			team.Set(key, v)
		}
	}
	if b.Has("defaultCollectionId") {
		id, _ := b.OptionalUUID("defaultCollectionId")
		team.Set("defaultCollectionId", id)
	}

	if team.Original().GetBool("guestSignin") && !team.GetBool("guestSignin") {
		n, err := tx.CountRecords("authentication_providers", dbx.HashExp{"teamId": team.Id, "enabled": true})
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, api.ValidationError("At least one authentication provider is required")
		}
	}

	if id := team.GetString("defaultCollectionId"); id != "" && b.Set("defaultCollectionId") {
		n, err := tx.CountRecords("collections", dbx.HashExp{"id": id, "teamId": team.Id, "ownerId": "", "deletedAt": ""})
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, api.ValidationError("Default collection not found")
		}
	}

	if b.Has("subdomain") && h.cfg.CloudHosted {
		subdomain, _ := b.String("subdomain")
		if subdomain != "" && subdomain != team.GetString("subdomain") {
			n, err := tx.CountRecords("teams", dbx.HashExp{"subdomain": subdomain})
			if err != nil {
				return nil, err
			}
			if n > 0 {
				return nil, api.ValidationError("Subdomain is already in use")
			}
		}
		team.Set("subdomain", subdomain)
	}

	if err := h.validateTeam(team); err != nil {
		return nil, err
	}

	domains, err := h.updateDomains(r, tx, team, b)
	if err != nil {
		return nil, err
	}

	if b.Set("preferences") {
		if err := h.updatePreferences(r, team, b); err != nil {
			return nil, err
		}
	}
	return domains, nil
}

// updateDomains keeps the allowed domains that are still listed, adds the
// new ones and deletes the others. Without allowedDomains in the body it
// returns the workspace's domains unchanged.
func (h *handlers) updateDomains(r *service.Request, tx core.App, team *core.Record, b api.Body) ([]string, error) {
	if !b.Set("allowedDomains") {
		return auth.AllowedDomains(tx, team.Id)
	}
	var existing []*core.Record
	err := tx.RecordQuery("team_domains").Where(dbx.HashExp{"teamId": team.Id}).
		OrderBy("createdAt ASC", "id ASC").All(&existing)
	if err != nil {
		return nil, err
	}

	requested, _, _ := api.Get[[]string](b, "allowedDomains")
	allowed := []string{}
	for _, name := range requested {
		// TeamDomain.cleanupDomain
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" && !slices.Contains(allowed, name) {
			allowed = append(allowed, name)
		}
	}

	kept := []string{}
	for _, d := range existing {
		if slices.Contains(allowed, d.GetString("name")) {
			kept = append(kept, d.GetString("name"))
			continue
		}
		if err := tx.WithContext(r.Audited(reqctx.EventOptions{})).Delete(d); err != nil {
			return nil, err
		}
	}

	for _, name := range allowed {
		if slices.Contains(kept, name) {
			continue
		}
		if err := validateDomain(name); err != nil {
			return nil, err
		}
		if h.cfg.CloudHosted && len(kept) >= maxDomains {
			return nil, api.ValidationError("You have reached the limit of %d domains", maxDomains)
		}
		d, err := records.NewIn(tx, "team_domains")
		if err != nil {
			return nil, err
		}
		d.Load(map[string]any{"teamId": team.Id, "name": name, "createdById": r.Actor.ID()})
		if err := tx.WithContext(r.Audited(reqctx.EventOptions{})).Save(d); err != nil {
			return nil, err
		}
		kept = append(kept, name)
	}
	return kept, nil
}

// updatePreferences sets each preference in the body that differs from the
// team's, keeping preferences it does not recognize.
func (h *handlers) updatePreferences(r *service.Request, team *core.Record, b api.Body) error {
	var prefs map[string]any
	_ = json.Unmarshal(b["preferences"], &prefs)

	stored := map[string]any{}
	_ = team.UnmarshalJSONField("preferences", &stored)
	changed := false
	for _, key := range policy.TeamPreferences {
		v, ok := prefs[key]
		if !ok || samePreference(v, policy.TeamPreference(team, key)) {
			continue
		}

		// Removing the default stays possible after losing the entitlement.
		if key == "defaultShareExpiryDays" && v != float64(0) &&
			!r.Actor.CanTeam("setDefaultShareExpiry", h.cfg.CloudHosted) {
			return api.AuthorizationError()
		}
		stored[key] = v
		changed = true
	}
	if changed {
		team.Set("preferences", stored)
	}
	return nil
}

// samePreference is isEqual between a sent preference, decoded from JSON,
// and the team's.
func samePreference(sent, current any) bool {
	var have any
	enc, _ := json.Marshal(current)
	_ = json.Unmarshal(enc, &have)
	return reflect.DeepEqual(sent, have)
}
