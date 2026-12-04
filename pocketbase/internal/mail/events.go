package mail

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// The notification event types, NotificationEventType in
// shared/types/notifications.ts.
const (
	EventPublishDocument          = "documents.publish"
	EventUpdateDocument           = "documents.update"
	EventAddUserToDocument        = "documents.add_user"
	EventAddOwnerToDocument       = "documents.add_owner"
	EventAddUserToCollection      = "collections.add_user"
	EventAddOwnerToCollection     = "collections.add_owner"
	EventCreateCollection         = "collections.create"
	EventCreateComment            = "comments.create"
	EventResolveComment           = "comments.resolve"
	EventMentionedInDocument      = "documents.mentioned"
	EventMentionedInComment       = "comments.mentioned"
	EventGroupMentionedInDocument = "documents.group_mentioned"
	EventGroupMentionedInComment  = "comments.group_mentioned"
	EventInviteAccepted           = "emails.invite_accepted"
	EventExportCompleted          = "emails.export_completed"
	EventRequestDocumentAccess    = "access_requests.create"
)

// eventDefaults are the events a user gets emails for until they choose,
// NotificationEventDefaults; others are off.
var eventDefaults = map[string]bool{
	EventUpdateDocument:           true,
	EventCreateComment:            true,
	EventResolveComment:           true,
	"reactions.create":            true,
	EventMentionedInDocument:      true,
	EventMentionedInComment:       true,
	EventGroupMentionedInDocument: true,
	EventGroupMentionedInComment:  true,
	EventInviteAccepted:           true,
	"emails.onboarding":           true,
	"emails.features":             true,
	EventExportCompleted:          true,
	EventAddUserToDocument:        true,
	EventAddOwnerToDocument:       true,
	EventAddUserToCollection:      true,
	EventAddOwnerToCollection:     true,
	"groups.add_user":             true,
	"groups.remove_user":          true,
	EventRequestDocumentAccess:    true,
}

// SubscribedTo is User.subscribedToEventType: whether the user gets
// notifications of an event, from their notificationSettings or the
// default. A setting by channel counts as subscribed, as in Node.
func SubscribedTo(user *core.Record, eventType string) bool {
	var settings map[string]any
	_ = user.UnmarshalJSONField("notificationSettings", &settings)
	switch v := settings[eventType].(type) {
	case nil:
		return eventDefaults[eventType]
	case bool:
		return v
	default:
		return true
	}
}
