package api

import (
	"html"
	"net/http"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/types"
)

// ByIP keys a rate limit by the client's IP, for routes served without a
// session, such as links in emails.
func ByIP(e *core.RequestEvent) string { return "ip:" + e.RealIP() }

// RedirectOnClient is ctx.redirectOnClient(url) in the Node server with the
// GET method: a page that sends the browser on to url, so that the request
// carries the user's cookies.
func RedirectOnClient(e *core.RequestEvent, url string) error {
	return e.HTML(http.StatusOK, `<html lang="en"><head><meta http-equiv="refresh" content="0;URL='`+html.EscapeString(url)+`'" /></head></html>`)
}

// Date reads a z.coerce.date() key: an ISO date string or a timestamp in
// milliseconds. ok is false when the key is not set or null.
func (b Body) Date(key string) (t time.Time, ok bool, err error) {
	raw, ok, err := Get[any](b, key)
	if err != nil || !ok {
		return time.Time{}, false, err
	}
	switch v := raw.(type) {
	case string:
		if dt, err := types.ParseDateTime(v); err == nil && !dt.IsZero() {
			return dt.Time(), true, nil
		}
	case float64:
		return time.UnixMilli(int64(v)).UTC(), true, nil
	}
	return time.Time{}, false, ValidationError("%s: Invalid input: expected date, received Date", key)
}
