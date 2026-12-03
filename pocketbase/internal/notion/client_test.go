package notion

// Mirrors plugins/notion/server/notion.test.ts, and covers the calls the
// import makes.

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/milesibastos/outline/pocketbase/internal/testutil"
)

const searchKey = "POST " + apiHost + "/v1/search"

const emptySearch = `{"object":"list","results":[],"has_more":false,"next_cursor":null}`

// fakeClock is a clock whose sleeps return at once, moving it on.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) sleep(_ context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d > 0 {
		c.t = c.t.Add(d)
	}
	return nil
}

// newTestClient is a client of the fake API, with no pacing, and the fake
// clock when one is given.
func newTestClient(fake *testutil.FakeHTTP, clock *fakeClock) *Client {
	c := Config{APIURL: "https://" + apiHost, HTTP: fake.Client(), Logger: slog.New(slog.DiscardHandler)}.NewClient("token")
	c.interval = 0
	if clock != nil {
		c.now, c.sleep = clock.now, clock.sleep
	} else {
		c.retryDelay = time.Millisecond
	}
	return c
}

func rateLimited(header http.Header) testutil.FakeRoute {
	return testutil.FakeRoute{Status: 429, Header: header, Body: `{"object":"error","status":429,"code":"rate_limited","message":"You have been rate limited. Please try again later."}`}
}

// sequence answers each request with the next route, then the last one
// over again, and records when each came on the clock.
func sequence(now func() time.Time, routes ...testutil.FakeRoute) (func(*http.Request, string) testutil.FakeRoute, *[]time.Time) {
	var times []time.Time
	return func(*http.Request, string) testutil.FakeRoute {
		times = append(times, now())
		return routes[min(len(times), len(routes))-1]
	}, &times
}

func TestWaitsForRetryAfter(t *testing.T) {
	fake, clock := &testutil.FakeHTTP{}, &fakeClock{t: time.Unix(0, 0)}
	h, times := sequence(clock.now, rateLimited(http.Header{"Retry-After": {"120"}}), testutil.FakeRoute{Status: 200, Body: emptySearch})
	fake.Handle(searchKey, h)

	pages, err := newTestClient(fake, clock).FetchRootPages(context.Background())
	if err != nil || len(pages) != 0 {
		t.Fatalf("pages %v %v", pages, err)
	}
	if len(*times) != 2 || (*times)[1].Sub((*times)[0]) != 120*time.Second {
		t.Errorf("requests at %v", *times)
	}
}

func TestPausesOtherRequestsOfTheClient(t *testing.T) {
	fake := &testutil.FakeHTTP{}
	h, times := sequence(time.Now, rateLimited(http.Header{"Retry-After": {"1"}}), testutil.FakeRoute{Status: 200, Body: emptySearch})
	fake.Handle(searchKey, h)
	c := newTestClient(fake, nil)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Go(func() { _, errs[0] = c.FetchRootPages(context.Background()) })
	time.Sleep(100 * time.Millisecond)
	wg.Go(func() { _, errs[1] = c.FetchRootPages(context.Background()) })
	wg.Wait()

	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	if len(*times) != 3 {
		t.Fatalf("requests %d", len(*times))
	}
	for _, at := range (*times)[1:] {
		if d := at.Sub((*times)[0]); d < 950*time.Millisecond {
			t.Errorf("a request went %v after the rate limit", d)
		}
	}
}

func TestGivesUpAfterTheRateLimitRetries(t *testing.T) {
	fake, clock := &testutil.FakeHTTP{}, &fakeClock{t: time.Unix(0, 0)}
	fake.SetRoute(searchKey, rateLimited(nil))
	_, err := newTestClient(fake, clock).FetchRootPages(context.Background())
	if !IsCode(err, CodeRateLimited) {
		t.Fatalf("error %v", err)
	}
	if n := fake.Sent(searchKey); n != 9 {
		t.Errorf("requests %d", n)
	}

	// The delays back off from a second, up to a minute.
	if got := clock.now().Sub(time.Unix(0, 0)); got != (1+2+4+8+16+32+60+60)*time.Second {
		t.Errorf("waited %v", got)
	}
}

