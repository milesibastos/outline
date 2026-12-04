package auth_test

import (
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"

	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/mail"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

// These tests mirror the event cases of server/commands/
// accountProvisioner.test.ts ("should record invite_accepted against the
// invited user and team", "should not record invite_accepted for a user that
// was not invited", "should record the request ip on onboarding events"),
// and cover the users.signin event of signIn and the avatar copy that
// userProvisioner schedules for an existing user.

const signInIP = "203.0.113.7"

// signInQueue records the events and tasks of sign-ins.
type signInQueue struct {
	testutil.Events
	testutil.Jobs
}

type signInEnv struct {
	app   core.App
	queue *signInQueue
	cfg   auth.Config
}

func setupSignIn(t *testing.T) *signInEnv {
	t.Helper()
	app := testutil.App(t)

	// Scheduled emails stay in the jobs table of a queue that never runs.
	settings := app.Settings()
	settings.SMTP.Enabled = true
	settings.SMTP.Host = "smtp.example.com"
	settings.SMTP.Port = 587
	if err := app.Save(settings); err != nil {
		t.Fatal(err)
	}
	mail.Register(app, jobs.New(app, jobs.Config{}))

	q := &signInQueue{}
	return &signInEnv{app: app, queue: q, cfg: auth.Config{URL: "https://docs.example.com"}}
}

func googleProfile(sub, email, avatar string) auth.Profile {
	return auth.Profile{
		Provider: "google", ProviderDisplayName: "Google", ProviderID: "acme.com", Domain: "acme.com",
		Subject: sub, Email: email, EmailVerified: true, Name: strings.Split(email, "@")[0], AvatarURL: avatar,
		TeamName: "Acme", Subdomain: "acme", TeamAvatarURL: "https://example.com/team.png",
	}
}

func (e *signInEnv) provision(t *testing.T, teamID string, p auth.Profile) *auth.Result {
	t.Helper()
	var q auth.Queue // nil when e.queue is
	if e.queue != nil {
		q = e.queue
	}
	result, err := auth.Provision(e.app, e.cfg, q, teamID, p, signInIP)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// workspace signs ada in to a new workspace, and forgets its events.
func (e *signInEnv) workspace(t *testing.T) *auth.Result {
	t.Helper()
	first := e.provision(t, "", googleProfile("ada", "ada@acme.com", ""))
	e.queue.Events = testutil.Events{}
	return first
}

// only returns the one event published as name.
func (e *signInEnv) only(t *testing.T, name string) events.Event {
	t.Helper()
	evs := e.queue.Events.Named(name)
	if len(evs) != 1 {
		t.Fatalf("%d %s events, want 1", len(evs), name)
	}
	return evs[0]
}

func TestSignInEvents(t *testing.T) {
	t.Run("records the events of a new workspace with the request ip", func(t *testing.T) {
		e := setupSignIn(t)
		r := e.provision(t, "", googleProfile("ada", "ada@acme.com", "https://example.com/ada.png"))

		team := e.only(t, "teams.create")
		if team.TeamID != r.Team.Id || team.ModelID != r.Team.Id || team.IP != signInIP || team.ActorID != "" {
			t.Errorf("teams.create %+v", team)
		}
		user := e.only(t, "users.create")
		if user.UserID != r.User.Id || user.TeamID != r.Team.Id || user.IP != signInIP {
			t.Errorf("users.create %+v", user)
		}
		signin := e.only(t, "users.signin")
		if signin.ActorID != r.User.Id || signin.AuthType != auth.AuthTypeApp || signin.Data["service"] != "google" || signin.Data["name"] != "ada" {
			t.Errorf("users.signin %+v", signin)
		}
		if e.queue.Has("users.invite_accepted") {
			t.Error("recorded invite_accepted for a user that was not invited")
		}

		// The avatars of a new user and team are copied by AvatarProcessor
		// on their create events, not scheduled here.
		if n := len(e.queue.Jobs.Named("UploadUserAvatarTask")); n != 0 {
			t.Errorf("%d avatar copies scheduled", n)
		}
		if r.Team.GetString("avatarUrl") != "https://example.com/team.png" {
			t.Errorf("team avatarUrl %q", r.Team.GetString("avatarUrl"))
		}
		if n := testutil.Count(t, e.app, events.Collection, dbx.HashExp{"name": "users.signin", "ip": signInIP}); n != 1 {
			t.Errorf("%d stored users.signin events", n)
		}
	})

	t.Run("records invite_accepted against the invited user and team", func(t *testing.T) {
		e := setupSignIn(t)
		first := e.workspace(t)
		invite := testutil.Save(t, e.app, "users", map[string]any{
			"name": "Bob", "email": "bob@acme.com", "teamId": first.Team.Id, "role": "member", "invitedById": first.User.Id,
		})

		r := e.provision(t, first.Team.Id, googleProfile("bob", "bob@acme.com", ""))
		if r.User.Id != invite.Id {
			t.Fatalf("signed in as %s, want the invite", r.User.Id)
		}
		ev := e.only(t, "users.invite_accepted")
		if ev.UserID != invite.Id || ev.TeamID != first.Team.Id || ev.ActorID != invite.Id || ev.IP != signInIP {
			t.Errorf("users.invite_accepted %+v", ev)
		}
		if e.queue.Has("users.create") {
			t.Error("recorded users.create for an invite")
		}

		var payloads []string
		err := e.app.DB().Select("payload").From(jobs.Collection).
			Where(dbx.HashExp{"name": "EmailTask"}).AndWhere(dbx.Like("payload", "InviteAcceptedEmail")).Column(&payloads)
		if err != nil {
			t.Fatal(err)
		}
		if len(payloads) != 1 || !strings.Contains(payloads[0], `"to":"ada@acme.com"`) || !strings.Contains(payloads[0], `"invitedName":"bob"`) {
			t.Errorf("InviteAcceptedEmail jobs %v", payloads)
		}
	})

	t.Run("schedules the avatar copy of an existing user", func(t *testing.T) {
		e := setupSignIn(t)
		first := e.workspace(t)

		e.provision(t, first.Team.Id, googleProfile("ada", "ada@acme.com", "https://example.com/ada.png"))
		if e.queue.Has("users.create") || len(e.queue.Events.Named("users.signin")) != 1 {
			t.Errorf("events %+v", e.queue.All())
		}
		copies := e.queue.Jobs.Named("UploadUserAvatarTask")
		want := []any{map[string]any{"userId": first.User.Id, "avatarUrl": "https://example.com/ada.png"}}
		if !reflect.DeepEqual(copies, want) {
			t.Fatalf("avatar copies %v", copies)
		}

		// A new provider avatar is queued while the earlier copy waits.
		e.provision(t, first.Team.Id, googleProfile("ada", "ada@acme.com", "https://example.com/ada-2.png"))
		if n := len(e.queue.Jobs.Named("UploadUserAvatarTask")); n != 2 {
			t.Fatalf("%d avatar copies, want the new avatar queued", n)
		}

		// Not once the user chose their own avatar. The URL is new, so the
		// flag and not the job key leaves it out.
		testutil.Set(t, e.app, first.User, "flags", map[string]int{"avatarUpdated": 1})
		e.provision(t, first.Team.Id, googleProfile("ada", "ada@acme.com", "https://example.com/ada-3.png"))
		if n := len(e.queue.Jobs.Named("UploadUserAvatarTask")); n != 2 {
			t.Fatalf("%d avatar copies", n)
		}
	})

	t.Run("records the sign-in of a user without a provider identity", func(t *testing.T) {
		e := setupSignIn(t)
		first := e.workspace(t)

		req := httptest.NewRequest("POST", "/auth/email.callback", nil)
		req.RemoteAddr = signInIP + ":1234"
		re := &core.RequestEvent{App: e.app, Event: router.Event{Request: req}}
		err := e.app.RunInTransaction(func(tx core.App) error {
			_, err := auth.RecordSignIn(tx, re, e.cfg, e.queue, first.User, first.Team, "email")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		ev := e.only(t, "users.signin")
		if ev.Data["service"] != "email" || ev.IP != signInIP || ev.ActorID != first.User.Id {
			t.Errorf("users.signin %+v", ev)
		}
	})

	t.Run("records nothing without a queue", func(t *testing.T) {
		e := setupSignIn(t)
		e.queue = nil
		e.provision(t, "", googleProfile("ada", "ada@acme.com", ""))
		if n := testutil.Count(t, e.app, events.Collection); n != 0 {
			t.Fatalf("%d events stored", n)
		}
	})
}
