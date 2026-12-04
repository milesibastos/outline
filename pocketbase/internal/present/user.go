package present

import (
	"encoding/json"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/records"
)

// UserPreferences are the keys of shared/types UserPreference.
var UserPreferences = []string{
	"rememberLastPath", "useCursorPointer", "codeBlockLineNumbers",
	"seamlessEdit", "fullWidthDocuments", "sortCommentsByOrderInDocument",
	"commentsInGutter", "enableSmartText", "showDocumentStats",
	"notificationBadge", "sidebarSectionOrder",
}

// NotificationEventTypes are the values of shared/types
// NotificationEventType, the keys of a user's notification settings.
var NotificationEventTypes = []string{
	"documents.publish", "documents.update", "documents.add_user",
	"documents.add_owner", "collections.add_user", "collections.add_owner",
	"groups.add_user", "groups.remove_user", "revisions.create",
	"collections.create", "comments.create", "comments.resolve",
	"reactions.create", "documents.mentioned", "comments.mentioned",
	"documents.group_mentioned", "comments.group_mentioned",
	"emails.invite_accepted", "emails.onboarding", "emails.features",
	"emails.export_completed", "access_requests.create",
}

// UserOptions are presentUser's options.
type UserOptions struct {
	// IncludeDetails adds the email, language, preferences and
	// notification settings.
	IncludeDetails bool

	// IncludeEmail adds the email.
	IncludeEmail bool

	// DefaultLanguage is the language of users who have none
	// (DEFAULT_LANGUAGE).
	DefaultLanguage string

	// InvitedBy is the user who invited u, presented when set.
	InvitedBy *core.Record
}

// UserWith is presentUser with its options.
func UserWith(u *core.Record, o UserOptions) map[string]any {
	out := User(u)
	if out == nil {
		return nil
	}
	if o.IncludeDetails || o.IncludeEmail {
		out["email"] = Nullable(u.GetString("email"))
	}
	if o.IncludeDetails {
		language := u.GetString("language")
		if language == "" {
			language = o.DefaultLanguage
		}
		out["language"] = language
		// Unrecognized keys are omitted so that clients can safely send the
		// object back.
		out["preferences"] = pick(u, "preferences", UserPreferences)

		// Outline's column is NOT NULL DEFAULT '{}', and the web app reads it as
		// an object, so users saved with null before that default get {}.
		settings := pick(u, "notificationSettings", NotificationEventTypes)
		if settings == nil {
			settings = map[string]json.RawMessage{}
		}
		out["notificationSettings"] = settings
	}
	if o.InvitedBy != nil {
		out["invitedBy"] = User(o.InvitedBy)
	}
	return out
}

// pick returns the keys of a JSON object field, or null when it is empty.
func pick(rec *core.Record, field string, keys []string) any {
	if records.IsNull(rec, field) {
		return nil
	}
	var all map[string]json.RawMessage
	if err := rec.UnmarshalJSONField(field, &all); err != nil || all == nil {
		return nil
	}
	out := make(map[string]json.RawMessage, len(keys))
	for _, k := range keys {
		if v, ok := all[k]; ok {
			out[k] = v
		}
	}
	return out
}
