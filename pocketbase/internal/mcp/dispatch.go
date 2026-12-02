package mcp

import (
	"encoding/json"
	"net/http"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/service"
)

// The Node tools change the workspace through the models, with the API's
// policies and side effects. The Go server has those in its API routes, so
// a tool that writes calls the route of the API method it stands for,
// through the server's own router and as the MCP request
// (service.Dispatch), as internal/batch does.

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

	// The data comes back as ProseMirror JSON from API version 3, and as
	// markdown before it, which is what tools return.
	rec := service.Dispatch(c.E.Request, mux, method, b, func(r *http.Request) { r.Header.Del("x-api-version") })
	var res apiResponse
	if rec.Code >= http.StatusBadRequest {
		// An error is reported with its status, whatever its body.
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		if res.Message == "" {
			res.Message = http.StatusText(rec.Code)
		}
		return &api.Error{Status: rec.Code, ID: res.Error, Message: res.Message}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		return err
	}
	if out == nil || res.Data == nil {
		return nil
	}
	return json.Unmarshal(res.Data, out)
}
