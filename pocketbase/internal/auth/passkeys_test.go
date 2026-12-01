package auth_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
)

var b64 = base64.RawURLEncoding

// authenticator is a virtual WebAuthn authenticator with one P-256 credential
// and "none" attestation.
type authenticator struct {
	key     *ecdsa.PrivateKey
	id      []byte
	aaguid  []byte
	counter uint32
}

func newAuthenticator(t *testing.T, aaguid string) *authenticator {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	raw := uuid.MustParse(aaguid)
	return &authenticator{key: key, id: id, aaguid: raw[:]}
}

// cborBytes is a CBOR byte string header and the bytes.
func cborBytes(b []byte) []byte {
	if len(b) < 24 {
		return append([]byte{0x40 | byte(len(b))}, b...)
	}
	if len(b) < 256 {
		return append([]byte{0x58, byte(len(b))}, b...)
	}
	return append([]byte{0x59, byte(len(b) >> 8), byte(len(b))}, b...)
}

func cborText(s string) []byte {
	return append([]byte{0x60 | byte(len(s))}, s...)
}

// coseKey is the credential's public key as a COSE EC2 key (ES256).
func (a *authenticator) coseKey() []byte {
	x := a.key.X.FillBytes(make([]byte, 32))
	y := a.key.Y.FillBytes(make([]byte, 32))
	out := []byte{0xa5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21}
	out = append(out, cborBytes(x)...)
	out = append(out, 0x22)
	return append(out, cborBytes(y)...)
}

func (a *authenticator) authData(rpID string, flags byte, attested bool) []byte {
	hash := sha256.Sum256([]byte(rpID))
	out := append(hash[:], flags)
	out = binary.BigEndian.AppendUint32(out, a.counter)
	if attested {
		out = append(out, a.aaguid...)
		out = binary.BigEndian.AppendUint16(out, uint16(len(a.id)))
		out = append(out, a.id...)
		out = append(out, a.coseKey()...)
	}
	return out
}

func clientData(kind, challenge, origin string) []byte {
	raw, _ := json.Marshal(map[string]string{"type": kind, "challenge": challenge, "origin": origin})
	return raw
}

// register answers registration options, as navigator.credentials.create.
func (a *authenticator) register(origin, challenge string) string {
	u, _ := url.Parse(origin)
	var att []byte
	att = append(att, 0xa3)
	att = append(att, cborText("fmt")...)
	att = append(att, cborText("none")...)
	att = append(att, cborText("attStmt")...)
	att = append(att, 0xa0)
	att = append(att, cborText("authData")...)
	att = append(att, cborBytes(a.authData(u.Hostname(), 0x45, true))...)
	return jsonString(map[string]any{
		"id":    b64.EncodeToString(a.id),
		"rawId": b64.EncodeToString(a.id),
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64.EncodeToString(clientData("webauthn.create", challenge, origin)),
			"attestationObject": b64.EncodeToString(att),
			"transports":        []string{"internal"},
		},
		"clientExtensionResults":  map[string]any{},
		"authenticatorAttachment": "platform",
	})
}

// assert answers authentication options, as navigator.credentials.get, in
// the form fields the login page posts.
func (a *authenticator) assert(t *testing.T, origin, challenge, challengeID string, userHandle []byte) url.Values {
	t.Helper()
	u, _ := url.Parse(origin)
	data := a.authData(u.Hostname(), 0x05, false)
	cd := clientData("webauthn.get", challenge, origin)
	cdHash := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, data...), cdHash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return url.Values{
		"id":                            {b64.EncodeToString(a.id)},
		"rawId":                         {b64.EncodeToString(a.id)},
		"type":                          {"public-key"},
		"response[authenticatorData]":   {b64.EncodeToString(data)},
		"response[clientDataJSON]":      {b64.EncodeToString(cd)},
		"response[signature]":           {b64.EncodeToString(sig)},
		"response[userHandle]":          {b64.EncodeToString(userHandle)},
		"authenticatorAttachment":       {"platform"},
		"clientExtensionResults[appid]": {"false"},
		"challengeId":                   {challengeID},
		"client":                        {"web"},
	}
}

