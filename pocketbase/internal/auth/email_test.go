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
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
)

// outbox collects the emails the app sends instead of sending them.
type outbox struct {
	mu   sync.Mutex
	sent []*core.MailerEvent
	read int
}

// next waits for the next email the test has not read yet, as they are sent
// in the background. Reading them in order means a test cannot take an
// earlier email for the one it just caused. Each email is sent from its own
// goroutine, so they come out in the order they arrive: a test reads one
// email before it causes the next.
func (o *outbox) next(t *testing.T) *core.MailerEvent {
	t.Helper()
	for range 100 {
		o.mu.Lock()
		if o.read < len(o.sent) {
			sent := o.sent[o.read]
			o.read++
			o.mu.Unlock()
			return sent
		}
		o.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected an email")
	return nil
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

	// Emails are queued, as the server does.
	q := jobs.New(e.app, jobs.Config{PollInterval: 10 * time.Millisecond})
	mail.Register(e.app, q)
	if err := q.Start(); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(q.Stop)
	o := &outbox{}
	e.app.OnMailerSend().BindFunc(func(me *core.MailerEvent) error {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.sent = append(o.sent, me)
		return nil
	})

	// An email the test did not read was not expected, such as one sent in
	// the background after a check that none was.
	e.t.Cleanup(func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		for _, me := range o.sent[o.read:] {
			e.t.Errorf("unexpected email to %v: %q", me.Message.To, me.Message.Subject)
		}
	})
	return o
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
	e.addInvitedBob(team.Id)

	b := e.browser()
	if _, data := b.post("/api/auth.config"); !strings.Contains(jsonString(data), `"id":"email"`) {
		t.Fatalf("expected email in auth.config, got %v", data)
	}

	// Someone without a user gets the same answer and no email. An email
	// sent in the background may arrive after this check: it is then the
	// next one read, or one left unread when the test ends.
	if status, data := b.postBody("/auth/email", `{"email":"nobody@acme.com"}`); status != 200 || data["success"] != true {
		t.Fatalf("unexpected answer %d %v", status, data)
	}
	if box.count() != 0 {
		t.Fatal("expected no email for an unknown address")
	}

	// A user with a provider is sent to it.
	_, data := b.postBody("/auth/email", `{"email":"ADA@acme.com"}`)
	if redirect, _ := data["redirect"].(string); !strings.HasSuffix(redirect, "/auth/oidc") {
		t.Fatalf("expected a redirect to OIDC, got %v", data)
	}

	if status, data := b.postBody("/auth/email", `{"email":"bob@acme.com"}`); status != 200 || data["success"] != true {
		t.Fatalf("unexpected answer %d %v", status, data)
	}
	sent := box.next(t)
	if len(sent.Message.To) != 1 || sent.Message.To[0].Address != "bob@acme.com" || sent.Message.Subject != "Magic Sign-in Link" {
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
	forged := func() *http.Response {
		return e.browser().postCallback(url.Values{"token": {"abc"}})
	}
	if loc := forged().Header.Get("Location"); !strings.HasPrefix(loc, "/?notice=auth-error") {
		t.Fatalf("expected a forged token to be refused, got %q", loc)
	}
	if status := forged().StatusCode; status != http.StatusTooManyRequests {
		t.Fatalf("expected the rate limit, got %d", status)
	}
}

// addInvitedBob adds Bob to the workspace as an invited user, without a
// provider to sign in with.
func (e *env) addInvitedBob(teamID string) {
	e.t.Helper()
	users, _ := e.app.FindCollectionByNameOrId("users")
	bob := core.NewRecord(users)
	bob.Load(map[string]any{"teamId": teamID, "email": "bob@acme.com", "name": "Bob", "role": "member", "jwtSecret": "bob-secret"})
	if err := e.app.Save(bob); err != nil {
		e.t.Fatal(err)
	}
}

// An invited user's first sign-in by email accepts the invite, as in
// email.ts: whoever invited them is told, once.
func TestEmailSignInAcceptsInvite(t *testing.T) {
	e := setup(t, auth.Config{})
	box := e.enableEmail()
	e.browser().signIn(ada)
	team := onlyRecord(t, e.app, "teams", nil)
	inviter := onlyRecord(t, e.app, "users", nil)
	e.addInvitedBob(team.Id)
	bob := onlyRecord(t, e.app, "users", dbx.HashExp{"email": "bob@acme.com"})
	bob.Set("invitedById", inviter.Id)
	if err := e.app.Save(bob); err != nil {
		t.Fatal(err)
	}

	signIn := func() {
		t.Helper()
		b := e.browser()
		if status, data := b.postBody("/auth/email", `{"email":"bob@acme.com"}`); status != 200 || data["success"] != true {
			t.Fatalf("unexpected answer %d %v", status, data)
		}
		link := linkPattern.FindString(box.next(t).Message.Text)
		if loc := b.openLink(link); loc != "/home" {
			t.Fatalf("expected /home, got %q", loc)
		}
	}
	signIn()
	sent := box.next(t)
	if len(sent.Message.To) != 1 || sent.Message.To[0].Address != "ada@acme.com" || !strings.Contains(sent.Message.Subject, "Bob has joined") {
		t.Fatalf("unexpected email to %v: %q", sent.Message.To, sent.Message.Subject)
	}

	// Bob is no longer an invite, so a second sign-in tells no one: the next
	// email is the link Bob asks for next, not another InviteAcceptedEmail.
	signIn()
	if status, _ := e.browser().postBody("/auth/email", `{"email":"bob@acme.com"}`); status != 200 {
		t.Fatalf("unexpected answer %d", status)
	}
	if sent := box.next(t); sent.Message.To[0].Address != "bob@acme.com" || linkPattern.FindString(sent.Message.Text) == "" {
		t.Fatalf("unexpected email to %v: %q", sent.Message.To, sent.Message.Subject)
	}
}

// postCallback posts form to the email callback, as the page the link
// opens does, and returns where the app redirects.
func (b *browser) postCallback(form url.Values) *http.Response {
	b.env.t.Helper()
	form.Set("follow", "true")
	res, err := b.PostForm(b.url("/auth/email.callback"), form)
	if err != nil {
		b.env.t.Fatal(err)
	}
	res.Body.Close()
	return res
}

var codePattern = regexp.MustCompile(`code: (\d{6})`)

func TestEmailSignInCode(t *testing.T) {
	e := setup(t, auth.Config{})
	box := e.enableEmail()
	e.browser().signIn(ada)
	team := onlyRecord(t, e.app, "teams", nil)
	e.addInvitedBob(team.Id)

	b := e.browser()
	if status, data := b.postBody("/auth/email", `{"email":"bob@acme.com","preferOTP":true}`); status != 200 || data["success"] != true {
		t.Fatalf("unexpected answer %d %v", status, data)
	}
	sent := box.next(t)
	match := codePattern.FindStringSubmatch(sent.Message.Text)
	if sent.Message.Subject != "Sign-in verification code" || match == nil || strings.Contains(sent.Message.Text, "callback") {
		t.Fatalf("expected a code and no link, got %q: %q", sent.Message.Subject, sent.Message.Text)
	}
	code := match[1]

	enter := func(b *browser, code string) string {
		t.Helper()
		return b.postCallback(url.Values{"email": {" Bob@acme.com"}, "code": {code}}).Header.Get("Location")
	}
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	if loc := enter(e.browser(), wrong); loc != "/?notice=invalid-code" {
		t.Fatalf("expected a wrong code to be refused, got %q", loc)
	}
	if loc := enter(b, code); loc != "/home" {
		t.Fatalf("expected /home, got %q", loc)
	}
	if _, data := b.info(); field(data, "user", "email") != "bob@acme.com" {
		t.Fatalf("unexpected user: %v", data["user"])
	}
	if loc := enter(e.browser(), code); loc != "/?notice=invalid-code" {
		t.Fatalf("expected the code to be spent, got %q", loc)
	}
}

// A code signs in only from the page's own POST, with the CSRF token when
// the browser is signed in, and not for a user suspended since.
func TestEmailSignInCodeChecks(t *testing.T) {
	e := setup(t, auth.Config{})
	box := e.enableEmail()
	e.browser().signIn(ada)
	team := onlyRecord(t, e.app, "teams", nil)
	e.addInvitedBob(team.Id)

	requestCode := func() string {
		t.Helper()
		if status, _ := e.browser().postBody("/auth/email", `{"email":"bob@acme.com","preferOTP":true}`); status != 200 {
			t.Fatalf("unexpected status %d", status)
		}
		match := codePattern.FindStringSubmatch(box.next(t).Message.Text)
		if match == nil {
			t.Fatal("expected a code")
		}
		return match[1]
	}
	code := requestCode()

	// A link that would sign in on GET only opens the page that posts it.
	b := e.browser()
	res, err := b.Get(b.url("/auth/email.callback?" + url.Values{"follow": {"true"}, "email": {"bob@acme.com"}, "code": {code}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(page), `name="follow" value="true"`) {
		t.Fatalf("expected the page that posts the code, got %d: %s", res.StatusCode, page)
	}
	if status, _ := b.info(); status == http.StatusOK {
		t.Fatal("a GET signed in")
	}

	// A signed-in browser needs the CSRF token, so another site cannot
	// switch it to the code's account.
	a := e.browser()
	a.signIn(ada)
	form := url.Values{"email": {"bob@acme.com"}, "code": {code}}
	if loc := a.postCallback(form).Header.Get("Location"); !strings.Contains(loc, "notice=auth-error") {
		t.Fatalf("expected a refusal without the CSRF token, got %q", loc)
	}
	u, _ := url.Parse(a.url("/"))
	for _, c := range a.Jar.Cookies(u) {
		if c.Name == "csrfToken" {
			form.Set("_csrf", c.Value)
		}
	}
	if loc := a.postCallback(form).Header.Get("Location"); loc != "/home" {
		t.Fatalf("expected /home with the CSRF token, got %q", loc)
	}
	if _, data := a.info(); field(data, "user", "email") != "bob@acme.com" {
		t.Fatalf("unexpected user: %v", data["user"])
	}

	if loc := e.browser().postCallback(url.Values{"code": {"123456"}}).Header.Get("Location"); !strings.Contains(loc, "Both+code+and+email") {
		t.Fatalf("expected the missing email to be named, got %q", loc)
	}

	// A user suspended after the code was sent is refused and stays so.
	code = requestCode()
	bob := onlyRecord(t, e.app, "users", dbx.HashExp{"email": "bob@acme.com"})
	bob.Set("suspendedAt", types.NowDateTime())
	if err := e.app.Save(bob); err != nil {
		t.Fatal(err)
	}
	if loc := e.browser().postCallback(url.Values{"email": {"bob@acme.com"}, "code": {code}}).Header.Get("Location"); loc != "/?notice=user-suspended" {
		t.Fatalf("expected user-suspended, got %q", loc)
	}
	if onlyRecord(t, e.app, "users", dbx.HashExp{"email": "bob@acme.com"}).GetDateTime("suspendedAt").IsZero() {
		t.Fatal("the sign-in lifted the suspension")
	}
}

// A sign-in from the desktop app goes back to it with a transfer token,
// which the app exchanges once for its own session.
func TestEmailSignInDesktop(t *testing.T) {
	e := setup(t, auth.Config{})
	box := e.enableEmail()
	e.browser().signIn(ada)
	team := onlyRecord(t, e.app, "teams", nil)
	e.addInvitedBob(team.Id)

	b := e.browser()
	if status, _ := b.postBody("/auth/email", `{"email":"bob@acme.com","client":"desktop"}`); status != 200 {
		t.Fatalf("unexpected status %d", status)
	}
	sent := box.next(t)
	link := linkPattern.FindString(sent.Message.Text)
	if link == "" {
		t.Fatalf("expected a link in %q", sent.Message.Text)
	}
	loc := b.openLink(link)
	token := strings.TrimPrefix(loc, "/desktop-redirect?token=")
	if token == loc || token == "" {
		t.Fatalf("expected the desktop redirect, got %q", loc)
	}
	if status, _ := b.info(); status == http.StatusOK {
		t.Fatal("the browser was signed in instead of the desktop app")
	}

	app := e.browser()
	token, _ = url.QueryUnescape(token)
	redirect := app.url("/auth/redirect?" + url.Values{"token": {token}}.Encode())
	res, err := app.Get(redirect)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := res.Header.Get("Location"); got != "/home" {
		t.Fatalf("expected /home, got %q", got)
	}
	if _, data := app.info(); field(data, "user", "email") != "bob@acme.com" {
		t.Fatalf("unexpected user: %v", data["user"])
	}

	// The token is spent.
	res, err = e.browser().Get(redirect)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := res.Header.Get("Location"); !strings.Contains(got, "notice=auth-error") {
		t.Fatalf("expected a spent token to be refused, got %q", got)
	}
}

func TestEmailSignInDisabled(t *testing.T) {
	e := setup(t, auth.Config{})
	e.browser().signIn(ada)

	// Without SMTP email sign-in is off.
	b := e.browser()
	if status, data := b.postBody("/auth/email", `{"email":"ada@acme.com"}`); status != http.StatusForbidden || data["error"] != "authorization_error" {
		t.Fatalf("expected an authorization error, got %d %v", status, data)
	}
	if _, data := b.post("/api/auth.config"); strings.Contains(jsonString(data), `"id":"email"`) {
		t.Fatalf("expected no email in auth.config, got %v", data)
	}

	// Nor when the workspace turned guest sign-in off. SMTP is turned on in
	// a new app before any request: saving the settings while an earlier
	// request is still logged in the background is a data race.
	e = setup(t, auth.Config{})
	e.enableEmail()
	e.browser().signIn(ada)
	team := onlyRecord(t, e.app, "teams", nil)
	team.Set("guestSignin", false)
	if err := e.app.Save(team); err != nil {
		t.Fatal(err)
	}
	b = e.browser()
	if status, _ := b.postBody("/auth/email", `{"email":"ada@acme.com"}`); status != http.StatusForbidden {
		t.Fatalf("expected an authorization error, got %d", status)
	}

	if status, data := b.postBody("/auth/email", `{"email":"not an email"}`); status != http.StatusBadRequest {
		t.Fatalf("expected a validation error, got %d %v", status, data)
	}
}

func jsonString(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}
