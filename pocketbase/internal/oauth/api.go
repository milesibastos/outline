package oauth

import (
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
	"github.com/milesibastos/outline/pocketbase/internal/present"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/service"
	"github.com/milesibastos/outline/pocketbase/records"
)

// This file ports server/routes/api/oauthClients and
// server/routes/api/oauthAuthentications.

// FindOrFetchClient finds a client by its public client_id for actor's
// workspace. Clients identified by a metadata document are only found once
// fetching their document is ported, so they are not found yet.
func FindOrFetchClient(app core.App, clientID string, _ *policy.Actor) (*Client, error) {
	if IsMetadataDocumentClientID(clientID) {
		return nil, nil
	}
	return FindClientByClientID(app, clientID)
}

const maxAPIRedirectURIs = 10

type handlers struct {
	deps service.Deps
}

func (h *handlers) routes() []service.Route {
	perHour := func(n int) *service.Limit { return &service.Limit{Requests: n, Window: time.Hour} }
	return []service.Route{
		{Name: "oauthClients.list", Fn: h.listClients, Role: policy.RoleAdmin},
		{Name: "oauthClients.info", Fn: h.clientInfo, Limit: perHour(100)},
		{Name: "oauthClients.create", Fn: h.createClient, Limit: perHour(5), Role: policy.RoleAdmin},
		{Name: "oauthClients.update", Fn: h.updateClient, Role: policy.RoleAdmin},
		{Name: "oauthClients.rotate_secret", Fn: h.rotateSecret, Limit: perHour(5), Role: policy.RoleAdmin},
		{Name: "oauthClients.delete", Fn: h.deleteClient, Role: policy.RoleAdmin},
		{Name: "oauthAuthentications.list", Fn: h.listAuthentications},
		{Name: "oauthAuthentications.delete", Fn: h.deleteAuthentications,
			Limit: &service.Limit{Requests: 25, Window: time.Minute}},
	}
}

// presentClient is presentOAuthClient for those who may update the client,
// with its secret when the credential may manage clients (hasManageScope),
// and presentPublishedOAuthClient for everyone else.
func (h *handlers) presentClient(r *service.Request, c Client) (map[string]any, error) {
	if !policy.CanOAuthClient(r.Actor, "update", c.Record) {
		return present.PublishedOAuthClient(c.Record), nil
	}
	return h.presentManaged(c, canManageClients(r))
}

// presentManaged is presentOAuthClient, with the decrypted secret when
// withSecret is set.
func (h *handlers) presentManaged(c Client, withSecret bool) (map[string]any, error) {
	secret := ""
	if withSecret {
		var err error
		if secret, err = c.Secret(h.deps.SecretKey); err != nil {
			return nil, err
		}
	}
	return present.OAuthClient(c.Record, secret), nil
}

// canManageClients is hasManageScope: whether the credential's scope covers
// managing clients. The user's ability is not enough to receive a secret,
// so a restricted credential cannot trade itself for a durable one.
func canManageClients(r *service.Request) bool {
	scope := auth.CurrentScope(r.E)
	if scope == nil {
		scope = []string{"*"}
	}
	return api.CanAccess("/api/oauthClients.update", scope)
}

func (h *handlers) listClients(r *service.Request, b api.Body) error {
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	if !policy.CanListOAuthClients(r.Actor) {
		return api.AuthorizationError()
	}
	where := dbx.NewExp("[[teamId]] = {:team} AND [[createdById]] != '' AND [[deletedAt]] = ''",
		dbx.Params{"team": r.Actor.TeamID()})

	var records []*core.Record
	err = r.E.App.RecordQuery(ClientsCollection).AndWhere(where).
		OrderBy("createdAt DESC", "rowid DESC").
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).
		All(&records)
	if err != nil {
		return err
	}
	var total int
	if err := r.E.App.RecordQuery(ClientsCollection).Select("count(*)").AndWhere(where).Row(&total); err != nil {
		return err
	}
	data := make([]map[string]any, len(records))
	for i, rec := range records {
		if data[i], err = h.presentClient(r, Client{rec}); err != nil {
			return err
		}
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Page(total),
		"data":       data,
		"policies":   policy.OAuthClientPolicies(r.Actor, records),
	})
}

func (h *handlers) clientInfo(r *service.Request, b api.Body) error {
	id, err := b.OptionalUUID("id")
	if err != nil {
		return err
	}
	clientID, err := b.String("clientId")
	if err != nil {
		return err
	}
	if len([]rune(clientID)) > MaxClientIDLength {
		return api.ValidationError("clientId: Too big: expected string to have <=%d characters", MaxClientIDLength)
	}
	redirectURI, err := b.String("redirectUri")
	if err != nil {
		return err
	}
	if id == "" && clientID == "" {
		return api.ValidationError("Either id or clientId is required")
	}

	var c *Client
	if clientID != "" {
		c, err = FindOrFetchClient(r.E.App, clientID, r.Actor)
	} else {
		c, err = FindClient(r.E.App, id)
	}
	if err != nil {
		return err
	}
	if c == nil {
		return api.NotFoundError()
	}
	if !policy.CanOAuthClient(r.Actor, "read", c.Record) {
		return api.AuthorizationError()
	}
	if redirectURI != "" && !IsRegisteredRedirectURI(c.RedirectURIs(), redirectURI) {
		return api.ValidationError("redirect_uri is invalid")
	}

	data, err := h.presentClient(r, *c)
	if err != nil {
		return err
	}
	policies := []policy.Policy{}
	if c.GetString("teamId") == r.Actor.TeamID() {
		policies = policy.OAuthClientPolicies(r.Actor, []*core.Record{c.Record})
	}
	return api.OK(r.E, map[string]any{"data": data, "policies": policies})
}

