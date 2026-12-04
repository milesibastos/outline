package files

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// Actor is the Outline user making a request.
type Actor struct {
	ID      string
	TeamID  string
	IsAdmin bool

	// User and Team are the records behind the actor, when the resolver
	// has them, so policy checks do not load them again.
	User, Team *core.Record
}

// ActorFor is the policy actor as a files Actor.
func ActorFor(a *policy.Actor) *Actor {
	return &Actor{ID: a.ID(), TeamID: a.TeamID(), IsAdmin: a.IsAdmin(), User: a.User, Team: a.Team}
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
		User:    user,
		Team:    team,
	}, nil
}

// DefaultCanUpdateDocument checks Outline's "update" document policy.
func DefaultCanUpdateDocument(app core.App, actor *Actor, documentID string) (bool, error) {
	return checkDocument(app, actor, documentID, "update")
}

// DefaultCanReadDocument checks Outline's "read" document policy.
func DefaultCanReadDocument(app core.App, actor *Actor, documentID string) (bool, error) {
	return checkDocument(app, actor, documentID, "read")
}

func checkDocument(app core.App, actor *Actor, documentID, action string) (bool, error) {
	doc, err := app.FindRecordById("documents", documentID)
	if err != nil {
		return false, nil
	}
	pa, err := policyActor(app, actor)
	if err != nil {
		return false, nil
	}
	return policy.CanDocumentRecord(app, pa, doc, action)
}

// policyActor returns the actor for the policies, loading the user and
// team when the resolver only gave ids.
func policyActor(app core.App, actor *Actor) (*policy.Actor, error) {
	if actor.User != nil && actor.Team != nil {
		return policy.NewActor(actor.User, actor.Team), nil
	}
	user, err := app.FindRecordById("users", actor.ID)
	if err != nil {
		return nil, err
	}
	return policy.ActorFor(app, user)
}

// CanManageAttachment mirrors server/policies/attachment.ts: members of the
// attachment's workspace who uploaded it, or workspace admins.
func CanManageAttachment(actor *Actor, attachment *core.Record) bool {
	if actor == nil || attachment.GetString("teamId") != actor.TeamID {
		return false
	}
	return actor.IsAdmin || attachment.GetString("userId") == actor.ID
}
