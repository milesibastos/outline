package testutil

import (
	"io"
	"net/http"
	"strings"
	"sync"
)

// FakeHTTP is an http.RoundTripper that answers a service's API from
// routes keyed by "METHOD host/path", the path as sent, followed by
// "?page=N" when the request names a page. A route can also be a handler,
// for APIs such as GraphQL that answer one path. It records the requests.
// Unknown routes answer 404.
type FakeHTTP struct {
	mu       sync.Mutex
	routes   map[string]FakeRoute
	handlers map[string]func(req *http.Request, body string) FakeRoute
	requests []*http.Request
	bodies   []string
}

// FakeRoute is the answer to a route.
type FakeRoute struct {
	Status int
	Body   string
	Header http.Header
}

// Client returns an http.Client that uses the fake.
func (f *FakeHTTP) Client() *http.Client { return &http.Client{Transport: f} }

// RoundTrip records the request and its body, and answers it from its
// route. It closes the request's body, as the RoundTripper contract asks.
func (f *FakeHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := ""
	if req.Body != nil {
		raw, _ := io.ReadAll(req.Body)
		_ = req.Body.Close()
		body = string(raw)
	}
	f.requests = append(f.requests, req)
	f.bodies = append(f.bodies, body)
	key := fakeKey(req)
	if page := req.URL.Query().Get("page"); page != "" {
		key += "?page=" + page
	}
	route, ok := f.routes[key]
	if h := f.handlers[key]; h != nil {
		route, ok = h(req, body), true
	}
	if !ok {
		route = FakeRoute{Status: http.StatusNotFound, Body: `{"message":"Not Found"}`}
	}
	header := route.Header
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{StatusCode: route.Status, Header: header, Body: io.NopCloser(strings.NewReader(route.Body)), Request: req}, nil
}

// Set answers the route with the status and body.
func (f *FakeHTTP) Set(key string, status int, body string) {
	f.SetRoute(key, FakeRoute{Status: status, Body: body})
}

// SetRoute answers the route.
func (f *FakeHTTP) SetRoute(key string, route FakeRoute) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.routes == nil {
		f.routes = map[string]FakeRoute{}
	}
	f.routes[key] = route
}

// Handle answers the route with what h makes of each request and its
// body. h runs with the fake locked, so that requests are answered one at
// a time: it must not call the fake's methods, which would deadlock.
func (f *FakeHTTP) Handle(key string, h func(req *http.Request, body string) FakeRoute) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.handlers == nil {
		f.handlers = map[string]func(*http.Request, string) FakeRoute{}
	}
	f.handlers[key] = h
}

// Last is the last request to the route, without its page, and its body,
// or nil.
func (f *FakeHTTP) Last(key string) (*http.Request, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.requests) - 1; i >= 0; i-- {
		if fakeKey(f.requests[i]) == key {
			return f.requests[i], f.bodies[i]
		}
	}
	return nil, ""
}

// Sent is how many requests went to the route, without its page.
func (f *FakeHTTP) Sent(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if fakeKey(r) == key {
			n++
		}
	}
	return n
}

func fakeKey(req *http.Request) string {
	return req.Method + " " + req.URL.Host + req.URL.EscapedPath()
}
