package auth

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/reqctx"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
	"github.com/milesibastos/outline/pocketbase/records"
)

// Passkeys, a port of plugins/passkeys/server:
//
//	POST /auth/passkeys.generateRegistrationOptions   start adding a passkey
//	POST /auth/passkeys.verifyRegistration            save the new passkey
//	GET  /auth/passkey                                desktop entry point
//	POST /auth/passkeys.generateAuthenticationOptions start signing in
//	POST /auth/passkeys.verifyAuthentication          sign in (a form post)
//	POST /api/passkeys.list, passkeys.update, passkeys.delete
//
// A passkey's credential ID and public key (COSE) are stored base64url
// encoded without padding. Sign-in is offered when the workspace has
// passkeysEnabled and at least one passkey.

// Audited are the collections whose writes this package records as events
// (UserPasskey's createWithCtx, updateWithCtx and destroyWithCtx), for
// events.Register.
var Audited = []string{passkeysCollection}

const (
	passkeysCollection  = "user_passkeys"
	passkeyChallengeTTL = 5 * time.Minute
)

var b64 = base64.RawURLEncoding

// errCounterNotIncreased refuses an assertion whose signature counter did
// not increase, which can mean the authenticator was cloned.
var errCounterNotIncreased = errors.New("the signature counter did not increase")

// challenges keeps each WebAuthn ceremony between its options and verify
// requests, as the Node server keeps the challenge in Redis. The server is
// a single process, so memory is enough.
type challenges struct {
	mu        sync.Mutex
	m         map[string]challenge
	lastSweep time.Time
}

type challenge struct {
	session *webauthn.SessionData
	expires time.Time
}

func (c *challenges) put(key string, session *webauthn.SessionData) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.m == nil {
		c.m = map[string]challenge{}
	}

	// take refuses expired entries, so they are only swept once per TTL.
	if now.Sub(c.lastSweep) >= passkeyChallengeTTL {
		for k, v := range c.m {
			if now.After(v.expires) {
				delete(c.m, k)
			}
		}
		c.lastSweep = now
	}
	c.m[key] = challenge{session, now.Add(passkeyChallengeTTL)}
}

// take returns the ceremony and forgets it, so a challenge is only used
// once, or nil when there is none or it expired.
func (c *challenges) take(key string) *webauthn.SessionData {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[key]
	delete(c.m, key)
	if !ok || time.Now().After(v.expires) {
		return nil
	}
	return v.session
}

// webauthnUser is a user as go-webauthn sees it.
type webauthnUser struct {
	id          []byte
	name        string
	credentials []webauthn.Credential
}

func (u *webauthnUser) WebAuthnID() []byte                         { return u.id }
func (u *webauthnUser) WebAuthnName() string                       { return u.name }
func (u *webauthnUser) WebAuthnDisplayName() string                { return u.name }
func (u *webauthnUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

// userHandle is the WebAuthn user ID of a user: the id read as base64url,
// as isoBase64URL.toBuffer(user.id) in the Node server.
func userHandle(id string) []byte {
	if b, err := b64.DecodeString(id); err == nil {
		return b
	}
	return []byte(id)
}

func (h *handlers) registerPasskeys(r *router.Router[*core.RequestEvent], identify func(*core.RequestEvent) []string) {
	csrf := api.RequireCSRFToken(h.cfg.SecretKey, SessionCookie)
	g := r.Group("/auth").Bind(api.Envelope())
	registration := g.Group("/passkeys.").Bind(RequireUser(h.cfg), RequireAppSession(), csrf)
	registration.POST("generateRegistrationOptions", h.passkeyRegistrationOptions)
	registration.POST("verifyRegistration", h.passkeyVerifyRegistration)
	g.GET("/passkey", func(e *core.RequestEvent) error {
		client := "web"
		if e.Request.URL.Query().Get("client") == "desktop" {
			client = "desktop"
		}
		return e.Redirect(http.StatusFound, "/?method=passkey&client="+client)
	})
	limit := api.RateLimit(30, time.Minute, identify)
	g.POST("/passkeys.generateAuthenticationOptions", h.passkeyAuthenticationOptions).Bind(limit, csrf)
	g.POST("/passkeys.verifyAuthentication", h.passkeyVerifyAuthentication).Bind(limit, csrf)
}

// relyingParty is the WebAuthn relying party for the request's host.
func (h *handlers) relyingParty(e *core.RequestEvent) (*webauthn.WebAuthn, error) {
	return webauthn.New(&webauthn.Config{
		RPID:          requestHost(e),
		RPDisplayName: h.cfg.AppName,
		RPOrigins:     []string{expectedOrigin(e)},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementPreferred,
			UserVerification: protocol.VerificationPreferred,
		},

		// As @simplewebauthn/server, which ignores extension outputs.
		ExtensionsUnsolicitedOutputPolicy: protocol.UnsolicitedOutputPolicyIgnore,
	})
}

