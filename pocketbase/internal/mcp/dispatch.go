package mcp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// The Node tools change the workspace through the models, with the API's
// policies and side effects. The Go server has those in its API routes, so
// a tool that writes calls the route of the API method it stands for,
// through the server's own router and as the MCP request (the same
// credential, address and host), as internal/batch does.

// apiResponse is the envelope of an API response.
type apiResponse struct {
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error"`
	Message string          `json:"message"`
}

// api calls an API method with body and decodes its data into out (when
// not nil). A failed call is returned as the route's *api.Error, which
// tools report with its message.
func (c *call) api(method string, body map[string]any, out any) error {
	mux, err := c.mux()
	if err != nil {
		return err
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	parent := c.E.Request
	req := httptest.NewRequestWithContext(parent.Context(), http.MethodPost, "/api/"+method, bytes.NewReader(b))
	req.Header = parent.Header.Clone()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Del("Content-Length")
	// The data comes back as ProseMirror JSON from API version 3, and as
	// markdown before it, which is what tools return.
	req.Header.Del("x-api-version")
	req.Host, req.RemoteAddr, req.TLS = parent.Host, parent.RemoteAddr, parent.TLS

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var res apiResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		return err
	}
	if rec.Code >= http.StatusBadRequest {
		return &api.Error{Status: rec.Code, ID: res.Error, Message: res.Message}
	}
	if out == nil || res.Data == nil {
		return nil
	}
	return json.Unmarshal(res.Data, out)
}