func TestRetriesServerErrors(t *testing.T) {
	fake := &testutil.FakeHTTP{}
	h, times := sequence(time.Now, testutil.FakeRoute{Status: 502, Body: "Bad Gateway"}, testutil.FakeRoute{Status: 503, Body: `{"object":"error","status":503,"code":"service_unavailable","message":"Unavailable"}`}, testutil.FakeRoute{Status: 200, Body: emptySearch})
	fake.Handle(searchKey, h)
	if _, err := newTestClient(fake, nil).FetchRootPages(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*times) != 3 {
		t.Errorf("requests %d", len(*times))
	}

	// They fail after eight retries, and client errors at once.
	fake = &testutil.FakeHTTP{}
	fake.Set(searchKey, 500, "oops")
	_, err := newTestClient(fake, nil).FetchRootPages(context.Background())
	if err == nil || !strings.Contains(err.Error(), "status: 500") || fake.Sent(searchKey) != 9 {
		t.Errorf("server error %v, %d requests", err, fake.Sent(searchKey))
	}
	fake = &testutil.FakeHTTP{}
	fake.Set(searchKey, 400, `{"object":"error","status":400,"code":"validation_error","message":"bad"}`)
	_, err = newTestClient(fake, nil).FetchRootPages(context.Background())
	if !IsCode(err, "validation_error") || err.Error() != "bad" || fake.Sent(searchKey) != 1 {
		t.Errorf("client error %v, %d requests", err, fake.Sent(searchKey))
	}
}

func page(id, parent, title string, extra string) string {
	return `{"object":"page","id":"` + id + `","url":"https://notion.so/` + id + `","parent":{"type":"` + parent + `"},
		"icon":{"type":"emoji","emoji":"📄"},"created_by":{"id":"u1"},"created_time":"2026-01-02T03:04:05.000Z","last_edited_time":"2026-01-03T00:00:00.000Z",
		"properties":{"Tags":{"type":"multi_select"},"Name":{"type":"title","title":[{"plain_text":"` + title + `"},{"plain_text":"!"}]}}` + extra + `}`
}

func TestFetchRootPages(t *testing.T) {
	fake := &testutil.FakeHTTP{}
	long := strings.Repeat("a", 120)
	var bodies []map[string]any
	fake.Handle(searchKey, func(req *http.Request, body string) testutil.FakeRoute {
		var b map[string]any
		_ = json.Unmarshal([]byte(body), &b)
		bodies = append(bodies, b)
		if b["start_cursor"] == nil {
			return testutil.FakeRoute{Status: 200, Body: `{"results":[` + page("p1", "workspace", "Root", "") + `,` + page("p2", "page_id", "Nested", "") + `,
				{"object":"page","id":"partial"}],"has_more":true,"next_cursor":"c2"}`}
		}
		return testutil.FakeRoute{Status: 200, Body: `{"results":[{"object":"database","id":"d1","parent":{"type":"workspace"},"icon":{"type":"external"},
			"title":[{"plain_text":"` + long + `"}]}],"has_more":false,"next_cursor":null}`}
	})
	pages, err := newTestClient(fake, nil).FetchRootPages(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []Page{{Type: TypePage, ID: "p1", Name: "Root!", Emoji: "📄"}, {Type: TypeDatabase, ID: "d1", Name: strings.Repeat("a", 97) + "..."}}
	if mustJSON(pages) != mustJSON(want) {
		t.Errorf("pages %s", mustJSON(pages))
	}
	if len(bodies) != 2 || bodies[0]["page_size"] != 100.0 || bodies[1]["start_cursor"] != "c2" {
		t.Errorf("requests %v", bodies)
	}
	req, _ := fake.Last(searchKey)
	if req.Header.Get("Authorization") != "Bearer token" || req.Header.Get("Notion-Version") != notionVersion {
		t.Errorf("headers %v", req.Header)
	}
}

func TestFetchPage(t *testing.T) {
	fake := &testutil.FakeHTTP{}
	fake.Set("GET "+apiHost+"/v1/pages/p1", 200, page("p1", "workspace", "Page", ""))
	fake.Set("GET "+apiHost+"/v1/users/u1", 200, `{"object":"user","id":"u1","type":"bot","name":"Importer","bot":{"owner":{"type":"user","user":{"object":"user","id":"u2","type":"person","name":"Ada"}}}}`)
	fake.Handle("GET "+apiHost+"/v1/blocks/p1/children", func(req *http.Request, _ string) testutil.FakeRoute {
		if req.URL.Query().Get("start_cursor") == "" {
			return testutil.FakeRoute{Status: 200, Body: `{"results":[{"object":"block","id":"b1","type":"toggle","has_children":true,"toggle":{"rich_text":[]}},
				{"object":"block","id":"b2","type":"child_page","has_children":true,"child_page":{"title":"Child"}}],"has_more":true,"next_cursor":"c2"}`}
		}
		return testutil.FakeRoute{Status: 200, Body: `{"results":[{"object":"block","id":"b3","type":"column_list","has_children":true,"column_list":{}}],"has_more":false,"next_cursor":null}`}
	})
	fake.Set("GET "+apiHost+"/v1/blocks/b1/children", 200, `{"results":[{"object":"block","id":"b1a","type":"paragraph","has_children":false,"paragraph":{"rich_text":[{"plain_text":"Hi"}]}}],"has_more":false,"next_cursor":null}`)
	fake.Set("GET "+apiHost+"/v1/blocks/b3/children", 404, `{"object":"error","status":404,"code":"object_not_found","message":"Could not find block"}`)

	got, err := newTestClient(fake, nil).FetchPage(context.Background(), "p1", 100)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Page!" || got.Emoji != "📄" || got.Author != "Ada" || got.CreatedAt.Format(time.RFC3339) != "2026-01-02T03:04:05Z" || got.UpdatedAt == nil {
		t.Errorf("info %+v", got.PageInfo)
	}
	if len(got.Blocks) != 3 || len(got.Blocks[0].Children()) != 1 || got.Blocks[0].Children()[0].ID() != "b1a" {
		t.Fatalf("blocks %s", mustJSON(got.Blocks))
	}

	// Another page's blocks are not read, and unreadable children are
	// left out.
	if got.Blocks[1]["children"] != nil || fake.Sent("GET "+apiHost+"/v1/blocks/b2/children") != 0 {
		t.Errorf("child page %v", got.Blocks[1])
	}
	if c, ok := got.Blocks[2]["children"].([]Block); !ok || len(c) != 0 {
		t.Errorf("unreadable children %v", got.Blocks[2])
	}
}