// expectedOrigin is getExpectedOrigin in the Node server: the request's
// origin, with the port from X-Forwarded-Port behind a proxy.
func expectedOrigin(e *core.RequestEvent) string {
	scheme := api.RequestScheme(e)
	host := e.Request.Host
	if port := e.Request.Header.Get("X-Forwarded-Port"); port != "" {
		host = requestHost(e)
		if !(scheme == "https" && port == "443" || scheme == "http" && port == "80") {
			host = net.JoinHostPort(host, port)
		}
	}
	return scheme + "://" + host
}

// canCreatePasskey is the createUserPasskey policy.
func canCreatePasskey(user, team *core.Record) bool {
	return user.GetString("teamId") == team.Id && team.GetBool("passkeysEnabled")
}

func (h *handlers) passkeyRegistrationOptions(e *core.RequestEvent) error {
	user, team := CurrentUser(e)
	if !canCreatePasskey(user, team) {
		return api.AuthorizationError()
	}
	existing, err := e.App.FindAllRecords(passkeysCollection, dbx.HashExp{"userId": user.Id})
	if err != nil {
		return err
	}
	var credentials webauthn.Credentials
	for _, p := range existing {
		if c, err := storedCredential(p); err == nil {
			credentials = append(credentials, c)
		}
	}

	rp, err := h.relyingParty(e)
	if err != nil {
		return err
	}
	name := user.GetString("email")
	if name == "" {
		name = user.GetString("name")
	}
	options, session, err := rp.BeginRegistration(&webauthnUser{id: userHandle(user.Id), name: name},
		webauthn.WithExclusions(credentials.CredentialDescriptors()))
	if err != nil {
		return err
	}
	h.challenges.put("registration:"+user.Id, session)
	return e.JSON(http.StatusOK, map[string]any{"data": options.Response})
}

func (h *handlers) passkeyVerifyRegistration(e *core.RequestEvent) error {
	user, team := CurrentUser(e)
	if !canCreatePasskey(user, team) {
		return api.AuthorizationError()
	}

	// Consumed before verifying, so a challenge is only ever used once.
	session := h.challenges.take("registration:" + user.Id)
	if session == nil {
		return api.ValidationError("No registration challenge found or challenge expired")
	}
	parsed, err := protocol.ParseCredentialCreationResponseBody(io.LimitReader(e.Request.Body, 1<<20))
	if err != nil {
		return api.ValidationError("%s", protocolMessage(err))
	}
	rp, err := h.relyingParty(e)
	if err != nil {
		return err
	}
	credential, err := rp.CreateCredential(&webauthnUser{id: userHandle(user.Id)}, *session, parsed)
	if err != nil {
		e.App.Logger().Warn("Passkey registration failed", "userId", user.Id, "error", err)
		return api.ValidationError("%s", protocolMessage(err))
	}

	credentialID := b64.EncodeToString(credential.ID)
	aaguid := formatAAGUID(credential.Authenticator.AAGUID)
	userAgent := e.Request.UserAgent()
	transports := make([]string, len(parsed.Response.Transports))
	for i, t := range parsed.Response.Transports {
		transports[i] = string(t)
	}
	fields := map[string]any{
		"credentialPublicKey": b64.EncodeToString(credential.PublicKey),
		"counter":             credential.Authenticator.SignCount,
		"userAgent":           userAgent,
		"aaguid":              aaguid,
	}
	newFields := map[string]any{
		"userId":       user.Id,
		"credentialId": credentialID,
		"transports":   transports,
		"name":         passkeyName(aaguid, userAgent, transports),
	}
	maps.Copy(newFields, fields)

	err = e.App.RunInTransaction(func(tx core.App) error {
		passkey, err := tx.FindFirstRecordByData(passkeysCollection, "credentialId", credentialID)
		if err == nil {
			if passkey.GetString("userId") != user.Id {
				return api.ValidationError("Passkey already registered to another user")
			}
			passkey.Load(fields)
			return tx.WithContext(audited(e, user, team, nil)).Save(passkey)
		}

		if isUniqueAuthenticator(aaguid) {
			if _, err := tx.FindFirstRecordByFilter(passkeysCollection, "userId = {:user} && aaguid = {:aaguid}",
				dbx.Params{"user": user.Id, "aaguid": aaguid}); err == nil {
				return api.ValidationError("You already have a passkey on this device")
			}
		}
		if passkey, err = records.NewIn(tx, passkeysCollection); err != nil {
			return err
		}
		passkey.Load(newFields)
		return tx.WithContext(audited(e, user, team, nil)).Save(passkey)
	})
	if err != nil {
		return err
	}
	return e.JSON(http.StatusOK, map[string]any{"data": map[string]any{"verified": true}})
}

