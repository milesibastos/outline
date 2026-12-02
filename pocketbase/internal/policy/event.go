package policy

import "github.com/pocketbase/pocketbase/core"

// FeatureAuditLog is PlanFeature.AuditLog, which the Community plan does
// not include.
const FeatureAuditLog = "auditLog"

// CanAudit is "audit" on the actor's team: admins of a plan with the audit
// log. Self-hosted teams are on the Community plan, so it is always false.
func CanAudit(a *Actor) bool { return a.isTeam(a.Team) && a.IsAdmin() && a.Entitled(FeatureAuditLog) }

// CanReadUserDetails is "readDetails" on a user: themselves or an admin of
// their team (server/policies/user.ts).
func CanReadUserDetails(a *Actor, u *core.Record) bool {
	return u != nil && a.canUser("readDetails", u)
}
