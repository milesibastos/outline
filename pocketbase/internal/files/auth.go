package files

import (
	"github.com/pocketbase/pocketbase/core"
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

// DefaultActorResolver reads the actor from PocketBase's request auth when
// the authenticated record belongs to a "users" collection with Outline's
// teamId and role fields. Outline's users are not a PocketBase auth
// collection yet, so until sign-in is ported every request resolves as
// anonymous; pass a custom resolver to Register to plug in another scheme.
func DefaultActorResolver(e *core.RequestEvent) (*Actor, error) {
	if e.Auth == nil || e.Auth.Collection().Name != "users" {
		return nil, nil
	}
	if !e.Auth.GetDateTime("deletedAt").IsZero() || !e.Auth.GetDateTime("suspendedAt").IsZero() {
		return nil, nil
	}
	return &Actor{
		ID:      e.Auth.Id,
		TeamID:  e.Auth.GetString("teamId"),
		IsAdmin: e.Auth.GetString("role") == "admin",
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

// canManageAttachment mirrors server/policies/attachment.ts: members of the
// attachment's workspace who uploaded it, or workspace admins.
func canManageAttachment(actor *Actor, attachment *core.Record) bool {
	if actor == nil || attachment.GetString("teamId") != actor.TeamID {
		return false
	}
	return actor.IsAdmin || attachment.GetString("userId") == actor.ID
}
