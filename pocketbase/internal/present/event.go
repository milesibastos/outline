package present

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// Event is presentEvent: an audit or activity event with its actor. The
// actor's IP address and the changes are for the audit log only
// (withAudit).
func Event(ev, actor *core.Record, withAudit bool) map[string]any {
	out := map[string]any{
		"id":           ev.Id,
		"name":         ev.GetString("name"),
		"modelId":      Nullable(ev.GetString("modelId")),
		"userId":       Nullable(ev.GetString("userId")),
		"actorId":      Nullable(ev.GetString("actorId")),
		"authType":     Nullable(ev.GetString("authType")),
		"collectionId": Nullable(ev.GetString("outlineCollectionId")),
		"documentId":   Nullable(ev.GetString("documentId")),
		"createdAt":    Time(ev.GetDateTime("createdAt")),
		"data":         JSON(ev, "data"),
		"actor":        User(actor),
	}
	if withAudit {
		if ip := ev.GetString("ip"); ip != "" {
			out["actorIpAddress"] = ip
		}
		if changes := JSON(ev, "changes"); changes != nil {
			out["changes"] = changes
		}
	}
	return out
}
