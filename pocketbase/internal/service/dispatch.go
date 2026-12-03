package service

import (
	"bytes"
	"net/http"
	"net/http/httptest"
)

// Dispatch runs an API method through mux as the parent request (the same
// credential, headers, address and host) and records its answer. It is how
// one endpoint calls another's route with its policies and side effects,
// as the batch endpoint and the MCP tools do. prepare, when not nil,
// adjusts the request before it is served.
func Dispatch(parent *http.Request, mux http.Handler, method string, body []byte, prepare func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(parent.Context(), http.MethodPost, "/api/"+method, bytes.NewReader(body))
	req.Header = parent.Header.Clone()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Del("Content-Length")

	// Callers read the answer as JSON, so an error must not come back as
	// the error page a browser's Accept header would get (api.Envelope).
	req.Header.Set("Accept", "application/json")
	req.Host, req.RemoteAddr, req.TLS = parent.Host, parent.RemoteAddr, parent.TLS
	if prepare != nil {
		prepare(req)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}