// addPasskey registers the authenticator with the session token.
func (e *env) addPasskey(session string, a *authenticator) (int, map[string]any) {
	e.t.Helper()
	status, data := e.call(session, "/auth/passkeys.generateRegistrationOptions", "{}")
	if status != http.StatusOK {
		e.t.Fatalf("generateRegistrationOptions: %d %v", status, data)
	}
	options, _ := data["data"].(map[string]any)
	challenge, _ := options["challenge"].(string)
	return e.call(session, "/auth/passkeys.verifyRegistration", a.register(e.srv.URL, challenge))
}

// signInWithPasskey runs the sign-in ceremony and returns the answer.
func (b *browser) signInWithPasskey(a *authenticator, userHandle []byte) (*http.Response, map[string]any) {
	b.env.t.Helper()
	status, data := b.post("/auth/passkeys.generateAuthenticationOptions")
	if status != http.StatusOK {
		b.env.t.Fatalf("generateAuthenticationOptions: %d %v", status, data)
	}
	options, _ := data["data"].(map[string]any)
	challenge, _ := options["challenge"].(string)
	challengeID, _ := options["challengeId"].(string)
	return b.verifyPasskey(a.assert(b.env.t, b.env.srv.URL, challenge, challengeID, userHandle))
}

func (b *browser) verifyPasskey(form url.Values) (*http.Response, map[string]any) {
	b.env.t.Helper()
	res, err := b.PostForm(b.url("/auth/passkeys.verifyAuthentication"), form)
	_, data := decode(b.env.t, res, err)
	return res, data
}

func providerIDs(data map[string]any) string {
	inner, _ := data["data"].(map[string]any)
	list, _ := inner["providers"].([]any)
	var ids []string
	for _, p := range list {
		ids = append(ids, p.(map[string]any)["id"].(string))
	}
	return strings.Join(ids, ",")
}

const yubikey = "cb69481e-8ff7-4039-93ec-0a2729a154a8"

// setupPasskeys is setup served at localhost, since WebAuthn needs a
// domain rather than an IP address.
func setupPasskeys(t *testing.T) *env {
	e := setup(t, auth.Config{})
	e.srv.URL = strings.Replace(e.srv.URL, "127.0.0.1", "localhost", 1)
	return e
}

