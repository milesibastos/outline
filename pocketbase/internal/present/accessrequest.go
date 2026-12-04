package present

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// AccessRequest is presentAccessRequest. user and responder are the
// requester and the responder, nil when not loaded.
func AccessRequest(r, user, responder *core.Record) map[string]any {
	out := map[string]any{
		"id":          r.Id,
		"documentId":  r.GetString("documentId"),
		"userId":      r.GetString("userId"),
		"teamId":      r.GetString("teamId"),
		"status":      r.GetString("status"),
		"responderId": Nullable(r.GetString("responderId")),
		"respondedAt": Time(r.GetDateTime("respondedAt")),
		"createdAt":   Time(r.GetDateTime("createdAt")),
		"updatedAt":   Time(r.GetDateTime("updatedAt")),
	}
	if user != nil {
		out["user"] = User(user)
	}
	if responder != nil {
		out["responder"] = User(responder)
	}
	return out
}
