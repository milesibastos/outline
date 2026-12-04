package avatars_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"

	"github.com/milesibastos/outline/pocketbase/internal/avatars"
	"github.com/milesibastos/outline/pocketbase/internal/events"
	"github.com/milesibastos/outline/pocketbase/internal/files"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"
	"github.com/milesibastos/outline/pocketbase/internal/testutil"
	"github.com/milesibastos/outline/pocketbase/internal/vault"
)

// These tests mirror server/queues/tasks/UploadUserAvatarTask.test.ts and
// cover AvatarProcessor and UploadTeamAvatarTask, which have no tests in
// Outline.

const (
	avatarURL = "https://graph.microsoft.com/v1.0/me/photo/$value"
	png       = "\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR"
)

// recorder is a fake internet that also records the Authorization header
// of each request.
type recorder struct {
	testutil.Web
	mu   sync.Mutex
	auth []string

	// during, when set, runs once while the next request is in flight, as
	// a change made during the download.
	during    func() error
	duringErr error
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.auth = append(r.auth, req.Header.Get("Authorization"))
	during := r.during
	r.during = nil
	r.mu.Unlock()
	if during != nil {
		err := during()
		r.mu.Lock()
		r.duringErr = err
		r.mu.Unlock()
	}
	return r.Web.RoundTrip(req)
}

// changeDuringDownload makes the next download first change field of r to
// value.
func (f *fixture) changeDuringDownload(t *testing.T, r *core.Record, field string, value any) {
	t.Helper()
	f.web.mu.Lock()
	defer f.web.mu.Unlock()
	f.web.during = func() error {
		fresh, err := f.app.FindRecordById(r.Collection(), r.Id)
		if err != nil {
			return err
		}
		fresh.Set(field, value)
		return f.app.Save(fresh)
	}
}

// checkDuring fails the test when the change made during the download
// failed.
func (f *fixture) checkDuring(t *testing.T) {
	t.Helper()
	f.web.mu.Lock()
	defer f.web.mu.Unlock()
	if f.web.duringErr != nil {
		t.Fatal(f.web.duringErr)
	}
}

// secretKey is SECRET_KEY, which encrypts the stored provider tokens.
const secretKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type fixture struct {
	app   core.App
	queue *jobs.Queue
	web   *recorder
	team  *core.Record
	user  *core.Record
}

func setup(t *testing.T) *fixture {
	t.Helper()
	app := testutil.App(t)
	web := &recorder{}
	web.Handle(avatarURL, testutil.WebResponse{Body: png, Header: map[string]string{"Content-Type": "application/octet-stream"}})

	q := jobs.New(app, jobs.Config{PollInterval: 10 * time.Millisecond})
	avatars.Register(q, files.Config{URL: "https://docs.example.com", SecretKey: secretKey, FetchClient: &http.Client{Transport: web}}, files.NewStorage(app, ""))
	if err := q.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.Stop)

	team := testutil.Team(t, app, "Acme")
	return &fixture{app: app, queue: q, web: web, team: team, user: testutil.User(t, app, team, "ada@example.com", "member")}
}

// enqueue queues a task and waits for every job.
func (f *fixture) enqueue(t *testing.T, task string, props any) {
	t.Helper()
	if err := f.queue.Enqueue(f.app, task, props); err != nil {
		t.Fatal(err)
	}
	testutil.WaitForJobs(t, f.app)
}

// publish publishes an event and waits for every job.
func (f *fixture) publish(t *testing.T, ev events.Event) {
	t.Helper()
	if err := f.queue.Publish(f.app, ev); err != nil {
		t.Fatal(err)
	}
	testutil.WaitForJobs(t, f.app)
}

func (f *fixture) reload(t *testing.T, r *core.Record) *core.Record {
	t.Helper()
	fresh, err := f.app.FindRecordById(r.Collection(), r.Id)
	if err != nil {
		t.Fatal(err)
	}
	return fresh
}

