package policy

import "ganigeorgiev.com/pocketbase/pocketbase/core"

// CanReadEmail is the readEmail ability on a user (server/policies/user.ts),
// which decides whether an email may reply to that user's address.
func CanReadEmail(a *Actor, u *core.Record) bool { return a.canUser("readEmail", u) }
