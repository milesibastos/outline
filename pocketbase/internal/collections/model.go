package collections

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/list"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/fractional"
	"github.com/milesibastos/outline/pocketbase/internal/natural"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

const (
	collectionsName = "collections"
	documentsName   = "documents"
	usersMembers    = "user_permissions"
	groupsMembers   = "group_permissions"

	// MaxOwners is CollectionValidation.maxOwners.
	MaxOwners = 5
)

// defaultSort is the sort of a collection created without one:
// Collection.DEFAULT_SORT, which collections.create's schema prefaults.
var defaultSort = map[string]any{"field": "index", "direction": "asc"}

// ColumnSort is the model's column default sort, by title, which Node gives
// a collection created outside collections.create's schema: a personal
// collection (findOrCreatePersonal), or one from the MCP tool
// create_collection (Collection.build).
//
// @return a new sort value.
func ColumnSort() map[string]any { return map[string]any{"field": "title", "direction": "asc"} }

// FirstIndex is the index of the first collection in the user's sidebar
// (findFirstCollectionForUser), or "" when there is none.
func FirstIndex(app core.App, userID string) (string, error) {
	user, err := app.FindRecordById("users", userID)
	if err != nil {
		return "", err
	}
	team, err := app.FindRecordById("teams", user.GetString("teamId"))
	if err != nil {
		return "", err
	}
	var index string
	err = app.DB().Select("index").From(collectionsName).
		Where(policy.AccessibleCollections(policy.NewActor(user, team), false)).
		AndWhere(dbx.HashExp{"collections.ownerId": ""}).
		AndWhere(dbx.NewExp("[[collections.index]] != ''")).
		OrderBy("[[collections.index]] ASC", "[[collections.updatedAt]] DESC").Limit(1).Row(&index)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return index, err
}

// Find is Collection.findByPk, see records.FindByPk.
func Find(app core.App, id string, withDeleted bool) (*core.Record, error) {
	return records.FindByPk(app, collectionsName, id, withDeleted)
}

// convertContent returns the description and content fields for a request
// that sent description (markdown) or data (ProseMirror): whichever was sent
// is converted into the other, as in Collection.onBeforeSave. Handlers call
// it before their transaction, so no sidecar call holds the write lock; the
// save hook then finds both fields changed and does nothing. It returns nil
// when neither was sent.
func convertContent(ctx context.Context, conv content.Converter, b api.Body, description string, data json.RawMessage) (map[string]any, error) {
	descriptionSet, dataSet := b.Has("description"), b.Has("data")
	switch {
	case descriptionSet && !dataSet:
		converted, err := markdownToContent(ctx, conv, description)
		return map[string]any{"description": description, "content": converted}, err
	case dataSet && !descriptionSet:
		if data == nil {
			return map[string]any{"description": "", "content": nil}, nil
		}
		md, err := conv.ProsemirrorToMarkdown(ctx, content.Data(data), content.MarkdownOptions{})
		return map[string]any{"description": md, "content": data}, err
	}
	return nil, nil
}

// markdownToContent converts a description, which may be empty.
func markdownToContent(ctx context.Context, conv content.Converter, description string) (any, error) {
	if description == "" {
		return nil, nil
	}
	return conv.MarkdownToProsemirror(ctx, description)
}

// syncContent is Collection.onBeforeSave as a record hook, so every writer
// keeps description and content in step. Requests convert before their
// transaction (convertContent); the hook converts for other writers, and
// fills the content of collections saved without one.
func syncContent(conv content.Converter) func(*core.RecordEvent) error {
	return func(e *core.RecordEvent) error {
		c, orig := e.Record, e.Record.Original()
		descriptionChanged := c.GetString("description") != orig.GetString("description")
		contentChanged := records.IsNull(c, "content") != records.IsNull(orig, "content") ||
			!records.IsNull(c, "content") && c.GetString("content") != orig.GetString("content")
		switch {
		case descriptionChanged && !contentChanged:
			converted, err := markdownToContent(e.Context, conv, c.GetString("description"))
			if err != nil {
				return err
			}
			c.Set("content", converted)
		case contentChanged && !descriptionChanged:
			md := ""
			if !records.IsNull(c, "content") {
				var err error
				if md, err = conv.ProsemirrorToMarkdown(e.Context, content.Data(c.GetString("content")), content.MarkdownOptions{}); err != nil {
					return err
				}
			}
			c.Set("description", md)
		case records.IsNull(c, "content"):
			if c.GetString("description") == "" {
				c.Set("content", content.EmptyDoc)
				break
			}
			converted, err := conv.MarkdownToProsemirror(e.Context, c.GetString("description"))
			if err != nil {
				return err
			}
			c.Set("content", converted)
		}
		return e.Next()
	}
}

// firstIndex returns the index of the team's first collection in sidebar
// order, or "".
func firstIndex(app core.App, teamID string) (string, error) {
	var index string
	err := app.DB().Select("index").From(collectionsName).
		Where(dbx.HashExp{"teamId": teamID, "deletedAt": ""}).
		AndWhere(dbx.NewExp("[[index]] != ''")).
		OrderBy("[[index]] ASC", "updatedAt DESC").Limit(1).Row(&index)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return index, err
}

