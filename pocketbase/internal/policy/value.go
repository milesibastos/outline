package policy

// Outline's policies are composed with and/or helpers that return their
// operands rather than booleans, so that the membership ids that granted an
// ability survive to the client (server/policies/utils.ts, cancan.ts). The
// web app uses those ids to drop abilities when a membership is removed
// (PoliciesStore.removeForMembership), so the Go port keeps the same values:
//
//   - a bool;
//   - a membership id (string);
//   - a list of values ([]any), which is truthy whatever it holds, as in
//     JavaScript.
//
// Ability flattens a condition's value as cancan's computeCan does: the
// membership ids found anywhere in it, or else whether it held a truthy
// non-membership leaf.

// truthy is JavaScript truthiness for the values above.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	default:
		return true
	}
}

// and returns false when any argument is falsy, else the arguments.
func and(args ...any) any {
	for _, a := range args {
		if !truthy(a) {
			return false
		}
	}
	return args
}

// or returns the first truthy argument, else false.
func or(args ...any) any {
	for _, a := range args {
		if truthy(a) {
			return a
		}
	}
	return false
}

// not is JavaScript's !.
func not(v any) bool { return !truthy(v) }

// Ability is the value of one ability in a serialized policy: true, false or
// the ids of the memberships that grant it.
type Ability = any

// flatten turns a condition's value into an Ability, like computeCan.
func flatten(v any) Ability {
	var ids []string
	seen := map[string]bool{}
	other := false
	var collect func(any)
	collect = func(v any) {
		switch x := v.(type) {
		case nil:
		case bool:
			other = other || x
		case string:
			if x != "" && !seen[x] {
				seen[x] = true
				ids = append(ids, x)
			}
		case []string:
			for _, s := range x {
				collect(s)
			}
		case []any:
			for _, e := range x {
				collect(e)
			}
		default:
			other = true
		}
	}
	collect(v)
	if len(ids) > 0 {
		return ids
	}
	return other
}

// Allowed reports whether an Ability grants access.
func Allowed(a Ability) bool { return truthy(a) }
