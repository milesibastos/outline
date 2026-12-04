package urls

import (
	"net/url"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
)

// The links in emails that act without a session carry a token signed with
// SECRET_KEY. These are the Node helpers that build them:
// NotificationSettingsHelper, SubscriptionHelper and Notification.

// UnsubscribeToken is NotificationSettingsHelper.unsubscribeToken: it lets a
// link turn off the user's notifications of an event type.
func UnsubscribeToken(secret, userID, eventType string) string {
	return security.SHA256(userID + "-" + secret + "-" + eventType)
}

// UnsubscribeURL is NotificationSettingsHelper.unsubscribeUrl.
func UnsubscribeURL(base, secret, userID, eventType string) string {
	return base + "/api/notifications.unsubscribe?token=" + UnsubscribeToken(secret, userID, eventType) +
		"&userId=" + userID + "&eventType=" + eventType
}

// DocumentUnsubscribeToken is SubscriptionHelper.unsubscribeToken: it lets a
// link unsubscribe the user from a document.
func DocumentUnsubscribeToken(secret, userID, documentID string) string {
	return UnsubscribeToken(secret, userID, documentID)
}

// DocumentUnsubscribeURL is SubscriptionHelper.unsubscribeUrl.
func DocumentUnsubscribeURL(base, secret, userID, documentID string) string {
	return base + "/api/subscriptions.delete?" + url.Values{
		"token":      {DocumentUnsubscribeToken(secret, userID, documentID)},
		"userId":     {userID},
		"documentId": {documentID},
	}.Encode()
}

// PixelToken is Notification.pixelToken: it lets an image in an email mark
// the notification as viewed.
func PixelToken(secret, notificationID string) string {
	return security.SHA256(notificationID + "-" + secret)
}

// PixelURL is Notification.pixelUrl.
func PixelURL(base, secret, notificationID string) string {
	return base + "/api/notifications.pixel?token=" + PixelToken(secret, notificationID) + "&id=" + notificationID
}

// ShareSubscriptionToken is ShareSubscription.generateConfirmToken
// ("confirm") and generateUnsubscribeToken ("unsubscribe"): an HMAC of the
// share and the address keyed by the subscription's own secret.
func ShareSubscriptionToken(shareID, email, secret, purpose string) string {
	return security.HS256(shareID+":"+email+":"+purpose, secret)
}

// ShareSubscriptionURL is ShareSubscriptionHelper.confirmUrl (route
// "shares.confirmSubscription") and unsubscribeUrl ("shares.unsubscribe").
func ShareSubscriptionURL(base, route, subscriptionID, token string) string {
	return base + "/api/" + route + "?" + url.Values{"id": {subscriptionID}, "token": {token}}.Encode()
}
