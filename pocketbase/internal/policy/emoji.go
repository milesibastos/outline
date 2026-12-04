package policy

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// CanCreateEmoji is "createEmoji" on the actor's team: anyone but guests.
func CanCreateEmoji(a *Actor) bool { return a.isTeam(a.Team) && !a.IsGuest() }

// CanEmoji reports whether the actor may take the action on an emoji: the
// team reads them, their creator and admins change them.
func CanEmoji(a *Actor, action string, emoji *core.Record) bool {
	if !a.inTeam(emoji) {
		return false
	}
	switch action {
	case "read":
		return true
	case "update", "delete":
		return a.IsAdmin() || emoji.GetString("createdById") == a.ID()
	}
	return false
}

// EmojiPolicies serializes the actor's abilities on each emoji.
func EmojiPolicies(a *Actor, emojis []*core.Record) []Policy {
	out := make([]Policy, len(emojis))
	for i, e := range emojis {
		abilities := make(map[string]Ability, len(emojiActions))
		for _, action := range emojiActions {
			abilities[action] = CanEmoji(a, action, e)
		}
		out[i] = Policy{ID: e.Id, Abilities: abilities}
	}
	return out
}

// CanReadAttachment is "read" on an attachment (server/policies/attachment.ts):
// its uploader or an admin of its team.
func CanReadAttachment(a *Actor, attachment *core.Record) bool {
	return a.inTeam(attachment) && (a.IsAdmin() || attachment.GetString("userId") == a.ID())
}

// emojiActions are the abilities on a custom emoji (server/policies/emoji.ts).
var emojiActions = []string{"read", "update", "delete"}
