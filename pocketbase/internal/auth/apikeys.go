package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// API keys, a port of server/models/ApiKey.ts, the API key branch of
// server/middlewares/authentication.ts and server/routes/api/apiKeys.
//
// A key is "ol_api_" and 38 random characters. Only its SHA-256 hash is
// stored, apart from keys made before hashing, whose secret is stored as is.
// RequireUser accepts a key as a bearer token, never in the cookie, and
// refuses routes outside the key's scope.

const (
	apiKeysCollection = "apiKeys"
	apiKeyPrefix      = "ol_api_"
	apiKeySecretLen   = 38
)

// apiKeyBody matches what ApiKey.match accepts. Older keys have no prefix.
var apiKeyBody = regexp.MustCompile(`^\w{38}$`)

func isAPIKey(token string) bool {
	return apiKeyBody.MatchString(strings.Replace(token, apiKeyPrefix, "", 1))
}

// apiKeySession loads the user an API key belongs to, checking the key
// has not expired. The session keeps the key's scope for authorize.
func apiKeySession(e *core.RequestEvent, token string) (*session, error) {
	// The literal conditions match the partial unique indexes on hash and
	// secret, so SQLite searches both instead of scanning the table.
	key := &core.Record{}
	err := e.App.RecordQuery(apiKeysCollection).
		AndWhere(dbx.NewExp("([[hash]] != '' AND [[hash]] = {:hash}) OR ([[secret]] != '' AND [[secret]] = {:secret})",
			dbx.Params{"hash": security.SHA256(token), "secret": token})).
		AndWhere(dbx.HashExp{"deletedAt": ""}).
		Limit(1).
		One(key)
	if err != nil {
		return nil, errAuthentication("Invalid API key")
	}
	if expires := key.GetDateTime("expiresAt"); !expires.IsZero() && expires.Time().Before(time.Now()) {
		return nil, errAuthentication("API key is expired")
	}

	user, err := e.App.FindRecordById("users", key.GetString("userId"))
	if err != nil || !user.GetDateTime("deletedAt").IsZero() {
		return nil, errAuthentication("Invalid API key")
	}
	team, err := e.App.FindRecordById("teams", user.GetString("teamId"))
	if err != nil || !team.GetDateTime("deletedAt").IsZero() {
		return nil, errAuthentication("Invalid API key")
	}
	var account *core.Record
	if id := user.GetString("accountId"); id != "" {
		account, _ = e.App.FindRecordById(AccountsCollection, id)
	}

	// As in the Node server, lastActiveAt is kept to within five minutes,
	// so API calls do not each write. A raw update leaves updatedAt alone.
	if last := key.GetDateTime("lastActiveAt"); last.IsZero() || time.Since(last.Time()) > 5*time.Minute {
		_, err := e.App.NonconcurrentDB().Update(apiKeysCollection,
			dbx.Params{"lastActiveAt": types.NowDateTime().String()}, dbx.HashExp{"id": key.Id}).Execute()
		if err != nil {
			e.App.Logger().Warn("Could not update the API key's lastActiveAt", "id", key.Id, "error", err)
		}
	}
	return &session{user: user, team: team, account: account, authType: AuthTypeAPI, scope: apiKeyScope(key)}, nil
}

// apiKeyScope is a key's scope, or nil for a key without one, which may
// reach every route.
func apiKeyScope(key *core.Record) []string {
	var scope []string
	if err := key.UnmarshalJSONField("scope", &scope); err != nil {
		return nil
	}
	return scope
}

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

