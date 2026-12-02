package collab

import (
	"context"
	"net/http"
	"net/http/httputil"
	"net/url"

	"github.com/pocketbase/pocketbase/core"
)

// clientIPKey carries the client address PocketBase resolved for a request to
// the proxy's Rewrite.
type clientIPKey struct{}

// newProxy forwards /collaboration requests, WebSocket upgrades included, to
// the sidecar. The original Host is kept, so the sidecar can pass it on when
// it authenticates the connection.
//
// The sidecar throttles connections by X-Real-IP, then X-Forwarded-For, so
// X-Real-IP is dropped, as a client could set it, and X-Forwarded-For is the
// client address as PocketBase resolves it, which honors its trusted proxy
// settings when the server runs behind a load balancer.
func newProxy(sidecarURL string) (func(*core.RequestEvent) error, error) {
	target, err := url.Parse(sidecarURL)
	if err != nil {
		return nil, err
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.SetXForwarded()
			if ip, _ := r.In.Context().Value(clientIPKey{}).(string); ip != "" {
				r.Out.Header.Set("X-Forwarded-For", ip)
			}
			r.Out.Header.Del("X-Real-Ip")
			r.Out.Host = r.In.Host
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.WriteHeader(http.StatusBadGateway)
		},
	}
	return func(e *core.RequestEvent) error {
		ctx := context.WithValue(e.Request.Context(), clientIPKey{}, e.RealIP())
		trackSession(e.App, e.Request, func() {
			proxy.ServeHTTP(e.Response, e.Request.WithContext(ctx))
		})
		return nil
	}, nil
}
