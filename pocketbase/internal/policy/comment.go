package policy

import "github.com/pocketbase/pocketbase/core"

// CommentActions are the abilities serialized for a comment
// (server/policies/comment.ts).
var CommentActions = []string{
	"read", "resolve", "unresolve", "update", "delete",
	"readReaction", "addReaction", "removeReaction",
}

// CommentingEnabled is isCommentingEnabled: the workspace has not turned
// comments off. A legacy false preference means off too.
func CommentingEnabled(a *Actor) bool {
	c := a.Preference("commenting")
	return c != CommentingNone && c != false
}

// CanListComments is listComments on the actor's team.
func CanListComments(a *Actor) bool { return a.isTeam(a.Team) && CommentingEnabled(a) }

// CanComment answers server/policies/comment.ts for a comment and its
// author (the comment's createdBy, deleted users included). Every ability
// needs the author in the actor's workspace and comments enabled.
func CanComment(a *Actor, action string, comment, author *core.Record) bool {
	if comment == nil || !a.inTeam(author) || !CommentingEnabled(a) {
		return false
	}
	root := comment.GetString("parentCommentId") == ""
	resolved := comment.GetString("resolvedById") != ""
	switch action {
	case "read", "readReaction", "addReaction", "removeReaction":
		return true
	case "resolve":
		return root && !resolved
	case "unresolve":
		return root && resolved
	case "update", "delete":
		return a.IsAdmin() || a.ID() == comment.GetString("createdById")
	}
	return false
}

// CommentPolicies serializes the actor's abilities on each comment. users
// holds the comments' authors by id.
func CommentPolicies(a *Actor, comments []*core.Record, users map[string]*core.Record) []Policy {
	out := make([]Policy, len(comments))
	for i, c := range comments {
		abilities := make(map[string]Ability, len(CommentActions))
		for _, action := range CommentActions {
			abilities[action] = CanComment(a, action, c, users[c.GetString("createdById")])
		}
		out[i] = Policy{ID: c.Id, Abilities: abilities}
	}
	return out
}

// CanDeleteReaction is "delete" on a reaction (isOwner).
func CanDeleteReaction(a *Actor, reaction *core.Record) bool {
	return reaction != nil && reaction.GetString("userId") == a.ID()
}

// CanReadEmoji is "read" on a custom emoji (isTeamModel).
func CanReadEmoji(a *Actor, emoji *core.Record) bool { return a.inTeam(emoji) }
