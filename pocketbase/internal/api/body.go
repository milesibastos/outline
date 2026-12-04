package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"slices"
	"strconv"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"

	"github.com/milesibastos/outline/pocketbase/internal/content"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// Body is a request body that remembers which keys were sent and which were
// null, the difference zod's optional() and nullish() make in the Node
// server's request schemas.
type Body map[string]json.RawMessage

// ReadBody reads a JSON body, or the query string of a GET request. An empty
// body is an empty object. The fields of a multipart form are strings, as
// koa-body gives them, and its files stay in e.Request.MultipartForm.
func ReadBody(e *core.RequestEvent) (Body, error) {
	b := Body{}
	if e.Request.Method == "GET" {
		return stringValues(e.Request.URL.Query()), nil
	}
	mediaType, _, _ := mime.ParseMediaType(e.Request.Header.Get("Content-Type"))
	if mediaType == "multipart/form-data" {
		if err := parseMultipartBody(e); err != nil {
			return nil, err
		}
		return stringValues(e.Request.MultipartForm.Value), nil
	}

	// The media type is matched without case, as koa-body and ParseForm do.
	if mediaType == "application/x-www-form-urlencoded" {
		// ParseForm keeps the form, so a form the CSRF check already read is
		// still there.
		if err := e.Request.ParseForm(); err != nil {
			return nil, InvalidRequestError("invalid form body")
		}
		return stringValues(e.Request.PostForm), nil
	}
	raw, err := io.ReadAll(e.Request.Body)
	if err != nil {
		return nil, InvalidRequestError("could not read the request body")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return b, nil
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, InvalidRequestError("request body must be a JSON object")
	}
	return b, nil
}

// ParseMultipart parses a multipart form, with its files over
// router.DefaultMaxMemory on disk. A body over the route's limit is
// apis.ErrRequestEntityTooLarge, which a body without a Content-Length
// only hits while being read.
func ParseMultipart(e *core.RequestEvent) error {
	err := e.Request.ParseMultipartForm(router.DefaultMaxMemory)
	if errors.Is(err, apis.ErrRequestEntityTooLarge) {
		return apis.ErrRequestEntityTooLarge
	}
	return err
}

// parseMultipartBody parses a multipart body once, for the CSRF check and
// ReadBody alike: a body over the route's limit is
// apis.ErrRequestEntityTooLarge, and any other failure an invalid_request.
func parseMultipartBody(e *core.RequestEvent) error {
	if err := ParseMultipart(e); err != nil {
		if errors.Is(err, apis.ErrRequestEntityTooLarge) {
			return err
		}
		return InvalidRequestError("invalid multipart body")
	}
	return nil
}

// stringValues is the first value of each key, as a string.
func stringValues(values map[string][]string) Body {
	b := Body{}
	for k, v := range values {
		if len(v) > 0 {
			b[k], _ = json.Marshal(v[0])
		}
	}
	return b
}

// Has reports whether the key was sent, null included.
func (b Body) Has(key string) bool {
	_, ok := b[key]
	return ok
}

// IsNull reports whether the key was sent as null.
func (b Body) IsNull(key string) bool {
	raw, ok := b[key]
	return ok && string(raw) == "null"
}

// Set reports whether the key was sent with a value other than null.
func (b Body) Set(key string) bool { return b.Has(key) && !b.IsNull(key) }

// Get decodes the key into T. ok is false when the key is missing or null.
func Get[T any](b Body, key string) (v T, ok bool, err error) {
	if !b.Set(key) {
		return v, false, nil
	}
	if err := json.Unmarshal(b[key], &v); err != nil {
		return v, false, ValidationError("%s: invalid value", key)
	}
	return v, true, nil
}

// String returns a string key, or "" when it is missing or null.
func (b Body) String(key string) (string, error) {
	v, _, err := Get[string](b, key)
	return v, err
}

