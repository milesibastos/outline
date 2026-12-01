package files

import (
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// Actor is the Outline user making a request.
type Actor struct {
	ID      string
	TeamID  string
	IsAdmin bool
}

// ActorResolver returns the user making a request, or nil when the request
// is anonymous.
type ActorResolver func(e *core.RequestEvent) (*Actor, error)

// DocumentAuthorizer reports whether actor may change the document with id.
type DocumentAuthorizer func(app core.App, actor *Actor, documentID string) (bool, error)

// DefaultActorResolver returns the workspace user of the request's Outline
// session, which auth.OptionalUser loads for the file routes.
func DefaultActorResolver(e *core.RequestEvent) (*Actor, error) {
	user, team := auth.CurrentUser(e)
	if user == nil || team == nil {
		return nil, nil
	}
	return &Actor{
		ID:      user.Id,
		TeamID:  team.Id,
		IsAdmin: user.GetString("role") == "admin",
	}, nil
}

// DefaultCanUpdateDocument checks Outline's "update" document policy.
func DefaultCanUpdateDocument(app core.App, actor *Actor, documentID string) (bool, error) {
	return checkDocument(app, actor, documentID, policy.CanUpdateDocument)
}

// DefaultCanReadDocument checks Outline's "read" document policy.
func DefaultCanReadDocument(app core.App, actor *Actor, documentID string) (bool, error) {
	return checkDocument(app, actor, documentID, policy.CanReadDocument)
}

func checkDocument(app core.App, actor *Actor, documentID string, check func(core.App, *core.Record, *core.Record) (bool, error)) (bool, error) {
	user, err := app.FindRecordById("users", actor.ID)
	if err != nil {
		return false, nil
	}
	doc, err := app.FindRecordById("documents", documentID)
	if err != nil || !doc.GetDateTime("deletedAt").IsZero() {
		return false, nil
	}
	return check(app, user, doc)
}

// canManageAttachment mirrors server/policies/attachment.ts: members of the
// attachment's workspace who uploaded it, or workspace admins.
func canManageAttachment(actor *Actor, attachment *core.Record) bool {
	if actor == nil || attachment.GetString("teamId") != actor.TeamID {
		return false
	}
	return actor.IsAdmin || attachment.GetString("userId") == actor.ID
}
