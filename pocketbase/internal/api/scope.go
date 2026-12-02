package api

import (
	"regexp"
	"slices"
	"strings"
)

// API key scopes, as in AuthenticationHelper (shared/helpers).

// scopeGrammar is AuthenticationHelper.scopeGrammarRegex.
var scopeGrammar = regexp.MustCompile(`^(\*|read|write|create|\w+:(read|write|create)|/api/(\*|\w+)\.(\*|\w+))$`)

// methodScopes is AuthenticationHelper.methodToScope: the scope an RPC
// method needs. Other methods need "write".
var methodScopes = map[string]string{
	"create":            "create",
	"config":            "read",
	"list":              "read",
	"info":              "read",
	"search":            "read",
	"documents":         "read",
	"drafts":            "read",
	"viewed":            "read",
	"export":            "read",
	"redirect":          "read",
	"get":               "read",
	"memberships":       "read",
	"group_memberships": "read",
}

var scopeSeparator = regexp.MustCompile(`[:.]`)

// CanAccess is AuthenticationHelper.canAccess: whether one of the scopes
// covers the path. Scopes are "/api/namespace.method", "namespace:access"
// or "access", where access is read, write or create.
func CanAccess(path string, scopes []string) bool {
	if slices.Contains(scopes, "*") {
		return true
	}

	// A query string or fragment is never part of the scope match.
	path, _, _ = strings.Cut(path, "?")
	path, _, _ = strings.Cut(path, "#")
	resource := path[strings.LastIndex(path, "/")+1:]
	namespace, method, _ := strings.Cut(resource, ".")
	method, _, _ = strings.Cut(method, ".")

	return slices.ContainsFunc(scopes, func(scope string) bool {
		if !scopeGrammar.MatchString(scope) {
			return false
		}
		scopeNamespace, scopeMethod := "*", scope
		if scopeSeparator.MatchString(scope) {
			parts := scopeSeparator.Split(strings.Replace(scope, "/api/", "", 1), 3)
			scopeNamespace, scopeMethod = parts[0], parts[1]
		}
		if namespace != scopeNamespace && scopeNamespace != "*" {
			return false
		}
		if strings.HasPrefix(scope, "/api/") {
			return method == scopeMethod || scopeMethod == "*"
		}
		return scopeMethod == "write" || methodScopes[method] == scopeMethod
	})
}

// ValidScope reports whether scope follows the scope grammar.
func ValidScope(scope string) bool { return scopeGrammar.MatchString(scope) }