func (h *handlers) passkeyAuthenticationOptions(e *core.RequestEvent) error {
	rp, err := h.relyingParty(e)
	if err != nil {
		return err
	}
	options, session, err := rp.BeginDiscoverableLogin()
	if err != nil {
		return err
	}
	challengeID := security.RandomStringWithAlphabet(64, "0123456789abcdef")
	h.challenges.put("authentication:"+challengeID, session)

	return e.JSON(http.StatusOK, map[string]any{"data": struct {
		protocol.PublicKeyCredentialRequestOptions
		ChallengeID string `json:"challengeId"`
	}{options.Response, challengeID}})
}

// passkeyVerifyAuthentication signs in with a passkey. The login page posts
// the WebAuthn response as a form, with nested fields flattened as
// response[clientDataJSON], so the browser follows the redirect and keeps
// the session cookie.
func (h *handlers) passkeyVerifyAuthentication(e *core.RequestEvent) error {
	body, err := passkeyAuthenticationBody(e)
	if err != nil {
		return err
	}
	challengeID, _ := body["challengeId"].(string)
	session := h.challenges.take("authentication:" + challengeID)
	if session == nil {
		return api.ValidationError("No authentication challenge found or challenge expired")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(raw)
	if err != nil {
		return api.ValidationError("%s", protocolMessage(err))
	}

	notFound := api.ValidationError("Passkey not found. It may have been removed or registered on a different account.")
	passkey, err := e.App.FindFirstRecordByData(passkeysCollection, "credentialId", parsed.ID)
	if err != nil {
		return notFound
	}
	user, err := e.App.FindRecordById("users", passkey.GetString("userId"))
	if err != nil || !user.GetDateTime("deletedAt").IsZero() {
		return notFound
	}
	team, err := e.App.FindRecordById("teams", user.GetString("teamId"))
	if err != nil || !team.GetDateTime("deletedAt").IsZero() {
		return notFound
	}
	if !team.GetBool("passkeysEnabled") {
		return errAuthorization("Passkey authentication is not enabled for this team")
	}

	credential, err := storedCredential(passkey)
	if err != nil {
		return err
	}

	// Backup eligibility is not stored, so it is taken from the response.
	credential.Flags.BackupEligible = parsed.Response.AuthenticatorData.Flags.HasBackupEligible()

	rp, err := h.relyingParty(e)
	if err != nil {
		return err
	}
	failed := api.ValidationError("Passkey authentication failed. Please try again.")

	// As in the Node server, the passkey is found by its credential ID and
	// the user handle is not compared with the user's id, so passkeys keep
	// working if ids change when data is migrated.
	verified, err := rp.ValidateDiscoverableLogin(func(_, handle []byte) (webauthn.User, error) {
		return &webauthnUser{id: handle, credentials: []webauthn.Credential{credential}}, nil
	}, *session, parsed)
	if err == nil && verified.Authenticator.CloneWarning {
		// @simplewebauthn/server refuses a counter that did not increase.
		err = errCounterNotIncreased
	}
	if err != nil {
		e.App.Logger().Warn("Passkey authentication failed", "passkeyId", passkey.Id, "error", err)
		return failed
	}

	var account *core.Record
	err = e.App.RunInTransaction(func(tx core.App) error {
		// Read again in the transaction, so the sign-in neither checks nor
		// saves a user or workspace changed since they were read above.
		var err error
		if user, err = tx.FindRecordById("users", user.Id); err != nil || !user.GetDateTime("deletedAt").IsZero() {
			return notFound
		}
		if team, err = tx.FindRecordById("teams", team.Id); err != nil || !team.GetDateTime("deletedAt").IsZero() {
			return notFound
		}

		// The counter must still be below the new one, so of two sign-ins
		// verified against the same stored counter only the first counts. A
		// raw update leaves updatedAt alone, as the Node server's silent save.
		signCount := verified.Authenticator.SignCount
		res, err := tx.NonconcurrentDB().Update(passkeysCollection, dbx.Params{
			"counter":      signCount,
			"lastActiveAt": types.NowDateTime().String(),
		}, dbx.And(
			dbx.HashExp{"id": passkey.Id},
			dbx.NewExp("([[counter]] < {:signCount} OR ([[counter]] = 0 AND {:signCount} = 0))",
				dbx.Params{"signCount": signCount}),
		)).Execute()
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			e.App.Logger().Warn("Passkey authentication failed", "passkeyId", passkey.Id, "error", errCounterNotIncreased)
			return failed
		}
		account, err = signInUser(tx, h.cfg, publisherOf(h.queue), user, team, e.RealIP(), "passkeys", false)
		return err
	})
	if err != nil {
		// A sign-in refused for the user, such as a suspended one, returns to
		// the login page with a notice, as the Node server's signIn redirects.
		var authErr *Error
		if errors.As(err, &authErr) {
			return h.fail(e, authErr)
		}
		return err
	}

	// Revoke the session if the user also has SSO and lost access there.
	h.scheduleSSOValidation(e.App, user.Id)
	return h.startSession(e, account, user, team, "passkeys")
}