// Icon returns an icon key (zodIconType), "" when it is missing or null.
func (b Body) Icon(key string) (string, error) {
	v, ok, err := Get[string](b, key)
	if ok && !content.ValidIcon(v) {
		return "", ValidationError("%s: Invalid input", key)
	}
	return v, err
}

// Bool returns a boolean key, or fallback when it is missing or null.
func (b Body) Bool(key string, fallback bool) (bool, error) {
	v, ok, err := Get[bool](b, key)
	if !ok {
		return fallback, err
	}
	return v, nil
}

// Required returns a string key that must be sent.
func (b Body) Required(key string) (string, error) {
	v, ok, err := Get[string](b, key)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ValidationError("%s: Required", key)
	}
	return v, nil
}

// ID returns a key that must be a uuid or a urlId slug (zodIdType). Like
// the union's error, one message covers a missing, null or invalid id.
func (b Body) ID(key string) (string, error) {
	id, _, _ := Get[string](b, key)
	if u, s := urls.ParseID(id); u == "" && s == "" {
		return "", ValidationError("%s: Must be a valid UUID or slug", key)
	}
	return id, nil
}

// UUID returns a key that must be a uuid (z.uuid()), in canonical form.
func (b Body) UUID(key string) (string, error) {
	raw, err := b.Required(key)
	if err != nil {
		return "", err
	}
	id, ok := urls.CanonicalUUID(raw)
	if !ok {
		return "", ValidationError("%s: Invalid UUID", key)
	}
	return id, nil
}

// OptionalUUID returns a uuid key, or "" when it is not set or null.
func (b Body) OptionalUUID(key string) (string, error) {
	if !b.Set(key) {
		return "", nil
	}
	return b.UUID(key)
}

// OneOf returns a string key that must be one of values when it is set.
func (b Body) OneOf(key string, values ...string) (string, bool, error) {
	v, ok, err := Get[string](b, key)
	if err != nil || !ok {
		return "", false, err
	}
	for _, allowed := range values {
		if v == allowed {
			return v, true, nil
		}
	}
	return "", false, ValidationError("%s: must be one of %s", key, strings.Join(values, ", "))
}

// Enum returns a string key that must be one of values when it is set, as
// z.enum(values).optional(): null is refused too, unless nullish
// (.nullish()). Errors carry zod's message. ok is false when the key is
// missing or null.
func (b Body) Enum(key string, nullish bool, values ...string) (v string, ok bool, err error) {
	v, ok, err = Get[string](b, key)
	if err != nil || ok && !slices.Contains(values, v) || !nullish && b.IsNull(key) {
		return "", false, ValidationError("%s: %s", key, EnumMessage(values))
	}
	return v, ok, nil
}

// EnumMessage is zod's message for a value outside values. zod quotes each
// value as is, without escaping, and words a one-value enum differently.
func EnumMessage(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = `"` + v + `"`
	}
	if len(quoted) == 1 {
		return "Invalid input: expected " + quoted[0]
	}
	return "Invalid option: expected one of " + strings.Join(quoted, "|")
}

// Pagination is the Node server's pagination middleware state.
type Pagination struct {
	Offset   int
	Limit    int
	NextPath string
}

// Paginate reads limit and offset from the query string or body, with the
// defaults and limits of server/routes/api/middlewares/pagination.ts.
func Paginate(e *core.RequestEvent, b Body) (Pagination, error) {
	return PaginateDefault(e, b, 25)
}

