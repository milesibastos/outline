package groupsync

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/records"
)

// maxDescriptionLength is GroupValidation.maxDescriptionLength.
const maxDescriptionLength = 2000

// Result counts what a sync changed (GroupSyncResult).
type Result struct {
	GroupsCreated      int
	MembershipsAdded   int
	MembershipsRemoved int
}

// Sync is groupsSyncer: it records the groups the provider reported for the
// user in external_groups, creates an internal group for each one that has
// none yet, keeps the linked groups' names and descriptions in step, adds
// the user to them, and removes the user from the provider's synced groups
// they are no longer in. Call it in a transaction.
//
// Created groups and membership changes are recorded as groups.create,
// groups.add_user and groups.remove_user events by the user, as
// Group.createWithCtx, GroupUser.findOrCreateWithCtx and destroyWithCtx do.
func Sync(ctx context.Context, tx core.App, user, team, provider *core.Record, groups []ExternalGroup) (Result, error) {
	var result Result
	ctx = reqctx.WithActor(ctx, reqctx.Actor{UserID: user.Id, TeamID: team.Id})
	audited := func(name string) context.Context { return reqctx.WithEvent(ctx, reqctx.EventOptions{Name: name}) }
	isGuest := user.GetString("role") == policy.RoleGuest
	now := types.NowDateTime()

	reported := make([]any, 0, len(groups))
	for _, eg := range groups {
		reported = append(reported, eg.ID)

		external, err := tx.FindFirstRecordByFilter("external_groups",
			"authenticationProviderId = {:provider} && externalId = {:id}",
			dbx.Params{"provider": provider.Id, "id": eg.ID})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return result, err
		}
		description := normalizeDescription(eg.Description)

		if external == nil {
			if external, err = records.NewIn(tx, "external_groups"); err != nil {
				return result, err
			}
			external.Load(map[string]any{
				"authenticationProviderId": provider.Id,
				"externalId":               eg.ID,
				"name":                     eg.Name,
				"teamId":                   team.Id,
				"lastSyncedAt":             now,
			})
			if err := tx.Save(external); err != nil {
				return result, err
			}
		} else {
			external.Set("name", eg.Name)
			external.Set("lastSyncedAt", now)
			if err := tx.Save(external); err != nil {
				return result, err
			}
			if err := updateGroup(tx, external.GetString("groupId"), eg, description); err != nil {
				return result, err
			}
		}

		groupID := external.GetString("groupId")
		if groupID == "" {
			group, err := records.NewIn(tx, "groups")
			if err != nil {
				return result, err
			}
			group.Load(map[string]any{
				"name":        eg.Name,
				"description": derefOr(description, ""),
				"externalId":  eg.ID,
				"teamId":      team.Id,
				"createdById": user.Id,
			})
			if err := tx.SaveWithContext(audited(""), group); err != nil {
				return result, err
			}
			groupID = group.Id
			external.Set("groupId", groupID)
			if err := tx.Save(external); err != nil {
				return result, err
			}
			result.GroupsCreated++
		}

		// Guests cannot be members of groups.
		if isGuest {
			continue
		}
		added, err := addMember(tx, audited("add_user"), groupID, user.Id)
		if err != nil {
			return result, err
		}
		if added {
			result.MembershipsAdded++
		}
	}

	// The user's memberships of the provider's synced groups that it no
	// longer reports. Only groups the user is a member of are touched.
	stale, err := staleMemberships(tx, provider.Id, team.Id, user.Id, reported)
	if err != nil {
		return result, err
	}
	for _, member := range stale {
		if err := tx.DeleteWithContext(audited("remove_user"), member); err != nil {
			return result, err
		}
		result.MembershipsRemoved++
	}

	tx.Logger().Info("Group sync completed", "userId", user.Id,
		"groupsCreated", result.GroupsCreated, "membershipsAdded", result.MembershipsAdded,
		"membershipsRemoved", result.MembershipsRemoved)
	return result, nil
}

// updateGroup keeps a linked internal group's externalId, name and
// description in step with the provider. It writes no event, as
// group.update without a context does not.
func updateGroup(tx core.App, groupID string, eg ExternalGroup, description *string) error {
	if groupID == "" {
		return nil
	}
	group, err := records.FindByPk(tx, "groups", groupID, false)
	if group == nil || err != nil {
		return err
	}
	group.Set("externalId", eg.ID)
	group.Set("name", eg.Name)
	if description != nil {
		group.Set("description", *description)
	}
	if !records.Changed(group) {
		return nil
	}
	return tx.Save(group)
}

// addMember makes the user a member of the group unless they are one, and
// reports whether it did.
func addMember(tx core.App, ctx context.Context, groupID, userID string) (bool, error) {
	n, err := tx.CountRecords("group_users", dbx.HashExp{"groupId": groupID, "userId": userID})
	if err != nil || n > 0 {
		return false, err
	}
	member, err := records.NewIn(tx, "group_users")
	if err != nil {
		return false, err
	}
	member.Load(map[string]any{
		"groupId":     groupID,
		"userId":      userID,
		"createdById": userID,
		"permission":  policy.GroupPermissionMember,
	})
	return true, tx.SaveWithContext(ctx, member)
}

// staleMemberships returns the user's memberships of the groups synced from
// the provider in the workspace whose external id is not in reported.
func staleMemberships(tx core.App, providerID, teamID, userID string, reported []any) ([]*core.Record, error) {
	q := tx.RecordQuery("group_users").
		InnerJoin("groups g", dbx.NewExp("[[g.id]] = [[group_users.groupId]] AND [[g.deletedAt]] = ''")).
		InnerJoin("external_groups eg", dbx.NewExp("[[eg.groupId]] = [[g.id]]")).
		AndWhere(dbx.HashExp{
			"group_users.userId":          userID,
			"eg.authenticationProviderId": providerID,
			"eg.teamId":                   teamID,
		}).
		Distinct(true)
	if len(reported) > 0 {
		q.AndWhere(dbx.NotIn("eg.externalId", reported...))
	}
	var members []*core.Record
	return members, q.All(&members)
}

// normalizeDescription trims a reported description and cuts it to the
// longest a group's may be. nil, when the provider reports none, stays nil.
func normalizeDescription(description *string) *string {
	if description == nil {
		return nil
	}
	d := []rune(strings.TrimSpace(*description))
	if len(d) > maxDescriptionLength {
		d = d[:maxDescriptionLength]
	}
	s := string(d)
	return &s
}

func derefOr(s *string, fallback string) string {
	if s == nil {
		return fallback
	}
	return *s
}
