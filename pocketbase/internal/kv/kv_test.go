package kv_test

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"

	"github.com/milesibastos/outline/pocketbase/internal/kv"
	_ "github.com/milesibastos/outline/pocketbase/migrations"
)

func newApp(t *testing.T) core.App {
	t.Helper()
	app := pocketbase.NewWithConfig(pocketbase.Config{DefaultDataDir: t.TempDir()})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.RunAllMigrations(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ResetBootstrapState() })
	return app
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func TestStore(t *testing.T) {
	app := newApp(t)
	s := kv.New(app)

	if _, ok, _ := s.Get("a"); ok {
		t.Fatal("missing key found")
	}
	if err := s.Set("a", "1", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("a", "2", time.Hour); err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := s.Get("a"); !ok || v != "2" {
		t.Fatalf("Get after overwrite: %q %v", v, ok)
	}

	if err := s.Set("gone", "x", time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, ok, _ := s.Get("gone"); ok {
		t.Fatal("expired key found")
	}
	if _, ok, _ := s.GetDel("gone"); ok {
		t.Fatal("GetDel returned an expired key")
	}

	// Of concurrent GetDel calls, one wins.
	if err := s.Set("once", "tok", time.Hour); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok, err := s.GetDel("once"); err == nil && ok {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("GetDel: %d winners", wins)
	}

	// Incr counts, and starts over once the count has expired.
	for want := 1; want <= 3; want++ {
		if n := must[int](t)(s.Incr("n", 20*time.Millisecond)); n != want {
			t.Fatalf("Incr: got %d, want %d", n, want)
		}
	}
	time.Sleep(25 * time.Millisecond)
	if n := must[int](t)(s.Incr("n", time.Hour)); n != 1 {
		t.Fatalf("Incr after expiry: got %d", n)
	}

	if err := s.Set("old", "x", time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if n := must[int64](t)(s.DeleteExpired()); n != 1 {
		t.Fatalf("DeleteExpired: %d", n)
	}
	if err := s.Delete("a", "n"); err != nil {
		t.Fatal(err)
	}
	if n, _ := app.CountRecords(kv.Collection, dbx.HashExp{}); n != 0 {
		t.Fatalf("%d keys left", n)
	}
}

func TestStoreWritesInTheTransaction(t *testing.T) {
	app := newApp(t)
	_ = app.RunInTransaction(func(tx core.App) error {
		if err := kv.New(tx).Set("k", "v", 0); err != nil {
			t.Fatal(err)
		}
		return errRollback
	})
	if _, ok, _ := kv.New(app).Get("k"); ok {
		t.Fatal("a rolled back write is visible")
	}
}

var errRollback = &rollback{}

type rollback struct{}

func (*rollback) Error() string { return "rollback" }

func TestVerificationCodes(t *testing.T) {
	app := newApp(t)
	codes := kv.VerificationCodes(app)

	code := codes.Generate()
	if len(code) != 6 {
		t.Fatalf("code %q is not six digits", code)
	}
	if ok, _ := codes.Verify("team", "ada@acme.com", code); ok {
		t.Fatal("verified a code that was never stored")
	}
	if err := codes.Store("team", " Ada@Acme.com ", code); err != nil {
		t.Fatal(err)
	}
	if ok, _ := codes.Verify("other-team", "ada@acme.com", code); ok {
		t.Fatal("a code works in another workspace")
	}
	if ok := must[bool](t)(codes.Verify("team", "ada@acme.com", code)); !ok {
		t.Fatal("the stored code did not verify (emails are matched ignoring case and spaces)")
	}

	// Ten guesses, then the code is gone even when right.
	for i := 0; i < 9; i++ {
		if ok, _ := codes.Verify("team", "ada@acme.com", "000000x"); ok {
			t.Fatal("a wrong code verified")
		}
	}
	if ok, _ := codes.Verify("team", "ada@acme.com", code); ok {
		t.Fatal("the 11th guess verified")
	}
	if err := codes.Store("team", "ada@acme.com", code); err != nil {
		t.Fatal(err)
	}
	if ok, _ := codes.Verify("team", "ada@acme.com", code); !ok {
		t.Fatal("a new code did not reset the guesses")
	}
	if err := codes.Delete("team", "ada@acme.com"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := codes.Verify("team", "ada@acme.com", code); ok {
		t.Fatal("a deleted code verified")
	}

	// Guesses at an earlier code do not count against a new one.
	if err := codes.Store("team", "ada@acme.com", "111111"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if ok, _ := codes.Verify("team", "ada@acme.com", "000000x"); ok {
			t.Fatal("a wrong code verified")
		}
	}
	if err := codes.Store("team", "ada@acme.com", code); err != nil {
		t.Fatal(err)
	}
	if ok, _ := codes.Verify("team", "ada@acme.com", code); !ok {
		t.Fatal("a new code was refused after guesses at the earlier one")
	}

	// A code is spent once.
	if err := codes.Store("team", "ada@acme.com", code); err != nil {
		t.Fatal(err)
	}
	if !must[bool](t)(codes.Spend("team", " Ada@acme.com")) {
		t.Fatal("the stored code was not spent")
	}
	if must[bool](t)(codes.Spend("team", "ada@acme.com")) {
		t.Fatal("a code was spent twice")
	}
	if ok, _ := codes.Verify("team", "ada@acme.com", code); ok {
		t.Fatal("a spent code verified")
	}
}

func TestLogoutTokenStore(t *testing.T) {
	app := newApp(t)
	store := kv.NewLogoutTokenStore(app, "oidc", func(*core.RequestEvent) string { return "acme.test" })

	rec := httptest.NewRecorder()
	store.Persist(&core.RequestEvent{App: app, Event: newEvent(rec, nil)}, "id-token")
	res := rec.Result()
	cookies := res.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies: %v", cookies)
	}
	c := cookies[0]
	if c.Name != "oidcSession" || c.Path != "/auth/oidc.logout" || c.Domain != "acme.test" || !c.HttpOnly || c.Value == "" || c.Value == "id-token" {
		t.Fatalf("cookie: %+v", c)
	}

	consume := func() (string, *http.Cookie) {
		rec := httptest.NewRecorder()
		token := store.Consume(&core.RequestEvent{App: app, Event: newEvent(rec, c)})
		return token, rec.Result().Cookies()[0]
	}
	token, cleared := consume()
	if token != "id-token" || cleared.MaxAge >= 0 {
		t.Fatalf("Consume: %q, cookie %+v", token, cleared)
	}
	if token, _ := consume(); token != "" {
		t.Fatalf("the token was returned twice: %q", token)
	}
}

func newEvent(w http.ResponseWriter, cookie *http.Cookie) router.Event {
	r := httptest.NewRequest(http.MethodGet, "/auth/oidc.logout", nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	return router.Event{Response: w, Request: r}
}
