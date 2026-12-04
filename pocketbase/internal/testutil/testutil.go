// Package testutil boots a PocketBase app with Outline's schema for tests,
// and creates records with Outline's column defaults.
package testutil

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"sync"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/jobs"

	_ "github.com/milesibastos/outline/pocketbase/migrations"
	"github.com/milesibastos/outline/pocketbase/records"
)

// App boots a migrated app in a temporary directory.
func App(t testing.TB) core.App {
	t.Helper()
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	records.Register(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.ResetBootstrapState() })
	return app
}

// Save creates a record of collection with Outline's defaults and data.
func Save(t testing.TB, app core.App, collection string, data map[string]any) *core.Record {
	t.Helper()
	c, err := app.FindCollectionByNameOrId(collection)
	if err != nil {
		t.Fatal(err)
	}
	r := records.New(c)
	r.Load(data)
	if err := app.Save(r); err != nil {
		t.Fatalf("save %s: %v", collection, err)
	}
	return r
}

// Team creates a workspace.
func Team(t testing.TB, app core.App, name string) *core.Record {
	return Save(t, app, "teams", map[string]any{"name": name})
}

// User creates a user of team with a role (admin, member, viewer, guest).
func User(t testing.TB, app core.App, team *core.Record, email, role string) *core.Record {
	return Save(t, app, "users", map[string]any{"name": email, "email": email, "teamId": team.Id, "role": role})
}

// unusedPasswordHash is shaped like a bcrypt hash; no password matches it.
const unusedPasswordHash = "$2a$04$xPcp0n/JIBTr9CpGSojDieGMIqPmHtDJwKeo9WALOg2fjCGNbOkBm"

// Session gives user an account, unless it has one, and returns a bearer token for its
// workspace, as a sign-in would.
func Session(t testing.TB, app core.App, user *core.Record) string {
	t.Helper()
	accounts, err := app.FindCollectionByNameOrId(auth.AccountsCollection)
	if err != nil {
		t.Fatal(err)
	}
	account, err := app.FindRecordById(accounts, user.GetString("accountId"))
	if err != nil {
		account = core.NewRecord(accounts)
		account.SetEmail(user.GetString("email"))

		// Accounts sign in through providers only, so the password is never
		// checked: a stored hash spares a bcrypt round per user.
		account.SetRaw(core.FieldNamePassword, &core.PasswordFieldValue{Hash: unusedPasswordHash})
		account.RefreshTokenKey()
		if err := app.Save(account); err != nil {
			t.Fatal(err)
		}
		user.Set("accountId", account.Id)
		if err := app.Save(user); err != nil {
			t.Fatal(err)
		}
	}
	token, err := auth.NewSessionToken(account, user.GetString("teamId"), "")
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// Handler runs the app's serve hooks, which bind the routes, and returns
// the router as an http.Handler.
func Handler(t testing.TB, app core.App) http.Handler {
	t.Helper()
	r, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	api.AllowOutlineTokens(r)
	se := &core.ServeEvent{App: app, Router: r}
	if err := app.OnServe().Trigger(se, func(*core.ServeEvent) error { return nil }); err != nil {
		t.Fatal(err)
	}
	h, err := r.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Client calls the API as one user.
type Client struct {
	t       testing.TB
	handler http.Handler
	token   string

	// Header is added to every request.
	Header http.Header
}

// NewClient returns a client that calls handler as user, or signed out
// when user is nil.
func NewClient(t testing.TB, app core.App, handler http.Handler, user *core.Record) *Client {
	c := &Client{t: t, handler: handler, Header: http.Header{}}
	if user != nil {
		c.token = Session(t, app, user)
	}
	return c
}

// Response is a recorded response with its decoded JSON body.
type Response struct {
	*httptest.ResponseRecorder
	JSON map[string]any
}

// Data returns the response's data object.
func (r Response) Data() map[string]any {
	d, _ := r.JSON["data"].(map[string]any)
	return d
}

// List returns the response's data list.
func (r Response) List() []map[string]any { return List(r.JSON["data"]) }

// List returns the objects of a decoded JSON array, or none when v is not
// one.
func List(v any) []map[string]any {
	items, _ := v.([]any)
	out := make([]map[string]any, len(items))
	for i, it := range items {
		out[i], _ = it.(map[string]any)
	}
	return out
}

// Post sends a JSON body to path.
func (c *Client) Post(path string, body map[string]any) Response {
	c.t.Helper()
	b, _ := json.Marshal(body)
	return c.send(path, "application/json", b)
}

// Upload is a file of a multipart form.
type Upload struct {
	Field, Name, ContentType string
	Data                     []byte
}

// PostMultipart sends a multipart form of fields and files to path.
func (c *Client) PostMultipart(path string, fields map[string]string, uploads ...Upload) Response {
	c.t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	for _, u := range uploads {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, u.Field, u.Name))
		if u.ContentType != "" {
			h.Set("Content-Type", u.ContentType)
		}
		part, err := w.CreatePart(h)
		if err != nil {
			c.t.Fatal(err)
		}
		_, _ = part.Write(u.Data)
	}
	_ = w.Close()
	return c.send(path, w.FormDataContentType(), b.Bytes())
}

func (c *Client) send(path, contentType string, body []byte) Response {
	c.t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	return c.do(req)
}

// Serve sends the request to the handler, as it is.
func Serve(handler http.Handler, req *http.Request) Response {
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	res := Response{ResponseRecorder: rec}
	_ = json.Unmarshal(rec.Body.Bytes(), &res.JSON)
	return res
}

// do sends the request as the client's user, with its headers.
func (c *Client) do(req *http.Request) Response {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	for k, v := range c.Header {
		req.Header[k] = v
	}
	return Serve(c.handler, req)
}

// Expect fails the test unless the response has the status.
func (r Response) Expect(t testing.TB, status int) Response {
	t.Helper()
	if r.Code != status {
		t.Fatalf("expected status %d, got %d: %s", status, r.Code, r.Body.String())
	}
	return r
}

// Jobs is a job queue (service.Enqueuer) that records the tasks scheduled.
type Jobs struct {
	mu   sync.Mutex
	jobs []job
}

type job struct {
	task  string
	props any
	key   string
}

// Enqueue records the task and its props.
func (j *Jobs) Enqueue(app core.App, task string, props any) error {
	return j.EnqueueWith(app, task, props, jobs.Options{})
}

// EnqueueWith records the task, its props and its key. Like the queue, it
// drops a job whose key is already recorded for the task.
func (j *Jobs) EnqueueWith(_ core.App, task string, props any, opts jobs.Options) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, other := range j.jobs {
		if opts.Key != "" && other.task == task && other.key == opts.Key {
			return nil
		}
	}
	j.jobs = append(j.jobs, job{task, props, opts.Key})
	return nil
}

// Named returns the props of the tasks scheduled as task, in order.
func (j *Jobs) Named(task string) []any {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []any
	for _, job := range j.jobs {
		if job.task == task {
			out = append(out, job.props)
		}
	}
	return out
}
