package realtime

import (
	"context"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/repo"
)

// The presenters below are the Node presenters the live updates need. Some
// adapt records to the present package's ports; the others have no Go port
// yet. Each matches the file named in its comment; move it to the present
// package when that model's API is ported, and call it from there.

// presentStar is present.Star for a stars record.
func presentStar(s *core.Record) map[string]any {
	return present.Star(&repo.Star{
		ID: s.Id, UserID: s.GetString("userId"), DocumentID: s.GetString("documentId"),
		CollectionID: s.GetString("outlineCollectionId"), Index: s.GetString("index"),
		CreatedAt: s.GetDateTime("createdAt").Time(), UpdatedAt: s.GetDateTime("updatedAt").Time(),
	})
}

// presentPin is present.Pin for a pins record.
func presentPin(p *core.Record) map[string]any {
	return present.Pin(&repo.Pin{
		ID: p.Id, DocumentID: p.GetString("documentId"), CollectionID: p.GetString("outlineCollectionId"),
		TeamID: p.GetString("teamId"), CreatedByID: p.GetString("createdById"), Index: p.GetString("index"),
		CreatedAt: p.GetDateTime("createdAt").Time(), UpdatedAt: p.GetDateTime("updatedAt").Time(),
	})
}

// presentSubscription is server/presenters/subscription.ts.
func presentSubscription(s *core.Record) map[string]any {
	return map[string]any{
		"id":           s.Id,
		"userId":       s.GetString("userId"),
		"documentId":   present.Nullable(s.GetString("documentId")),
		"collectionId": present.Nullable(s.GetString("outlineCollectionId")),
		"event":        s.GetString("event"),
		"createdAt":    present.Time(s.GetDateTime("createdAt")),
		"updatedAt":    present.Time(s.GetDateTime("updatedAt")),
	}
}

// findUser returns a user by id, or nil.
func findUser(app core.App, id string) *core.Record {
	if id == "" {
		return nil
	}
	u, _ := app.FindRecordById("users", id)
	return u
}

// presentOne presents one record with a batch presenter such as
// present.Comments (without anchor text, as WebsocketsProcessor sends
// comments) or present.FileOperations.
func presentOne(app core.App, r *core.Record, presentAll func(core.App, []*core.Record) ([]map[string]any, error)) (map[string]any, error) {
	out, err := presentAll(app, []*core.Record{r})
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// presentImport is server/presenters/import.ts.
func presentImport(app core.App, imp *core.Record) map[string]any {
	return map[string]any{
		"id":            imp.Id,
		"name":          imp.GetString("name"),
		"service":       imp.GetString("service"),
		"state":         imp.GetString("state"),
		"documentCount": imp.GetInt("documentCount"),
		"collectionId":  present.Nullable(imp.GetString("outlineCollectionId")),
		"documentId":    present.Nullable(imp.GetString("documentId")),
		"error":         present.Nullable(imp.GetString("error")),
		"createdBy":     present.User(findUser(app, imp.GetString("createdById"))),
		"createdById":   imp.GetString("createdById"),
		"createdAt":     present.Time(imp.GetDateTime("createdAt")),
		"updatedAt":     present.Time(imp.GetDateTime("updatedAt")),
	}
}

// presentTeam is present.Team with the team's allowed domains.
func (p *Processor) presentTeam(app core.App, team *core.Record) (map[string]any, error) {
	domains, err := auth.AllowedDomains(app, team.Id)
	if err != nil {
		return nil, err
	}
	return present.Team(team, present.TeamInfo{
		URL:                auth.TeamURL(p.Auth, team),
		EmailSigninEnabled: auth.EmailSigninEnabled(app, team),
		AllowedDomains:     domains,
	}), nil
}

// presentShare is server/presenters/share.ts for a team member who is not
// an admin, so without lastAccessedAt.
func (p *Processor) presentShare(app core.App, share *core.Record) (map[string]any, error) {
	team, err := app.FindRecordById("teams", share.GetString("teamId"))
	if err != nil {
		return nil, err
	}
	m := present.ShareModels{
		Share:      share,
		Collection: findCollection(app, share.GetString("outlineCollectionId"), true),
		User:       findUser(app, share.GetString("userId")),
		URL:        auth.ShareURL(p.Auth, team, share),
	}
	if id := share.GetString("documentId"); id != "" {
		m.Document, _ = app.FindRecordById("documents", id)
	}
	return present.Share(m, present.ShareOptions{}), nil
}

// presentNotification is presentNotification(undefined, notification),
// with the associations the Notification model loads by default.
func (p *Processor) presentNotification(ctx context.Context, app core.App, n *core.Record) (map[string]any, error) {
	out, err := p.presenter(app).Notifications(ctx, nil, []*core.Record{n})
	if err != nil {
		return nil, err
	}
	return out[0], nil
}