// attachment returns the attachment an avatar URL redirects to.
func (f *fixture) attachment(t *testing.T, url string) *core.Record {
	t.Helper()
	id, ok := strings.CutPrefix(url, "/api/attachments.redirect?id=")
	if !ok {
		t.Fatalf("avatarUrl %q is not an attachment", url)
	}
	a, err := f.app.FindRecordById("attachments", id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func (f *fixture) authentication(t *testing.T, user *core.Record, token string) *core.Record {
	t.Helper()
	provider := testutil.Save(t, f.app, "authentication_providers", map[string]any{
		"name": "azure", "providerId": user.Id, "teamId": f.team.Id, "enabled": true,
	})
	return testutil.Save(t, f.app, "user_authentications", map[string]any{
		"userId": user.Id, "authenticationProviderId": provider.Id, "providerId": user.Id, "accessToken": token, "scopes": []string{},
	})
}

func TestUploadUserAvatarTask(t *testing.T) {
	t.Run("fetches the avatar with the stored access token", func(t *testing.T) {
		f := setup(t)
		authn := f.authentication(t, f.user, vault.EncryptToken(secretKey, "token"))
		f.enqueue(t, avatars.UploadUserAvatarTask, avatars.UserProps{UserID: f.user.Id, AvatarURL: avatarURL, UserAuthenticationID: authn.Id})

		if len(f.web.auth) != 1 || f.web.auth[0] != "Bearer token" {
			t.Fatalf("Authorization headers %q", f.web.auth)
		}
		a := f.attachment(t, f.reload(t, f.user).GetString("avatarUrl"))
		if !strings.HasSuffix(a.GetString("key"), "/"+security.SHA256(avatarURL)) {
			t.Errorf("key %s is not named by the URL's hash", a.GetString("key"))
		}
		if a.GetString("contentType") != "image/png" || a.GetString("acl") != "public-read" || a.GetString("userId") != f.user.Id {
			t.Errorf("attachment %v", a.FieldsData())
		}

		// The same avatar is not copied again.
		f.enqueue(t, avatars.UploadUserAvatarTask, avatars.UserProps{UserID: f.user.Id, AvatarURL: avatarURL})
		if n := f.web.Requests(avatarURL); n != 1 {
			t.Fatalf("fetched %d times", n)
		}
	})

	t.Run("does not fetch with the authentication of another user", func(t *testing.T) {
		f := setup(t)
		other := testutil.User(t, f.app, f.team, "other@example.com", "member")
		authn := f.authentication(t, other, "token")
		f.enqueue(t, avatars.UploadUserAvatarTask, avatars.UserProps{UserID: f.user.Id, AvatarURL: avatarURL, UserAuthenticationID: authn.Id})
		if n := f.web.Requests(avatarURL); n != 0 {
			t.Fatalf("fetched %d times", n)
		}
	})

	t.Run("fetches without authorization when no authentication is given", func(t *testing.T) {
		f := setup(t)
		f.enqueue(t, avatars.UploadUserAvatarTask, avatars.UserProps{UserID: f.user.Id, AvatarURL: avatarURL})
		if len(f.web.auth) != 1 || f.web.auth[0] != "" {
			t.Fatalf("Authorization headers %q", f.web.auth)
		}
	})

	t.Run("keeps the avatar when the file is not an image", func(t *testing.T) {
		f := setup(t)
		f.web.Handle(avatarURL, testutil.WebResponse{Body: "<svg></svg>"})
		testutil.Set(t, f.app, f.user, "avatarUrl", avatarURL)
		f.enqueue(t, avatars.UploadUserAvatarTask, avatars.UserProps{UserID: f.user.Id, AvatarURL: avatarURL})
		if got := f.reload(t, f.user).GetString("avatarUrl"); got != avatarURL {
			t.Fatalf("avatarUrl %q", got)
		}
		if n := testutil.Count(t, f.app, "attachments"); n != 0 {
			t.Fatalf("%d attachments", n)
		}
	})

	t.Run("keeps an avatar set during the download", func(t *testing.T) {
		f := setup(t)
		custom := "https://example.com/custom.png"
		f.changeDuringDownload(t, f.user, "avatarUrl", custom)
		f.enqueue(t, avatars.UploadUserAvatarTask, avatars.UserProps{UserID: f.user.Id, AvatarURL: avatarURL})
		f.checkDuring(t)
		if got := f.reload(t, f.user).GetString("avatarUrl"); got != custom {
			t.Fatalf("avatarUrl %q", got)
		}
		if n := testutil.Count(t, f.app, "attachments"); n != 0 {
			t.Fatalf("kept %d unused attachments", n)
		}
	})

	t.Run("gives no avatar to a user deleted during the download", func(t *testing.T) {
		f := setup(t)
		f.changeDuringDownload(t, f.user, "deletedAt", types.NowDateTime())
		f.enqueue(t, avatars.UploadUserAvatarTask, avatars.UserProps{UserID: f.user.Id, AvatarURL: avatarURL})
		f.checkDuring(t)
		if got := f.reload(t, f.user).GetString("avatarUrl"); got != "" {
			t.Fatalf("avatarUrl %q", got)
		}
		if n := testutil.Count(t, f.app, "attachments"); n != 0 {
			t.Fatalf("kept %d unused attachments", n)
		}
	})
}

func TestUploadTeamAvatarTask(t *testing.T) {
	t.Run("keeps an avatar set during the download", func(t *testing.T) {
		f := setup(t)
		custom := "https://example.com/logo.png"
		f.changeDuringDownload(t, f.team, "avatarUrl", custom)
		f.enqueue(t, avatars.UploadTeamAvatarTask, avatars.TeamProps{TeamID: f.team.Id, AvatarURL: avatarURL})
		f.checkDuring(t)
		if got := f.reload(t, f.team).GetString("avatarUrl"); got != custom {
			t.Fatalf("avatarUrl %q", got)
		}
		if n := testutil.Count(t, f.app, "attachments"); n != 0 {
			t.Fatalf("kept %d unused attachments", n)
		}
	})
}

func TestAvatarProcessor(t *testing.T) {
	t.Run("copies the avatar of a new user", func(t *testing.T) {
		f := setup(t)
		testutil.Set(t, f.app, f.user, "avatarUrl", avatarURL)
		f.publish(t, events.Event{Name: "users.create", UserID: f.user.Id, TeamID: f.team.Id})
		f.attachment(t, f.reload(t, f.user).GetString("avatarUrl"))
	})

	t.Run("copies the avatar of a new team", func(t *testing.T) {
		f := setup(t)
		testutil.Set(t, f.app, f.team, "avatarUrl", avatarURL)
		f.publish(t, events.Event{Name: "teams.create", TeamID: f.team.Id, ModelID: f.team.Id})
		a := f.attachment(t, f.reload(t, f.team).GetString("avatarUrl"))
		if !strings.HasSuffix(a.GetString("key"), "/avatar") || a.GetString("userId") != f.user.Id {
			t.Errorf("attachment %v", a.FieldsData())
		}
	})

	t.Run("does nothing without an avatar", func(t *testing.T) {
		f := setup(t)
		f.publish(t, events.Event{Name: "users.create", UserID: f.user.Id, TeamID: f.team.Id})
		f.publish(t, events.Event{Name: "teams.create", TeamID: f.team.Id, ModelID: f.team.Id})
		if n := f.web.Requests(avatarURL); n != 0 {
			t.Fatalf("fetched %d times", n)
		}
	})
}