// passkeyAuthenticationBody reads a JSON body, or rebuilds the object a
// form flattened with bracket names.
func passkeyAuthenticationBody(e *core.RequestEvent) (map[string]any, error) {
	body := map[string]any{}
	if t, _, _ := mime.ParseMediaType(e.Request.Header.Get("Content-Type")); t == "application/json" {
		if err := json.NewDecoder(io.LimitReader(e.Request.Body, 1<<20)).Decode(&body); err != nil {
			return nil, api.ValidationError("Invalid request body")
		}
		return body, nil
	}
	if err := e.Request.ParseForm(); err != nil {
		return nil, api.ValidationError("Invalid request body")
	}
	for key, values := range e.Request.PostForm {
		setFormField(body, key, values[0])
	}

	// Form posts send booleans as "true" or "false".
	if ext, ok := body["clientExtensionResults"].(map[string]any); ok {
		for k, v := range ext {
			if s, ok := v.(string); ok {
				if b, err := strconv.ParseBool(s); err == nil {
					ext[k] = b
				}
			}
		}
	}
	return body, nil
}

// setFormField sets a field such as response[clientDataJSON] in body.
func setFormField(body map[string]any, key, value string) {
	path := strings.Split(strings.ReplaceAll(key, "]", ""), "[")
	for _, name := range path[:len(path)-1] {
		child, ok := body[name].(map[string]any)
		if !ok {
			child = map[string]any{}
			body[name] = child
		}
		body = child
	}
	body[path[len(path)-1]] = value
}

// storedCredential is a passkey record as go-webauthn's credential.
func storedCredential(passkey *core.Record) (webauthn.Credential, error) {
	id, err := b64.DecodeString(passkey.GetString("credentialId"))
	if err != nil {
		return webauthn.Credential{}, err
	}
	key, err := b64.DecodeString(passkey.GetString("credentialPublicKey"))
	if err != nil {
		return webauthn.Credential{}, err
	}
	var transports []protocol.AuthenticatorTransport
	_ = passkey.UnmarshalJSONField("transports", &transports)
	return webauthn.Credential{
		ID:            id,
		PublicKey:     key,
		Transport:     transports,
		Authenticator: webauthn.Authenticator{SignCount: uint32(passkey.GetInt("counter"))},
	}, nil
}

// formatAAGUID writes an AAGUID as a UUID, all zeros when there is none.
func formatAAGUID(b []byte) string {
	id, err := uuid.FromBytes(b)
	if err != nil {
		return uuid.Nil.String()
	}
	return id.String()
}

// isUniqueAuthenticator is isUniqueAuthenticator in the Node server: a user
// may only register one passkey from an authenticator with this AAGUID.
// Chromium's authenticator, also used by the desktop app, reports the same
// AAGUID on every device.
func isUniqueAuthenticator(aaguid string) bool {
	return aaguid != "" && aaguid != uuid.Nil.String() && aaguid != aaguidChromiumBrowser
}

// protocolMessage is the message of a go-webauthn error, with its details.
func protocolMessage(err error) string {
	var pe *protocol.Error
	if errors.As(err, &pe) && pe.Details != "" {
		return pe.Details
	}
	return err.Error()
}

func (h *handlers) registerPasskeyAPI(g *router.RouterGroup[*core.RequestEvent]) {
	csrf := api.RequireCSRFToken(h.cfg.SecretKey, SessionCookie)
	passkeys := g.Group("/passkeys.").Bind(RequireAppSession())
	passkeys.POST("list", h.passkeysList)
	passkeys.POST("update", h.passkeysUpdate).Bind(csrf)
	passkeys.POST("delete", h.passkeysDelete).Bind(csrf)
}

