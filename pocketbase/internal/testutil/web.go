package testutil

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

// Web is a fake internet for HTTP clients under test, like msw in the Node
// tests: an http.RoundTripper that answers the URLs registered with Handle
// and counts the requests each one gets. Other URLs fail as a network error
// would.
type Web struct {
	mu       sync.Mutex
	routes   map[string]WebResponse
	requests map[string]int
}

// WebResponse is the response a URL of a Web gets.
type WebResponse struct {
	// Status defaults to 200.
	Status int
	Header map[string]string
	Body   string
}

// Handle answers GET requests for url (exactly as the client sends it)
// with res, replacing an earlier response.
func (w *Web) Handle(url string, res WebResponse) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.routes == nil {
		w.routes = map[string]WebResponse{}
	}
	w.routes[url] = res
}

// Requests is how many requests url got.
func (w *Web) Requests(url string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.requests[url]
}

// Client is an http.Client that sends requests to w.
func (w *Web) Client() *http.Client { return &http.Client{Transport: w} }

// RoundTrip implements http.RoundTripper.
func (w *Web) RoundTrip(req *http.Request) (*http.Response, error) {
	url := req.URL.String()
	w.mu.Lock()
	if w.requests == nil {
		w.requests = map[string]int{}
	}
	w.requests[url]++
	res, ok := w.routes[url]
	w.mu.Unlock()
	if !ok || req.Method != http.MethodGet {
		return nil, fmt.Errorf("testutil.Web: no response for %s %s", req.Method, url)
	}
	header := http.Header{}
	for k, v := range res.Header {
		header.Set(k, v)
	}
	status := res.Status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode:    status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        header,
		Body:          io.NopCloser(strings.NewReader(res.Body)),
		ContentLength: int64(len(res.Body)),
		Request:       req,
	}, nil
}