// removeIndexCollision returns index, or a key just after it when another
// collection of the team already has it (server/utils/removeIndexCollision).
// SQLite compares text bytewise, like Postgres's collate "C".
func removeIndexCollision(app core.App, teamID, index, exceptID string) (string, error) {
	taken, err := app.CountRecords(collectionsName,
		dbx.HashExp{"teamId": teamID, "deletedAt": "", "index": index},
		dbx.Not(dbx.HashExp{"id": exceptID}))
	if err != nil || taken == 0 {
		return index, err
	}
	var next string
	err = app.DB().Select("index").From(collectionsName).
		Where(dbx.HashExp{"teamId": teamID, "deletedAt": ""}).
		AndWhere(dbx.NewExp("[[index]] > {:index}", dbx.Params{"index": index})).
		OrderBy("[[index]] ASC", "updatedAt DESC").Limit(1).Row(&next)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return fractional.Between(index, next)
}

type indexRow struct {
	ID    string `db:"id"`
	Name  string `db:"name"`
	Index string `db:"index"`
}

// indexMissing gives every live collection of the team without an index
// one, in name order after the previous collection's index, like
// collectionIndexing. It returns the indexes by collection id.
func indexMissing(app core.App, teamID string) (map[string]string, error) {
	var all []indexRow
	err := app.DB().Select("id", "name", "index").From(collectionsName).
		Where(dbx.HashExp{"teamId": teamID, "deletedAt": ""}).All(&all)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(all, func(a, b indexRow) int { return natural.Compare(a.Name, b.Name) })
	out := make(map[string]string, len(all))
	err = app.RunInTransaction(func(tx core.App) error {
		previous := ""
		for _, c := range all {
			index := c.Index
			if index == "" {
				var err error
				if index, err = fractional.Between(previous, ""); err != nil {
					return err
				}
				if _, err := tx.DB().Update(collectionsName, dbx.Params{"index": index}, dbx.HashExp{"id": c.ID}).Execute(); err != nil {
					return err
				}
			}
			out[c.ID] = index
			previous = index
		}
		return nil
	})
	return out, err
}

// lastCollectionCheck refuses to delete the team's last shared collection.
func lastCollectionCheck(app core.App, teamID string) error {
	total, err := app.CountRecords(collectionsName, dbx.HashExp{"teamId": teamID, "ownerId": "", "deletedAt": ""})
	if err != nil {
		return err
	}
	if total == 1 {
		return api.ValidationError("Cannot delete last collection")
	}
	return nil
}

// ValidateOwners is validateOwnerIds: at most MaxOwners unique owners, and
// added owners must be active admins or members of the actor's workspace,
// and not deleted (User.count is paranoid). It returns the de-duplicated
// ids.
func ValidateOwners(app core.App, actor *policy.Actor, ownerIDs, previous []string) ([]string, error) {
	ids := list.ToUniqueStringSlice(ownerIDs)
	if len(ids) > MaxOwners {
		return nil, api.ValidationError("There can be at most %d owners", MaxOwners)
	}
	added := list.SubtractSlice(ids, previous)
	if len(added) == 0 {
		return ids, nil
	}
	count, err := app.CountRecords("users",
		dbx.In("id", list.ToInterfaceSlice(added)...),
		dbx.HashExp{"teamId": actor.TeamID(), "suspendedAt": "", "deletedAt": ""},
		dbx.In("role", policy.RoleAdmin, policy.RoleMember))
	if err != nil {
		return nil, err
	}
	if int(count) != len(added) {
		return nil, api.ValidationError("Owners must be active members or admins of the workspace")
	}
	return ids, nil
}

// OwnerEvents records add_owner and remove_owner events for a change of
// ownerIds, like Collection.publishOwnerEvents.
func OwnerEvents(before, after []string) []reqctx.EventOptions {
	var out []reqctx.EventOptions
	for _, id := range list.SubtractSlice(after, before) {
		out = append(out, reqctx.EventOptions{Name: "add_owner", UserID: id})
	}
	for _, id := range list.SubtractSlice(before, after) {
		out = append(out, reqctx.EventOptions{Name: "remove_owner", UserID: id})
	}
	return out
}

// SameSet reports whether a and b hold the same ids.
func SameSet(a, b []string) bool {
	return len(list.SubtractSlice(a, b)) == 0 && len(list.SubtractSlice(b, a)) == 0
}

// insert saves a new collection of the actor's workspace with values, as
// Collection.create does: first in the sidebar unless values hold an index,
// audited as collections.create, and managed by its creator
// (onAfterCreate).
func insert(r *service.Request, tx core.App, values map[string]any) (*core.Record, error) {
	c, err := records.NewIn(tx, collectionsName)
	if err != nil {
		return nil, err
	}
	c.Load(map[string]any{
		"teamId":      r.Actor.TeamID(),
		"createdById": r.Actor.ID(),
		"urlId":       urls.NewURLID(),
	})
	c.Load(values)
	if c.GetString("index") == "" {
		first, err := firstIndex(tx, r.Actor.TeamID())
		if err != nil {
			return nil, err
		}
		index, err := fractional.Between("", first)
		if err != nil {
			return nil, err
		}
		c.Set("index", index)
	}
	if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{}), c); err != nil {
		return nil, err
	}
	if err := EnsureManager(r.Ctx, tx, c.Id, r.Actor.ID()); err != nil {
		return nil, err
	}
	return c, nil
}
