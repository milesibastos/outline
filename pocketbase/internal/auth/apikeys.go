package auth

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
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
// has not expired. The session keeps the key's scope for authorize, and the
// key for set to mark it used. Database failures are returned as they are,
// not as an invalid key.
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
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errAuthentication("Invalid API key")
	}
	if err != nil {
		return nil, err
	}
	if expires := key.GetDateTime("expiresAt"); !expires.IsZero() && expires.Time().Before(time.Now()) {
		return nil, errAuthentication("API key is expired")
	}

	user, err := findLiveRecord(e.App, "users", key.GetString("userId"))
	if err != nil {
		return nil, err
	}
	team, err := findLiveRecord(e.App, "teams", user.GetString("teamId"))
	if err != nil {
		return nil, err
	}
	var account *core.Record
	if id := user.GetString("accountId"); id != "" {
		account, _ = e.App.FindRecordById(AccountsCollection, id)
	}
	return &session{user: user, team: team, account: account, authType: AuthTypeAPI, scope: apiKeyScope(key), apiKey: key}, nil
}

// findLiveRecord returns the record of an API key's user or workspace, or
// the invalid key error when it is missing or deleted.
func findLiveRecord(app core.App, collection, id string) (*core.Record, error) {
	r, err := app.FindRecordById(collection, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errAuthentication("Invalid API key")
	}
	if err != nil {
		return nil, err
	}
	if !r.GetDateTime("deletedAt").IsZero() {
		return nil, errAuthentication("Invalid API key")
	}
	return r, nil
}

// touchAPIKey records that a key was used. As in the Node server,
// lastActiveAt is kept to within five minutes, so API calls do not each
// write. A raw update leaves updatedAt alone.
func touchAPIKey(e *core.RequestEvent, key *core.Record) {
	if last := key.GetDateTime("lastActiveAt"); !last.IsZero() && time.Since(last.Time()) <= 5*time.Minute {
		return
	}
	_, err := e.App.NonconcurrentDB().Update(apiKeysCollection,
		dbx.Params{"lastActiveAt": types.NowDateTime().String()}, dbx.HashExp{"id": key.Id}).Execute()
	if err != nil {
		e.App.Logger().Warn("Could not update the API key's lastActiveAt", "id", key.Id, "error", err)
	}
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
	g := r.Group("/api").Bind(api.Envelope(), RequireUser(h.cfg))
	// Changes made with a session cookie need the CSRF token. apiKeys.list
	// only reads, so the web client sends it without one, as the Node
	// server's verifyCSRFToken allows.
	csrf := api.RequireCSRFToken(h.cfg.SecretKey, SessionCookie)
	byUser := func(e *core.RequestEvent) string {
		user, _ := CurrentUser(e)
		return user.Id
	}
	g.POST("/apiKeys.create", h.apiKeysCreate).Bind(csrf, RequireAppSession(), api.RateLimit(25, time.Minute, byUser))
	g.POST("/apiKeys.list", h.apiKeysList)
	g.POST("/apiKeys.delete", h.apiKeysDelete).Bind(csrf, RequireAppSession())
}

func (h *handlers) apiKeysCreate(e *core.RequestEvent) error {
	user, team := CurrentUser(e)
	var body struct {
		Name      string    `json:"name"`
		ExpiresAt string    `json:"expiresAt"`
		Scope     *[]string `json:"scope"`
	}
	if err := e.BindBody(&body); err != nil {
		return api.ValidationError("Invalid request body")
	}
	body.Name = strings.TrimSpace(body.Name)
	if n := len([]rune(body.Name)); n < 3 || n > 255 {
		return api.ValidationError("name: must be between 3 and 255 characters")
	}

	// types.DateTime reads a date it cannot parse as no date, which would
	// make a key that never expires, so the parsed date is checked.
	var expiresAt types.DateTime
	if body.ExpiresAt != "" {
		if expiresAt, _ = types.ParseDateTime(body.ExpiresAt); expiresAt.IsZero() {
			return api.ValidationError("expiresAt: Invalid date")
		}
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
		"expiresAt": expiresAt,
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

	// As in the Node server's pagination, limit and offset in the query
	// string, which nextPath carries, win over the body.
	if err := queryInt(e, "limit", &body.Limit); err != nil {
		return err
	}
	if err := queryInt(e, "offset", &body.Offset); err != nil {
		return err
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
		// dbx.Like escapes with backslashes but names no escape character,
		// which SQLite's LIKE needs, so "_" and "%" would never match.
		q = q.AndWhere(dbx.NewExp(`[[apiKeys.name]] LIKE {:query} ESCAPE '\'`,
			dbx.Params{"query": "%" + likeEscaper.Replace(body.Query) + "%"}))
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
	if err := e.BindBody(&body); err != nil {
		return api.ValidationError("Invalid request body")
	}
	id := strings.ToLower(body.ID)
	if len(id) != 36 || uuid.Validate(id) != nil {
		return api.ValidationError("id: must be a valid uuid")
	}
	err := e.App.RunInTransaction(func(tx core.App) error {
		key, err := tx.FindFirstRecordByFilter(apiKeysCollection, "id = {:id} && deletedAt = ''", dbx.Params{"id": id})

		// As in the Node server, whose delete policy refuses a missing key.
		if errors.Is(err, sql.ErrNoRows) {
			return api.AuthorizationError()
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
	// Keys made before hashing end like their secret, as ApiKey's afterFind
	// hook sets it.
	last4 := key.GetString("last4")
	if secret := key.GetString("secret"); secret != "" {
		last4 = secret[max(0, len(secret)-4):]
	}

	// PocketBase writes a nil slice as [], which would read as a key with
	// no access, so a key without a scope gets null.
	var scope any
	if s := apiKeyScope(key); s != nil {
		scope = s
	}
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
		"scope":        scope,
		"last4":        last4,
		"createdAt":    isoDate(key.GetDateTime("createdAt")),
		"updatedAt":    isoDate(key.GetDateTime("updatedAt")),
		"expiresAt":    isoDate(key.GetDateTime("expiresAt")),
		"lastActiveAt": isoDate(key.GetDateTime("lastActiveAt")),
	}
}

// isoDate writes d as the Node server does (Date.toJSON), or nil when it is
// empty. PocketBase's own format has a space in place of the "T", which
// some browsers cannot parse.
func isoDate(d types.DateTime) any {
	if d.IsZero() {
		return nil
	}
	return d.Time().UTC().Format("2006-01-02T15:04:05.000Z")
}

// likeEscaper escapes LIKE's wildcards for ESCAPE '\'.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// queryInt reads a pagination parameter from the query string into dst,
// leaving dst as it is when the parameter is absent.
func queryInt(e *core.RequestEvent, name string, dst *int) error {
	raw := e.Request.URL.Query().Get(name)
	if raw == "" {
		return nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return api.InvalidRequestError(fmt.Sprintf("Pagination %s must be a valid number", name))
	}
	*dst = n
	return nil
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
