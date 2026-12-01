package collab

import (
	"net/http"
	"net/http/httputil"
	"net/url"

	"github.com/pocketbase/pocketbase/core"
)

// newProxy forwards /collaboration requests, WebSocket upgrades included, to
// the sidecar. The original Host is kept, so the sidecar can pass it on when
// it authenticates the connection.
func newProxy(sidecarURL string) (func(*core.RequestEvent) error, error) {
	target, err := url.Parse(sidecarURL)
	if err != nil {
		return nil, err
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.SetXForwarded()
			r.Out.Host = r.In.Host
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.WriteHeader(http.StatusBadGateway)
		},
	}
	return func(e *core.RequestEvent) error {
		proxy.ServeHTTP(e.Response, e.Request)
		return nil
	}, nil
}