func TestPasskeys(t *testing.T) {
	e := setupPasskeys(t)
	ab := e.browser()
	ab.signIn(ada)
	session := ab.sessionToken()
	user := onlyRecord(t, e.app, "users", nil)
	handle, _ := b64.DecodeString(user.Id)

	if _, data := e.browser().post("/api/auth.config"); providerIDs(data) != "oidc" {
		t.Fatalf("expected no passkeys before one is added, got %s", providerIDs(data))
	}

	// Registration.
	a := newAuthenticator(t, yubikey)
	if status, data := e.addPasskey(session, a); status != http.StatusOK || data["data"].(map[string]any)["verified"] != true {
		t.Fatalf("verifyRegistration: %d %v", status, data)
	}
	passkey := onlyRecord(t, e.app, "user_passkeys", nil)
	if passkey.GetString("credentialId") != b64.EncodeToString(a.id) || passkey.GetString("aaguid") != yubikey ||
		passkey.GetString("userId") != user.Id || passkey.GetString("name") != "Passkey" {
		t.Fatalf("unexpected passkey %v", passkey.PublicExport())
	}

	// The challenge is spent, and a second passkey from the same kind of
	// authenticator is refused.
	if status, data := e.call(session, "/auth/passkeys.verifyRegistration", a.register(e.srv.URL, "x")); status != http.StatusBadRequest {
		t.Fatalf("expected a spent challenge to be refused, got %d %v", status, data)
	}
	if status, data := e.addPasskey(session, newAuthenticator(t, yubikey)); status != http.StatusBadRequest || data["message"] != "You already have a passkey on this device" {
		t.Fatalf("expected a duplicate authenticator to be refused, got %d %v", status, data)
	}

	// An API key cannot add passkeys.
	key := e.createKey(session, `{"name":"CI key"}`)
	if status, _ := e.call(key, "/auth/passkeys.generateRegistrationOptions", "{}"); status != http.StatusForbidden {
		t.Fatalf("expected an API key to be refused, got %d", status)
	}

	if _, data := e.browser().post("/api/auth.config"); providerIDs(data) != "oidc,passkeys" {
		t.Fatalf("expected passkeys to be offered, got %s", providerIDs(data))
	}

	// Sign-in.
	b := e.browser()
	a.counter = 1
	res, _ := b.signInWithPasskey(a, handle)
	if res.StatusCode != http.StatusFound || !strings.HasSuffix(res.Header.Get("Location"), "/home") {
		t.Fatalf("expected a redirect home, got %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	if status, data := b.info(); status != http.StatusOK || field(data, "user", "email") != "ada@acme.com" {
		t.Fatalf("expected Ada, got %d %v", status, data)
	}
	passkey, _ = e.app.FindRecordById("user_passkeys", passkey.Id)
	if passkey.GetInt("counter") != 1 || passkey.GetDateTime("lastActiveAt").IsZero() {
		t.Fatalf("expected the counter and lastActiveAt to be updated, got %v", passkey.PublicExport())
	}

	// A counter that did not increase, a bad signature and a forged
	// challenge are refused.
	failed := "Passkey authentication failed. Please try again."
	if res, data := e.browser().signInWithPasskey(a, handle); res.StatusCode != http.StatusBadRequest || data["message"] != failed {
		t.Fatalf("expected a repeated counter to be refused, got %d %v", res.StatusCode, data)
	}
	other := newAuthenticator(t, yubikey)
	other.id, other.counter = a.id, 2
	if res, data := e.browser().signInWithPasskey(other, handle); res.StatusCode != http.StatusBadRequest || data["message"] != failed {
		t.Fatalf("expected a bad signature to be refused, got %d %v", res.StatusCode, data)
	}
	a.counter = 3
	forged := a.assert(t, e.srv.URL, "Zm9yZ2Vk", "nope", handle)
	if res, data := e.browser().verifyPasskey(forged); res.StatusCode != http.StatusBadRequest ||
		data["message"] != "No authentication challenge found or challenge expired" {
		t.Fatalf("expected an unknown challenge to be refused, got %d %v", res.StatusCode, data)
	}

	// Managing passkeys.
	if _, data := e.call(session, "/api/passkeys.list", "{}"); len(data["data"].([]any)) != 1 {
		t.Fatalf("unexpected list %v", data)
	}
	if status, data := e.call(session, "/api/passkeys.update", `{"id":"`+passkey.Id+`","name":" Laptop "}`); status != http.StatusOK || field(data, "data", "name") != "Laptop" {
		t.Fatalf("passkeys.update: %d %v", status, data)
	}
	bb := e.browser()
	bb.signIn(identity{Sub: "bob-1", Email: "bob@acme.com", EmailVerified: true, Name: "Bob"})
	if status, _ := e.call(bb.sessionToken(), "/api/passkeys.delete", `{"id":"`+passkey.Id+`"}`); status != http.StatusForbidden {
		t.Fatalf("expected Bob to be refused, got %d", status)
	}

	// Turning passkeys off for the workspace stops sign-in and new passkeys.
	team := onlyRecord(t, e.app, "teams", nil)
	team.Set("passkeysEnabled", false)
	if err := e.app.Save(team); err != nil {
		t.Fatal(err)
	}
	a.counter = 4
	if res, data := e.browser().signInWithPasskey(a, handle); res.StatusCode != http.StatusForbidden {
		t.Fatalf("expected sign-in to be refused, got %d %v", res.StatusCode, data)
	}
	if status, _ := e.call(session, "/auth/passkeys.generateRegistrationOptions", "{}"); status != http.StatusForbidden {
		t.Fatalf("expected registration to be refused, got %d", status)
	}

	if status, _ := e.call(session, "/api/passkeys.delete", `{"id":"`+passkey.Id+`"}`); status != http.StatusOK {
		t.Fatalf("passkeys.delete: %d", status)
	}
	if n := count(t, e.app, "user_passkeys", nil); n != 0 {
		t.Fatalf("expected the passkey to be deleted, %d left", n)
	}
}

func TestPasskeyEntryPoint(t *testing.T) {
	e := setupPasskeys(t)
	for client, want := range map[string]string{"desktop": "desktop", "web": "web", "evil": "web"} {
		if got := e.browser().follow(e.srv.URL + "/auth/passkey?client=" + client); got != "/?method=passkey&client="+want {
			t.Fatalf("client %s: unexpected redirect %s", client, got)
		}
	}
}