// canAccess is AuthenticationHelper.canAccess: whether one of the scopes
// covers the path. Scopes are "/api/namespace.method", "namespace:access"
// or "access", where access is read, write or create.
func canAccess(path string, scopes []string) bool {
	if slices.Contains(scopes, "*") {
		return true
	}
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

// normalizeScope is normalizeScope in the apiKeys schema: a bare route
// scope gets its "/api/" prefix.
func normalizeScope(scope string) string {
	scope = strings.TrimSpace(scope)
	switch {
	case strings.HasPrefix(scope, "/api/"), strings.Contains(scope, ":"),
		slices.Contains([]string{"*", "read", "write", "create"}, scope):
		return scope
	default:
		return "/api/" + strings.TrimPrefix(scope, "/")
	}
}

// registerAPIKeys adds apiKeys.create, apiKeys.list and apiKeys.delete.
func (h *handlers) registerAPIKeys(r *router.Router[*core.RequestEvent]) {
	g := r.Group("/api").Bind(api.Envelope(), RequireUser(h.cfg), api.RequireCSRFToken(h.cfg.SecretKey, SessionCookie))
	byUser := func(e *core.RequestEvent) string {
		user, _ := CurrentUser(e)
		return user.Id
	}
	g.POST("/apiKeys.create", h.apiKeysCreate).Bind(RequireAppSession(), api.RateLimit(25, time.Minute, byUser))
	g.POST("/apiKeys.list", h.apiKeysList)
	g.POST("/apiKeys.delete", h.apiKeysDelete).Bind(RequireAppSession())
}

func (h *handlers) apiKeysCreate(e *core.RequestEvent) error {
	user, team := CurrentUser(e)
	var body struct {
		Name      string         `json:"name"`
		ExpiresAt types.DateTime `json:"expiresAt"`
		Scope     *[]string      `json:"scope"`
	}
	if err := e.BindBody(&body); err != nil {
		return api.ValidationError("Invalid request body")
	}
	body.Name = strings.TrimSpace(body.Name)
	if n := len([]rune(body.Name)); n < 3 || n > 255 {
		return api.ValidationError("name: must be between 3 and 255 characters")
	}
	if !canCreateAPIKey(user, team) {
		return api.AuthorizationError()
	}

	var scope any
	if body.Scope != nil {
		normalized := make([]string, len(*body.Scope))
		for i, s := range *body.Scope {
			normalized[i] = normalizeScope(s)
			if !scopeGrammar.MatchString(normalized[i]) {
				return api.ValidationError("scope: Scope must be a valid API scope")
			}
		}
		scope = normalized
	}

	collection, err := e.App.FindCachedCollectionByNameOrId(apiKeysCollection)
	if err != nil {
		return err
	}
	value := apiKeyPrefix + security.RandomString(apiKeySecretLen)
	key := core.NewRecord(collection)
	key.Load(map[string]any{
		"name":      body.Name,
		"userId":    user.Id,
		"hash":      security.SHA256(value),
		"last4":     value[len(value)-4:],
		"expiresAt": body.ExpiresAt,
		"scope":     scope,
	})
	if err := e.App.Save(key); err != nil {
		return err
	}

	// The key itself is only shown once, when it is made.
	data := presentAPIKey(key, user)
	data["value"] = value
	return api.OK(e, map[string]any{"data": data})
}

func (h *handlers) apiKeysList(e *core.RequestEvent) error {
	actor, team := CurrentUser(e)
	var body struct {
		UserID    string `json:"userId"`
		Query     string `json:"query"`
		Sort      string `json:"sort"`
		Direction string `json:"direction"`
		Offset    int    `json:"offset"`
		Limit     int    `json:"limit"`
	}
	if err := e.BindBody(&body); err != nil {
		return api.ValidationError("Invalid request body")
	}
	if body.Limit == 0 {
		body.Limit = 25
	}
	if body.Limit < 0 || body.Limit > 100 {
		return api.InvalidRequestError("Pagination limit must be between 1 and 100")
	}
	if body.Offset < 0 {
		return api.InvalidRequestError("Pagination offset must be greater than or equal to 0")
	}
	sort := body.Sort
	if sort == "" {
		sort = "createdAt"
	}
	if !slices.Contains([]string{"name", "createdAt", "updatedAt", "expiresAt", "lastActiveAt"}, sort) {
		return api.ValidationError("sort: Invalid sort parameter")
	}
	direction := "DESC"
	if body.Direction == "ASC" {
		direction = "ASC"
	}

	q := e.App.RecordQuery(apiKeysCollection).
		InnerJoin("users", dbx.NewExp("users.id = apiKeys.userId AND users.deletedAt = ''")).
		AndWhere(dbx.HashExp{"apiKeys.deletedAt": "", "users.teamId": team.Id})

	// Admins of a cloud-hosted workspace see every key in it (the
	// listApiKeys policy on teams); everyone else sees their own.
	if body.UserID != "" {
		owner, err := e.App.FindRecordById("users", body.UserID)
		if err != nil || !canListUserAPIKeys(actor, owner) {
			return api.AuthorizationError()
		}
		q = q.AndWhere(dbx.HashExp{"users.id": owner.Id})
	} else if !h.cfg.CloudHosted || actor.GetString("role") != "admin" {
		q = q.AndWhere(dbx.HashExp{"users.id": actor.Id})
	}
	if body.Query != "" {
		q = q.AndWhere(dbx.Like("apiKeys.name", body.Query))
	}

	var keys []*core.Record
	// Keys made within the same millisecond keep the order they were made in.
	err := q.OrderBy(fmt.Sprintf("[[apiKeys.%s]] %s", sort, direction), "[[apiKeys.rowid]] "+direction).
		Offset(int64(body.Offset)).Limit(int64(body.Limit)).All(&keys)
	if err != nil {
		return err
	}

	ids := make([]string, len(keys))
	for i, key := range keys {
		ids[i] = key.GetString("userId")
	}
	users, err := e.App.FindRecordsByIds("users", slices.Compact(slices.Sorted(slices.Values(ids))))
	if err != nil {
		return err
	}
	owners := make(map[string]*core.Record, len(users))
	for _, u := range users {
		owners[u.Id] = u
	}
	data := make([]map[string]any, len(keys))
	for i, key := range keys {
		data[i] = presentAPIKey(key, owners[key.GetString("userId")])
	}
	return api.OK(e, map[string]any{
		"pagination": map[string]any{
			"offset":   body.Offset,
			"limit":    body.Limit,
			"nextPath": fmt.Sprintf("/api/apiKeys.list?limit=%d&offset=%d", body.Limit, body.Offset+body.Limit),
		},
		"data": data,
	})
}

func (h *handlers) apiKeysDelete(e *core.RequestEvent) error {
	actor, team := CurrentUser(e)
	var body struct {
		ID string `json:"id"`
	}
	if err := e.BindBody(&body); err != nil || body.ID == "" {
		return api.ValidationError("id: required")
	}
	err := e.App.RunInTransaction(func(tx core.App) error {
		key, err := tx.FindFirstRecordByFilter(apiKeysCollection, "id = {:id} && deletedAt = ''", dbx.Params{"id": body.ID})
		if errors.Is(err, sql.ErrNoRows) {
			return api.NotFoundError()
		}
		if err != nil {
			return err
		}
		owner, err := tx.FindRecordById("users", key.GetString("userId"))
		if err != nil || !canManageAPIKey(actor, owner, team) {
			return api.AuthorizationError()
		}
		key.Set("deletedAt", types.NowDateTime())
		return tx.Save(key)
	})
	if err != nil {
		return err
	}
	return api.OK(e, map[string]any{"success": true})
}

// presentAPIKey is presenters/apiKey.ts, with a minimal user.
func presentAPIKey(key, owner *core.Record) map[string]any {
	return map[string]any{
		"id":     key.Id,
		"userId": key.GetString("userId"),
		"user": map[string]any{
			"id":        owner.Id,
			"name":      owner.GetString("name"),
			"avatarUrl": owner.GetString("avatarUrl"),
			"role":      owner.GetString("role"),
		},
		"name":         key.GetString("name"),
		"scope":        apiKeyScope(key),
		"last4":        key.GetString("last4"),
		"createdAt":    key.GetDateTime("createdAt"),
		"updatedAt":    key.GetDateTime("updatedAt"),
		"expiresAt":    nullableDate(key.GetDateTime("expiresAt")),
		"lastActiveAt": nullableDate(key.GetDateTime("lastActiveAt")),
	}
}

func nullableDate(d types.DateTime) any {
	if d.IsZero() {
		return nil
	}
	return d
}

// membersCanCreateAPIKeys is the team's membersCanCreateApiKey preference,
// on unless turned off.
func membersCanCreateAPIKeys(team *core.Record) bool {
	var prefs map[string]any
	_ = team.UnmarshalJSONField("preferences", &prefs)
	allowed, ok := prefs["membersCanCreateApiKey"].(bool)
	return !ok || allowed
}

// canCreateAPIKey is the createApiKey policy on teams.
func canCreateAPIKey(actor, team *core.Record) bool {
	role := actor.GetString("role")
	return actor.GetString("teamId") == team.Id && role != "guest" &&
		(role == "admin" || membersCanCreateAPIKeys(team))
}

// canListUserAPIKeys is the listApiKeys policy on users: admins of the
// workspace and the user themself.
func canListUserAPIKeys(actor, owner *core.Record) bool {
	return owner.GetString("teamId") == actor.GetString("teamId") &&
		(actor.GetString("role") == "admin" || owner.Id == actor.Id)
}

// canManageAPIKey is the read, update and delete policy on API keys. team
// is the actor's workspace.
func canManageAPIKey(actor, owner, team *core.Record) bool {
	if owner.GetString("teamId") != actor.GetString("teamId") {
		return false
	}
	if actor.GetString("role") == "admin" {
		return true
	}
	if owner.Id != actor.Id {
		return false
	}
	return membersCanCreateAPIKeys(team)
}