// A failed block read fails the page only once the other reads it started
// have finished, so none outlives the task's attempt.
func TestFetchPageDrainsBlockReadsBeforeFailing(t *testing.T) {
	fake := &testutil.FakeHTTP{}
	fake.Set("GET "+apiHost+"/v1/pages/p1", 200, page("p1", "workspace", "Page", ""))
	fake.Set("GET "+apiHost+"/v1/users/u1", 200, `{"object":"user","id":"u1","type":"person","name":"Ada"}`)
	fake.Set("GET "+apiHost+"/v1/blocks/p1/children", 200, `{"results":[{"object":"block","id":"b1","type":"toggle","has_children":true,"toggle":{}},
		{"object":"block","id":"b2","type":"toggle","has_children":true,"toggle":{}}],"has_more":false,"next_cursor":null}`)
	fake.Set("GET "+apiHost+"/v1/blocks/b1/children", 400, `{"object":"error","status":400,"code":"validation_error","message":"bad"}`)
	var running atomic.Int32
	fake.Handle("GET "+apiHost+"/v1/blocks/b2/children", func(*http.Request, string) testutil.FakeRoute {
		running.Add(1)
		defer running.Add(-1)
		time.Sleep(50 * time.Millisecond)
		return testutil.FakeRoute{Status: 200, Body: `{"results":[],"has_more":false,"next_cursor":null}`}
	})

	_, err := newTestClient(fake, nil).FetchPage(context.Background(), "p1", 100)
	if !IsCode(err, "validation_error") {
		t.Fatalf("error %v", err)
	}
	if n := running.Load(); n != 0 {
		t.Fatalf("%d block reads still running", n)
	}
}

func TestFetchDatabase(t *testing.T) {
	fake := &testutil.FakeHTTP{}
	fake.Set("GET "+apiHost+"/v1/databases/d1", 200, `{"object":"database","id":"d1","title":[{"plain_text":"Tasks"}],"created_by":{"id":"gone"},"created_time":"2026-01-02T03:04:05.000Z"}`)
	fake.Set("GET "+apiHost+"/v1/users/gone", 404, `{"object":"error","status":404,"code":"object_not_found","message":"Could not find user"}`)
	fake.Set("POST "+apiHost+"/v1/databases/d1/query", 200, `{"results":[`+page("p1", "database_id", "Task", "")+`,{"object":"page","id":"partial"}],"has_more":false,"next_cursor":null}`)

	got, err := newTestClient(fake, nil).FetchDatabase(context.Background(), "d1", 100)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Tasks" || got.Author != "Unknown" || got.UpdatedAt != nil {
		t.Errorf("info %+v", got.PageInfo)
	}
	if mustJSON(got.Pages) != mustJSON([]Page{{Type: TypePage, ID: "p1", Name: "Task!", Emoji: "📄"}}) {
		t.Errorf("pages %s", mustJSON(got.Pages))
	}
	req, _ := fake.Last("POST " + apiHost + "/v1/databases/d1/query")
	if req.URL.Query().Get("filter_properties") != "title" {
		t.Errorf("query %s", req.URL.RawQuery)
	}

	// A database the integration cannot query has no pages.
	fake.Set("POST "+apiHost+"/v1/databases/d1/query", 403, `{"object":"error","status":403,"code":"unauthorized","message":"No access"}`)
	if got, err = newTestClient(fake, nil).FetchDatabase(context.Background(), "d1", 100); err != nil || len(got.Pages) != 0 {
		t.Errorf("unreadable database %v %v", got, err)
	}
}