// clientInput reads the fields oauthClients.create and update accept. On
// update, fields left out are not changed.
func clientInput(b api.Body, create bool) (map[string]any, error) {
	// These fields are optional() or prefault() in the schemas, which
	// refuse null, unlike the nullish() ones below.
	for _, f := range []struct{ key, expected string }{
		{"clientType", "string"}, {"name", "string"}, {"redirectUris", "array"}, {"published", "boolean"},
	} {
		if b.IsNull(f.key) {
			return nil, api.ValidationError("%s: Invalid input: expected %s, received null", f.key, f.expected)
		}
	}

	data := map[string]any{}
	clientType, ok, err := b.OneOf("clientType", ClientConfidential, ClientPublic)
	if err != nil {
		return nil, api.ValidationError(`clientType: Invalid option: expected one of "confidential"|"public"`)
	}
	if ok {
		data["clientType"] = clientType
	} else if create {
		data["clientType"] = ClientConfidential
	}

	if create || b.Set("name") {
		name, err := b.Required("name")
		if err != nil {
			return nil, err
		}
		data["name"] = name
	}
	for _, key := range []string{"description", "developerName", "developerUrl", "avatarUrl"} {
		if !b.Has(key) {
			continue
		}
		value, err := b.String(key)
		if err != nil {
			return nil, err
		}
		data[key] = value
	}

	if create || b.Set("redirectUris") {
		uris, _, err := api.Get[[]string](b, "redirectUris")
		if err != nil {
			return nil, err
		}
		if err := checkAPIRedirectURIs(uris); err != nil {
			return nil, err
		}
		data["redirectUris"] = uris
	}

	published, ok, err := api.Get[bool](b, "published")
	if err != nil {
		return nil, err
	}
	if ok {
		data["published"] = published
	} else if create {
		data["published"] = false
	}
	return data, nil
}

// checkAPIRedirectURIs is the redirectUris schema of oauthClients.create and
// update: 1 to 10 URLs of at most MaxRedirectURILength characters.
func checkAPIRedirectURIs(uris []string) error {
	for i, u := range uris {
		if parsed, err := url.Parse(u); err != nil || !urlScheme.MatchString(u) || parsed.Scheme == "" {
			return api.ValidationError("%d: Invalid URL", i)
		}
	}
	switch {
	case len(uris) < 1:
		return api.ValidationError("redirectUris: At least one redirect uri is required")
	case len(uris) > maxAPIRedirectURIs:
		return api.ValidationError("redirectUris: A maximum of %d redirect uris are allowed", maxAPIRedirectURIs)
	}
	for _, u := range uris {
		if len([]rune(u)) > MaxRedirectURILength {
			return api.ValidationError("redirectUris: Redirect uri must be less than %d characters", MaxRedirectURILength)
		}
	}
	return nil
}

func (h *handlers) createClient(r *service.Request, b api.Body) error {
	data, err := clientInput(b, true)
	if err != nil {
		return err
	}
	if !policy.CanCreateOAuthClient(r.Actor) {
		return api.AuthorizationError()
	}
	data["teamId"] = r.Actor.TeamID()
	data["createdById"] = r.Actor.ID()
	c, _, err := NewClient(r.E.App, h.deps.SecretKey, data)
	if err != nil {
		return err
	}
	if err := r.E.App.SaveWithContext(r.Audited(reqctx.EventOptions{}), c.Record); err != nil {
		return err
	}
	return h.respondManaged(r, c)
}

// respondManaged answers with the client and its secret, after a change
// only an admin who manages it may make.
func (h *handlers) respondManaged(r *service.Request, c Client) error {
	data, err := h.presentManaged(c, true)
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{
		"data":     data,
		"policies": policy.OAuthClientPolicies(r.Actor, []*core.Record{c.Record}),
	})
}

// changeClient loads the client of the body's id in a transaction, checks
// the actor may take action on it, and saves it after change, audited with
// the event data.
func (h *handlers) changeClient(r *service.Request, b api.Body, action string, change func(c Client) (reqctx.EventOptions, error)) (Client, error) {
	id, err := b.UUID("id")
	if err != nil {
		return Client{}, err
	}
	var c *Client
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		if c, err = FindClient(tx, id); err != nil {
			return err
		}
		if c == nil {
			return api.NotFoundError()
		}
		if !policy.CanOAuthClient(r.Actor, action, c.Record) {
			return api.AuthorizationError()
		}
		opts, err := change(*c)
		if err != nil {
			return err
		}

		// Like Sequelize, a save that changes nothing writes nothing and
		// records no event.
		if !records.Changed(c.Record) {
			return nil
		}
		return tx.SaveWithContext(r.Audited(opts), c.Record)
	})
	if err != nil {
		return Client{}, err
	}
	return *c, nil
}

