package auth_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
)

// outbox collects the emails the app sends instead of sending them.
type outbox struct {
	mu   sync.Mutex
	sent []*core.MailerEvent
}

func (o *outbox) last(t *testing.T) *core.MailerEvent {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.sent) == 0 {
		t.Fatal("expected an email")
	}
	return o.sent[len(o.sent)-1]
}

func (o *outbox) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.sent)
}

// enableEmail turns SMTP on and captures the emails sent.
func (e *env) enableEmail() *outbox {
	e.t.Helper()
	settings := e.app.Settings()
	settings.SMTP.Enabled = true
	settings.SMTP.Host = "smtp.example.com"
	settings.SMTP.Port = 587
	if err := e.app.Save(settings); err != nil {
		e.t.Fatal(err)
	}
	o := &outbox{}
	e.app.OnMailerSend().BindFunc(func(me *core.MailerEvent) error {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.sent = append(o.sent, me)
		return nil
	})
	return o
}

func (b *browser) postJSON(path, body string) (int, map[string]any) {
	b.env.t.Helper()
	res, err := b.Post(b.url(path), "application/json", strings.NewReader(body))
	if err != nil {
		b.env.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	data := map[string]any{}
	_ = json.Unmarshal(raw, &data)
	return res.StatusCode, data
}

var linkPattern = regexp.MustCompile(`https?://\S+/auth/email\.callback\?\S+`)

// openLink opens a sign-in link as a browser does: the page it gets posts
// the link back. It returns where the app sent the browser afterwards.
func (b *browser) openLink(link string) string {
	b.env.t.Helper()
	res, err := b.Get(link)
	if err != nil {
		b.env.t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(page), `name="follow" value="true"`) {
		b.env.t.Fatalf("expected a page that posts the link, got %d: %s", res.StatusCode, page)
	}
	u, _ := url.Parse(link)
	form := u.Query()
	form.Set("follow", "true")
	res, err = b.PostForm(b.url("/auth/email.callback"), form)
	if err != nil {
		b.env.t.Fatal(err)
	}
	res.Body.Close()
	return res.Header.Get("Location")
}

func TestEmailSignIn(t *testing.T) {
	e := setup(t, auth.Config{})
	box := e.enableEmail()
	e.browser().signIn(ada)
	team := onlyRecord(t, e.app, "teams", nil)

	// Bob is invited, so he has no provider to sign in with.
	users, _ := e.app.FindCollectionByNameOrId("users")
	bob := core.NewRecord(users)
	bob.Load(map[string]any{"teamId": team.Id, "email": "bob@acme.com", "name": "Bob", "role": "member", "jwtSecret": "bob-secret"})
	if err := e.app.Save(bob); err != nil {
		t.Fatal(err)
	}

	b := e.browser()
	if _, data := b.post("/api/auth.config"); !strings.Contains(jsonString(data), `"id":"email"`) {
		t.Fatalf("expected email in auth.config, got %v", data)
	}

	// Someone without a user gets the same answer and no email.
	if status, data := b.postJSON("/auth/email", `{"email":"nobody@acme.com"}`); status != 200 || data["success"] != true {
		t.Fatalf("unexpected answer %d %v", status, data)
	}
	if box.count() != 0 {
		t.Fatal("expected no email for an unknown address")
	}

	// A user with a provider is sent to it.
	if _, data := b.postJSON("/auth/email", `{"email":"ADA@acme.com"}`); !strings.HasSuffix(data["redirect"].(string), "/auth/oidc") {
		t.Fatalf("expected a redirect to OIDC, got %v", data)
	}

	if status, data := b.postJSON("/auth/email", `{"email":"bob@acme.com"}`); status != 200 || data["success"] != true {
		t.Fatalf("unexpected answer %d %v", status, data)
	}
	sent := box.last(t)
	if sent.Message.To[0].Address != "bob@acme.com" || sent.Message.Subject != "Magic Sign-in Link" {
		t.Fatalf("unexpected email to %v: %q", sent.Message.To, sent.Message.Subject)
	}
	link := linkPattern.FindString(sent.Message.Text)
	if link == "" {
		t.Fatalf("expected a link in %q", sent.Message.Text)
	}

	if loc := b.openLink(link); loc != "/home" {
		t.Fatalf("expected /home, got %q", loc)
	}
	if _, data := b.info(); field(data, "user", "email") != "bob@acme.com" {
		t.Fatalf("unexpected user: %v", data["user"])
	}
	// Bob now has an account, with his email verified by the link.
	if n := count(t, e.app, auth.AccountsCollection, dbx.HashExp{"email": "bob@acme.com", "verified": true}); n != 1 {
		t.Fatalf("expected a verified account for bob, got %d", n)
	}

	// The link works once.
	if loc := e.browser().openLink(link); !strings.HasPrefix(loc, "/?notice=auth-error&description=Token+has+already+been+used") {
		t.Fatalf("expected the link to be spent, got %q", loc)
	}

	// A forged token is refused. The callback allows five requests a
	// minute from an address, and opening a link takes two.
	res, err := e.browser().PostForm(e.srv.URL+"/auth/email.callback", url.Values{"token": {"abc"}, "follow": {"true"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if loc := res.Header.Get("Location"); !strings.HasPrefix(loc, "/?notice=auth-error") {
		t.Fatalf("expected a forged token to be refused, got %q", loc)
	}
	res, err = e.browser().PostForm(e.srv.URL+"/auth/email.callback", url.Values{"token": {"abc"}, "follow": {"true"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected the rate limit, got %d", res.StatusCode)
	}
}

func TestEmailSignInDisabled(t *testing.T) {
	e := setup(t, auth.Config{})
	e.browser().signIn(ada)

	// Without SMTP email sign-in is off.
	b := e.browser()
	if status, data := b.postJSON("/auth/email", `{"email":"ada@acme.com"}`); status != http.StatusForbidden || data["error"] != "authorization_error" {
		t.Fatalf("expected an authorization error, got %d %v", status, data)
	}
	if _, data := b.post("/api/auth.config"); strings.Contains(jsonString(data), `"id":"email"`) {
		t.Fatalf("expected no email in auth.config, got %v", data)
	}

	// Nor when the workspace turned guest sign-in off.
	e.enableEmail()
	team := onlyRecord(t, e.app, "teams", nil)
	team.Set("guestSignin", false)
	if err := e.app.Save(team); err != nil {
		t.Fatal(err)
	}
	if status, _ := b.postJSON("/auth/email", `{"email":"ada@acme.com"}`); status != http.StatusForbidden {
		t.Fatalf("expected an authorization error, got %d", status)
	}

	if status, data := b.postJSON("/auth/email", `{"email":"not an email"}`); status != http.StatusBadRequest {
		t.Fatalf("expected a validation error, got %d %v", status, data)
	}
}

func jsonString(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}