// PaginateDefault is Paginate with another default limit, as
// pagination({ defaultLimit }).
func PaginateDefault(e *core.RequestEvent, b Body, defaultLimit int) (Pagination, error) {
	q := e.Request.URL.Query()
	read := func(key string, fallback int) (int, error) {
		n, set, ok := paginationParam(q.Get(key), b[key])
		switch {
		case !set:
			return fallback, nil
		case !ok:
			return 0, InvalidRequestError(fmt.Sprintf("Pagination %s must be a valid number", key))
		}
		return n, nil
	}
	limit, err := read("limit", defaultLimit)
	if err != nil {
		return Pagination{}, err
	}
	offset, err := read("offset", 0)
	if err != nil {
		return Pagination{}, err
	}
	switch {
	case limit > 100:
		return Pagination{}, InvalidRequestError("Pagination limit is too large (max 100)")
	case limit <= 0:
		return Pagination{}, InvalidRequestError("Pagination limit must be greater than 0")
	case offset < 0:
		return Pagination{}, InvalidRequestError("Pagination offset must be greater than or equal to 0")
	}
	q.Set("limit", strconv.Itoa(limit))
	q.Set("offset", strconv.Itoa(limit+offset))
	return Pagination{
		Offset:   offset,
		Limit:    limit,
		NextPath: e.Request.URL.Path + "?" + q.Encode(),
	}, nil
}

// paginationParam reads a limit or offset as the pagination middleware does:
// from the query string, or else the body, unset when empty (or a falsy JSON
// value), and valid when Number() reads it as a number. Its value is then
// parseInt(value, 10), the integer it starts with, so "1e2" is 1 and "2.9"
// is 2.
func paginationParam(query string, body json.RawMessage) (n int, set, ok bool) {
	raw := query
	if raw == "" && len(body) > 0 {
		var v any
		if json.Unmarshal(body, &v) != nil {
			return 0, true, false
		}
		switch v := v.(type) {
		case nil:
		case string:
			raw = v
		case float64:
			if v == 0 {
				return 0, false, false
			}
			raw = strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			// Number(true) is 1, but parseInt(true) is NaN.
			return 0, v, false
		default:
			return 0, true, false
		}
	}
	if raw == "" {
		return 0, false, false
	}

	// Number() of a decimal string, with an exponent, around whitespace.
	// The 0x, 0o and 0b integers Number() also reads are refused.
	trimmed := strings.TrimSpace(raw)
	if _, err := strconv.ParseFloat(trimmed, 64); err != nil {
		return 0, true, false
	}

	// parseInt(value, 10): the sign and the digits it starts with.
	digits := strings.TrimLeft(trimmed, "+-")
	end := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' })
	if end == -1 {
		end = len(digits)
	}
	if end == 0 {
		return 0, true, false
	}
	// Capped, so that a huge offset cannot overflow the next page's offset
	// (limit + offset).
	n, err := strconv.Atoi(digits[:end])
	if err != nil || n > math.MaxInt32 {
		n = math.MaxInt32 // past any limit
	}
	if strings.HasPrefix(trimmed, "-") {
		n = -n
	}
	return n, true, true
}

// Page returns the pagination with the total, for a response.
func (p Pagination) Page(total int) map[string]any {
	return map[string]any{"offset": p.Offset, "limit": p.Limit, "nextPath": p.NextPath, "total": total}
}

// Info is the pagination of endpoints that do not count their results:
// no total.
func (p Pagination) Info() map[string]any {
	return map[string]any{"offset": p.Offset, "limit": p.Limit, "nextPath": p.NextPath}
}

// PageQuery is paginateQuery. The web app's requests (x-client-version)
// fetch one extra row to tell whether a next page exists and skip the
// count; other clients get the exact total.
func PageQuery[T any](e *core.RequestEvent, p Pagination, find func(offset, limit int) ([]T, error), count func() (int, error)) ([]T, map[string]any, error) {
	if e.Request.Header.Get("x-client-version") != "" {
		results, err := find(p.Offset, p.Limit+1)
		if err != nil {
			return nil, nil, err
		}
		total := p.Offset + len(results)
		if len(results) > p.Limit {
			results = results[:p.Limit]
		}
		return results, p.Page(total), nil
	}
	results, err := find(p.Offset, p.Limit)
	if err != nil {
		return nil, nil, err
	}
	total, err := count()
	if err != nil {
		return nil, nil, err
	}
	return results, p.Page(total), nil
}
