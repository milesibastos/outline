package files

import (
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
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

// DefaultCanUpdateDocument allows changes to any live document in the actor's
// workspace.
//
// This is narrower than Outline's document policy only in what it does not
// check yet: collection memberships, per-document permissions and archived or
// read-only states. Replace it once document policies are ported.
func DefaultCanUpdateDocument(app core.App, actor *Actor, documentID string) (bool, error) {
	doc, err := app.FindRecordById("documents", documentID)
	if err != nil {
		return false, nil
	}
	return doc.GetString("teamId") == actor.TeamID &&
		doc.GetDateTime("deletedAt").IsZero() &&
		doc.GetDateTime("archivedAt").IsZero(), nil
}

// DefaultCanReadDocument allows reading any document in the actor's workspace
// that is not deleted, archived ones included.
//
// Like DefaultCanUpdateDocument, it does not check collection memberships or
// per-document permissions yet.
func DefaultCanReadDocument(app core.App, actor *Actor, documentID string) (bool, error) {
	doc, err := app.FindRecordById("documents", documentID)
	if err != nil {
		return false, nil
	}
	return doc.GetString("teamId") == actor.TeamID && doc.GetDateTime("deletedAt").IsZero(), nil
}

// canManageAttachment mirrors server/policies/attachment.ts: members of the
// attachment's workspace who uploaded it, or workspace admins.
func canManageAttachment(actor *Actor, attachment *core.Record) bool {
	if actor == nil || attachment.GetString("teamId") != actor.TeamID {
		return false
	}
	return actor.IsAdmin || attachment.GetString("userId") == actor.ID
}
