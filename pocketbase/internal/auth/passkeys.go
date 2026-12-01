package auth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/router"
	"github.com/pocketbase/pocketbase/tools/security"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/api"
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

const (
	passkeysCollection  = "user_passkeys"
	passkeyChallengeTTL = 5 * time.Minute
)

var b64 = base64.RawURLEncoding

// challenges keeps each WebAuthn ceremony between its options and verify
// requests, as the Node server keeps the challenge in Redis. The server is
// a single process, so memory is enough.
type challenges struct {
	mu sync.Mutex
	m  map[string]challenge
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
	for k, v := range c.m {
		if now.After(v.expires) {
			delete(c.m, k)
		}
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

func (h *handlers) registerPasskeys(r *router.Router[*core.RequestEvent], byIP func(*core.RequestEvent) string) {
	csrf := api.RequireCSRFToken(h.cfg.SecretKey, SessionCookie)
	g := r.Group("/auth").Bind(api.Envelope())
	g.POST("/passkeys.generateRegistrationOptions", h.passkeyRegistrationOptions).
		Bind(RequireUser(h.cfg), RequireAppSession(), csrf)
	g.POST("/passkeys.verifyRegistration", h.passkeyVerifyRegistration).
		Bind(RequireUser(h.cfg), RequireAppSession(), csrf)
	g.GET("/passkey", func(e *core.RequestEvent) error {
		client := "web"
		if e.Request.URL.Query().Get("client") == "desktop" {
			client = "desktop"
		}
		return e.Redirect(http.StatusFound, "/?method=passkey&client="+client)
	})
	limit := api.RateLimit(30, time.Minute, byIP)
	g.POST("/passkeys.generateAuthenticationOptions", h.passkeyAuthenticationOptions).Bind(limit, csrf)
	g.POST("/passkeys.verifyAuthentication", h.passkeyVerifyAuthentication).Bind(limit)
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
	scheme := requestScheme(e)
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
	exclude := make([]protocol.CredentialDescriptor, 0, len(existing))
	for _, p := range existing {
		if c, err := storedCredential(p); err == nil {
			exclude = append(exclude, c.Descriptor())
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
		webauthn.WithExclusions(exclude))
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

	err = e.App.RunInTransaction(func(tx core.App) error {
		passkey, err := tx.FindFirstRecordByData(passkeysCollection, "credentialId", credentialID)
		if err == nil {
			if passkey.GetString("userId") != user.Id {
				return api.ValidationError("Passkey already registered to another user")
			}
			passkey.Load(fields)
			return tx.Save(passkey)
		}

		if isUniqueAuthenticator(aaguid) {
			if _, err := tx.FindFirstRecordByFilter(passkeysCollection, "userId = {:user} && aaguid = {:aaguid}",
				dbx.Params{"user": user.Id, "aaguid": aaguid}); err == nil {
				return api.ValidationError("You already have a passkey on this device")
			}
		}
		collection, err := tx.FindCachedCollectionByNameOrId(passkeysCollection)
		if err != nil {
			return err
		}
		passkey = core.NewRecord(collection)
		passkey.Load(fields)
		passkey.Load(map[string]any{
			"userId":       user.Id,
			"credentialId": credentialID,
			"transports":   transports,
			"name":         passkeyName(aaguid, userAgent, transports),
		})
		return tx.Save(passkey)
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

	raw, err := json.Marshal(options.Response)
	if err != nil {
		return err
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	data["challengeId"] = challengeID
	return e.JSON(http.StatusOK, map[string]any{"data": data})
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
	if err := api.VerifyCSRFToken(e, h.cfg.SecretKey, SessionCookie); err != nil {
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
		return &api.Error{Status: http.StatusForbidden, ID: "authorization_error", Message: "Passkey authentication is not enabled for this team"}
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
	// As in the Node server, the passkey is found by its credential ID and
	// the user handle is not compared with the user's id, so passkeys keep
	// working if ids change when data is migrated.
	_, verified, err := rp.ValidatePasskeyLogin(func(_, handle []byte) (webauthn.User, error) {
		return &webauthnUser{id: handle, credentials: []webauthn.Credential{credential}}, nil
	}, *session, parsed)
	if err == nil && verified.Authenticator.CloneWarning {
		// @simplewebauthn/server refuses a counter that did not increase.
		err = errors.New("the signature counter did not increase")
	}
	if err != nil {
		e.App.Logger().Warn("Passkey authentication failed", "passkeyId", passkey.Id, "error", err)
		return api.ValidationError("Passkey authentication failed. Please try again.")
	}

	var account *core.Record
	err = e.App.RunInTransaction(func(tx core.App) error {
		// A raw update leaves updatedAt alone, as the Node server's silent save.
		_, err := tx.NonconcurrentDB().Update(passkeysCollection, dbx.Params{
			"counter":      verified.Authenticator.SignCount,
			"lastActiveAt": types.NowDateTime().String(),
		}, dbx.HashExp{"id": passkey.Id}).Execute()
		if err != nil {
			return err
		}
		if !team.GetDateTime("suspendedAt").IsZero() {
			return errTeamSuspended()
		}
		if !user.GetDateTime("suspendedAt").IsZero() {
			return errUserSuspended()
		}
		user.Load(signedInFields(e.RealIP()))
		if err := tx.Save(user); err != nil {
			return err
		}
		// A user from before accounts is linked to a new one.
		account, err = linkAccount(tx, user, Profile{
			Provider:  "passkeys",
			Email:     user.GetString("email"),
			Name:      user.GetString("name"),
			AvatarURL: user.GetString("avatarUrl"),
		})
		return err
	})
	if err != nil {
		var authErr *Error
		if errors.As(err, &authErr) {
			return apiError(e, authErr)
		}
		return err
	}
	return h.startSession(e, account, team, "passkeys")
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
			if b, err := strconv.ParseBool(v.(string)); err == nil {
				ext[k] = b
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
	g.POST("/passkeys.list", h.passkeysList).Bind(RequireAppSession())
	g.POST("/passkeys.update", h.passkeysUpdate).Bind(RequireAppSession())
	g.POST("/passkeys.delete", h.passkeysDelete).Bind(RequireAppSession())
}

func (h *handlers) passkeysList(e *core.RequestEvent) error {
	user, _ := CurrentUser(e)
	var body api.Pagination
	if err := e.BindBody(&body); err != nil {
		return api.ValidationError("Invalid request body")
	}
	if err := body.Check(); err != nil {
		return err
	}
	passkeys, err := e.App.FindRecordsByFilter(passkeysCollection, "userId = {:user}", "-createdAt",
		body.Limit, body.Offset, dbx.Params{"user": user.Id})
	if err != nil {
		return err
	}
	data := make([]map[string]any, len(passkeys))
	for i, p := range passkeys {
		data[i] = presentPasskey(p)
	}
	return api.OK(e, map[string]any{"pagination": body.Response("/api/passkeys.list"), "data": data})
}

func (h *handlers) passkeysUpdate(e *core.RequestEvent) error {
	user, _ := CurrentUser(e)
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
	var passkey *core.Record
	err := e.App.RunInTransaction(func(tx core.App) error {
		var err error
		if passkey, err = ownPasskey(tx, user, body.ID); err != nil {
			return err
		}
		passkey.Set("name", body.Name)
		return tx.Save(passkey)
	})
	if err != nil {
		return err
	}
	return api.OK(e, map[string]any{"data": presentPasskey(passkey)})
}

func (h *handlers) passkeysDelete(e *core.RequestEvent) error {
	user, _ := CurrentUser(e)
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
		return tx.Delete(passkey)
	})
	if err != nil {
		return err
	}
	return api.OK(e, map[string]any{"success": true})
}

// ownPasskey finds a passkey the user may read, update and delete: their own.
func ownPasskey(tx core.App, user *core.Record, id string) (*core.Record, error) {
	passkey, err := tx.FindRecordById(passkeysCollection, id)
	if err != nil {
		return nil, api.NotFoundError()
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
		"createdAt":    p.GetDateTime("createdAt"),
		"updatedAt":    p.GetDateTime("updatedAt"),
		"lastActiveAt": nullableDate(p.GetDateTime("lastActiveAt")),
		"name":         p.GetString("name"),
		"userAgent":    p.GetString("userAgent"),
		"aaguid":       p.GetString("aaguid"),
	}
}

// teamHasPasskeys reports whether a user of the workspace has a passkey,
// so the login page only offers passkeys when one can be used.
func teamHasPasskeys(app core.App, teamID string) (bool, error) {
	var n int
	err := app.DB().Select("count(*)").From(passkeysCollection).
		InnerJoin("users", dbx.NewExp("users.id = user_passkeys.userId AND users.deletedAt = ''")).
		Where(dbx.HashExp{"users.teamId": teamID}).
		Limit(1).
		Row(&n)
	return n > 0, err
}
