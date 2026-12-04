package auth_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// Adding, renaming and removing a passkey record passkeys.create, update and
// delete, as UserPasskey's createWithCtx, updateWithCtx and destroyWithCtx
// do, and PasskeyCreatedProcessor emails the user about a new one.
func TestPasskeyEvents(t *testing.T) {
	q := &signInQueue{}
	e := setupWithQueue(t, auth.Config{}, q)
	e.srv.URL = strings.Replace(e.srv.URL, "127.0.0.1", "localhost", 1)
	ab := e.browser()
	ab.signIn(ada)
	session := ab.sessionToken()
	user := onlyRecord(t, e.app, "users", nil)
	q.Events = testutil.Events{}

	only := func(name string) events.Event {
		t.Helper()
		evs := q.Events.Named(name)
		if len(evs) != 1 {
			t.Fatalf("%d %s events, want 1", len(evs), name)
		}
		ev := evs[0]
		if ev.UserID != user.Id || ev.ActorID != user.Id || ev.TeamID != user.GetString("teamId") || ev.IP == "" {
			t.Fatalf("unexpected %s event %+v", name, ev)
		}
		return ev
	}

	if status, data := e.addPasskey(session, newAuthenticator(t, yubikey)); status != http.StatusOK {
		t.Fatalf("verifyRegistration: %d %v", status, data)
	}
	passkey := onlyRecord(t, e.app, "user_passkeys", nil)
	created := only("passkeys.create")
	if created.ModelID != passkey.Id {
		t.Fatalf("passkeys.create of %s, want %s", created.ModelID, passkey.Id)
	}

	// As UserPasskey's @SkipChangeset, the public key is not logged.
	if created.Changes == nil || created.Changes.Attributes["name"] != "Passkey" {
		t.Fatalf("passkeys.create changes %+v", created.Changes)
	}
	for _, field := range []string{"credentialPublicKey", "counter", "lastActiveAt"} {
		if _, ok := created.Changes.Attributes[field]; ok {
			t.Fatalf("passkeys.create changes include %s", field)
		}
	}
	if n := testutil.Count(t, e.app, events.Collection, dbx.HashExp{"name": "passkeys.create", "modelId": passkey.Id}); n != 1 {
		t.Fatalf("%d stored passkeys.create events", n)
	}

	// The processor queues the email.
	testutil.EnableEmail(t, e.app)
	cfg := auth.Config{URL: "https://docs.example.com"}
	emails := func() []string {
		t.Helper()
		var payloads []string
		if err := e.app.DB().Select("payload").From(jobs.Collection).Where(dbx.HashExp{"name": "EmailTask"}).Column(&payloads); err != nil {
			t.Fatal(err)
		}
		return payloads
	}
	if err := auth.PasskeyCreated(e.app, cfg, created); err != nil {
		t.Fatal(err)
	}
	payloads := emails()
	if len(payloads) != 1 {
		t.Fatalf("expected one email, got %v", payloads)
	}
	var job struct {
		TemplateName string         `json:"templateName"`
		Props        map[string]any `json:"props"`
	}
	if err := json.Unmarshal([]byte(payloads[0]), &job); err != nil {
		t.Fatal(err)
	}
	if job.TemplateName != "PasskeyCreatedEmail" || job.Props["to"] != user.GetString("email") || job.Props["userId"] != user.Id ||
		job.Props["passkeyId"] != passkey.Id || job.Props["passkeyName"] != "Passkey" || job.Props["teamUrl"] != "https://docs.example.com" {
		t.Fatalf("unexpected email %+v", job)
	}

	if status, data := e.call(session, "/api/passkeys.update", `{"id":"`+passkey.Id+`","name":"Laptop"}`); status != http.StatusOK {
		t.Fatalf("passkeys.update: %d %v", status, data)
	}
	if ev := only("passkeys.update"); ev.ModelID != passkey.Id {
		t.Fatalf("passkeys.update %+v", ev)
	}

	if status, data := e.call(session, "/api/passkeys.delete", `{"id":"`+passkey.Id+`"}`); status != http.StatusOK {
		t.Fatalf("passkeys.delete: %d %v", status, data)
	}
	if ev := only("passkeys.delete"); ev.ModelID != passkey.Id || ev.Data["name"] != "Laptop" {
		t.Fatalf("passkeys.delete %+v", ev)
	}

	// Nothing for a passkey that was removed since.
	if err := auth.PasskeyCreated(e.app, cfg, created); err != nil {
		t.Fatal(err)
	}
	if n := len(emails()); n != 1 {
		t.Fatalf("%d emails, want none for a removed passkey", n)
	}
}