func (h *handlers) passkeysList(e *core.RequestEvent) error {
	user, _ := CurrentUser(e)
	b, err := api.ReadBody(e)
	if err != nil {
		return err
	}
	page, err := api.Paginate(e, b)
	if err != nil {
		return err
	}
	var passkeys []*core.Record

	// Passkeys made within the same millisecond keep the order they were
	// made in, so pages neither repeat nor skip one.
	err = e.App.RecordQuery(passkeysCollection).
		AndWhere(dbx.HashExp{"userId": user.Id}).
		OrderBy("[[createdAt]] DESC", "[[rowid]] DESC").
		Offset(int64(page.Offset)).Limit(int64(page.Limit)).
		All(&passkeys)
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(passkeys))
	for i, p := range passkeys {
		data[i] = presentPasskey(p)
	}
	return api.OK(e, map[string]any{"pagination": page.Info(), "data": data})
}

func (h *handlers) passkeysUpdate(e *core.RequestEvent) error {
	user, team := CurrentUser(e)
	var body struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := e.BindBody(&body); err != nil || body.ID == "" {
		return api.ValidationError("id: required")
	}
	body.Name = strings.TrimSpace(body.Name)
	if n := len([]rune(body.Name)); n < 1 || n > 255 {
		return api.ValidationError("name: must be between 1 and 255 characters")
	}
	if urls.ContainsURL(body.Name) {
		return api.ValidationError("name: must not contain a URL")
	}
	var passkey *core.Record
	err := e.App.RunInTransaction(func(tx core.App) error {
		var err error
		if passkey, err = ownPasskey(tx, user, body.ID); err != nil {
			return err
		}
		passkey.Set("name", body.Name)
		return tx.WithContext(audited(e, user, team, nil)).Save(passkey)
	})
	if err != nil {
		return err
	}
	return api.OK(e, map[string]any{"data": presentPasskey(passkey)})
}

func (h *handlers) passkeysDelete(e *core.RequestEvent) error {
	user, team := CurrentUser(e)
	var body struct {
		ID string `json:"id"`
	}
	if err := e.BindBody(&body); err != nil || body.ID == "" {
		return api.ValidationError("id: required")
	}
	err := e.App.RunInTransaction(func(tx core.App) error {
		passkey, err := ownPasskey(tx, user, body.ID)
		if err != nil {
			return err
		}
		return tx.WithContext(audited(e, user, team, map[string]any{"name": passkey.GetString("name")})).Delete(passkey)
	})
	if err != nil {
		return err
	}
	return api.OK(e, map[string]any{"success": true})
}

// audited is the context of a passkey write by the signed-in user, so the
// events hooks record it with data.
func audited(e *core.RequestEvent, user, team *core.Record, data map[string]any) context.Context {
	actor := reqctx.Actor{UserID: user.Id, TeamID: team.Id, AuthType: CurrentAuthType(e), IP: e.RealIP()}
	return reqctx.WithEvent(reqctx.WithActor(e.Request.Context(), actor), reqctx.EventOptions{Data: data})
}

// ownPasskey finds a passkey the user may read, update and delete: their own.
func ownPasskey(tx core.App, user *core.Record, id string) (*core.Record, error) {
	id = strings.ToLower(id)
	if len(id) != 36 || uuid.Validate(id) != nil {
		return nil, api.ValidationError("id: must be a valid uuid")
	}
	passkey, err := tx.FindRecordById(passkeysCollection, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, api.NotFoundError()
	}
	if err != nil {
		return nil, err
	}
	if passkey.GetString("userId") != user.Id {
		return nil, api.AuthorizationError()
	}
	return passkey, nil
}

// presentPasskey is presenters/userPasskey.ts.
func presentPasskey(p *core.Record) map[string]any {
	return map[string]any{
		"id":           p.Id,
		"createdAt":    isoDate(p.GetDateTime("createdAt")),
		"updatedAt":    isoDate(p.GetDateTime("updatedAt")),
		"lastActiveAt": isoDate(p.GetDateTime("lastActiveAt")),
		"name":         p.GetString("name"),
		"userAgent":    p.GetString("userAgent"),
		"aaguid":       p.GetString("aaguid"),
	}
}

// teamHasPasskeys reports whether a user of the workspace has a passkey,
// so the login page only offers passkeys when one can be used.
func teamHasPasskeys(app core.App, teamID string) (bool, error) {
	var found bool
	err := app.DB().NewQuery("SELECT EXISTS (SELECT 1 FROM user_passkeys " +
		"JOIN users ON users.id = user_passkeys.userId AND users.deletedAt = '' " +
		"WHERE users.teamId = {:team})").
		Bind(dbx.Params{"team": teamID}).
		Row(&found)
	return found, err
}