func (h *handlers) updateClient(r *service.Request, b api.Body) error {
	data, err := clientInput(b, false)
	if err != nil {
		return err
	}
	c, err := h.changeClient(r, b, "update", func(c Client) (reqctx.EventOptions, error) {
		c.Load(data)
		return reqctx.EventOptions{Data: map[string]any{"name": c.GetString("name")}}, nil
	})
	if err != nil {
		return err
	}
	return h.respondManaged(r, c)
}

func (h *handlers) rotateSecret(r *service.Request, b api.Body) error {
	c, err := h.changeClient(r, b, "update", func(c Client) (reqctx.EventOptions, error) {
		return reqctx.EventOptions{Data: map[string]any{"name": c.GetString("name"), "secretRotated": true}},
			c.RotateSecret(h.deps.SecretKey)
	})
	if err != nil {
		return err
	}
	return h.respondManaged(r, c)
}

func (h *handlers) deleteClient(r *service.Request, b api.Body) error {
	_, err := h.changeClient(r, b, "delete", func(c Client) (reqctx.EventOptions, error) {
		c.Set("deletedAt", types.NowDateTime())
		return reqctx.EventOptions{Name: "delete", Data: map[string]any{"name": c.GetString("name")}}, nil
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}

// listAuthentications lists the user's grants, one per client and scope,
// as the Node server's DISTINCT ON query: the grant with the oldest
// lastActiveAt (never active last), then the newest.
func (h *handlers) listAuthentications(r *service.Request, b api.Body) error {
	page, err := api.Paginate(r.E, b)
	if err != nil {
		return err
	}
	var records []*core.Record
	err = r.E.App.RecordQuery(AuthenticationsCollection).
		AndWhere(dbx.NewExp(`[[id]] IN (
			SELECT id FROM (
				SELECT oa.id, ROW_NUMBER() OVER (
					PARTITION BY oa.oauthClientId, json(oa.scope)
					ORDER BY oa.lastActiveAt = '', oa.lastActiveAt, oa.createdAt DESC
				) AS n
				FROM oauth_authentications oa
				INNER JOIN oauth_clients oc ON oc.id = oa.oauthClientId
				WHERE oa.userId = {:user} AND oa.deletedAt = ''
			) WHERE n = 1
		)`, dbx.Params{"user": r.Actor.ID()})).
		OrderBy("oauthClientId", "json([[scope]])").
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).
		All(&records)
	if err != nil {
		return err
	}
	ids := make([]string, len(records))
	for i, rec := range records {
		ids[i] = rec.GetString("oauthClientId")
	}
	clients, err := present.ByID(r.E.App, ClientsCollection, ids)
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(records))
	for i, rec := range records {
		data[i] = present.OAuthAuthentication(rec, clients[rec.GetString("oauthClientId")])
	}
	return api.OK(r.E, map[string]any{
		"pagination": page.Info(),
		"data":       data,
		"policies":   policy.OAuthAuthenticationPolicies(r.Actor, records),
	})
}

// deleteAuthentications revokes the user's grants to a client, or only
// those with exactly the given scope. The rows are matched when they are
// deleted, so a grant a token refresh writes meanwhile is revoked too.
func (h *handlers) deleteAuthentications(r *service.Request, b api.Body) error {
	// auth({ type: AuthenticationType.APP }): a token cannot revoke grants.
	if auth.CurrentAuthType(r.E) != auth.AuthTypeApp {
		return &api.Error{Status: http.StatusForbidden, ID: "authorization_error", Message: "Invalid authentication type"}
	}
	clientID, err := b.UUID("oauthClientId")
	if err != nil {
		return err
	}

	// scope is optional(), so null is refused rather than taken as every
	// scope.
	if b.IsNull("scope") {
		return api.ValidationError("scope: Invalid input: expected array, received null")
	}
	scope, hasScope, err := api.Get[[]string](b, "scope")
	if err != nil {
		return err
	}

	where := dbx.HashExp{"userId": r.Actor.ID(), "oauthClientId": clientID, "deletedAt": ""}
	err = r.E.App.RunInTransaction(func(tx core.App) error {
		q := tx.RecordQuery(AuthenticationsCollection).AndWhere(where)
		if hasScope {
			raw, _ := json.Marshal(scope)
			q = q.AndWhere(dbx.NewExp("json([[scope]]) = json({:scope})", dbx.Params{"scope": string(raw)}))
		}
		var records []*core.Record
		if err := q.All(&records); err != nil {
			return err
		}
		now := types.NowDateTime()
		for _, rec := range records {
			if !policy.CanOAuthAuthentication(r.Actor, "delete", rec) {
				return api.AuthorizationError()
			}
			rec.Set("deletedAt", now)
			if err := tx.SaveWithContext(r.Audited(reqctx.EventOptions{Name: "delete"}), rec); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return api.OK(r.E, map[string]any{"success": true})
}
