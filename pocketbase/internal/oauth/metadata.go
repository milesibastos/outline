package oauth

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"golang.org/x/net/idna"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/auth"
	"github.com/milesibastos/outline/pocketbase/internal/policy"
)

// This file ports server/utils/oauth/ClientMetadataHelper.ts: OAuth clients
// identified by a client ID metadata document (CIMD). The client sends an
// https URL as its client_id, and the document at that URL describes it.
// https://datatracker.ietf.org/doc/draft-ietf-oauth-client-id-metadata-document/

const (
	// metadataFetchTimeout is the longest a metadata document may take.
	metadataFetchTimeout = 5 * time.Second
	// maxMetadataDocumentSize is the largest metadata document, in bytes.
	maxMetadataDocumentSize = 5 * 1024
	// minMetadataCacheDuration and maxMetadataCacheDuration bound how long
	// a fetched document is used before it is fetched again.
	minMetadataCacheDuration = 5 * time.Minute
	maxMetadataCacheDuration = 24 * time.Hour
)

// errInvalidClientMetadata is InvalidClientMetadataError: the document
// could not be fetched or is not valid.
func errInvalidClientMetadata(format string, args ...any) error {
	return &api.Error{Status: http.StatusUnprocessableEntity, ID: "invalid_client_metadata", Message: fmt.Sprintf(format, args...)}
}

// findOrFetchClient is findOrFetchByClientId: the client with the public
// client_id, for the actor. A metadata document client is fetched when
// there is no cached copy or it has expired. It returns nil when there is
// no such client, the client_id is not a valid metadata document URL or
// metadata documents are turned off; an AuthorizationError when the
// actor's team has turned MCP off; and an invalid_client_metadata error
// when the document cannot be fetched or is not valid.
func (h *handlers) findOrFetchClient(ctx context.Context, app core.App, clientID string, actor *policy.Actor) (*Client, error) {
	if !IsMetadataDocumentClientID(clientID) {
		return FindClientByClientID(app, clientID)
	}
	if h.cfg.DisableCIMD {
		return nil, nil
	}
	// Metadata documents only serve MCP, so do not fetch one for a team that
	// has turned it off.
	if actor.Preference("mcp") == false {
		return nil, api.AuthorizationError()
	}
	if !IsValidClientIDURL(clientID) {
		return nil, nil
	}

	existing, err := FindClientByClientID(app, clientID)
	if err != nil {
		return nil, err
	}
	if existing != nil && existing.GetDateTime("metadataExpiresAt").Time().After(time.Now()) {
		return existing, nil
	}

	// Users can upload content to this installation, so a document hosted
	// here could impersonate a client.
	u, _ := url.Parse(clientID)
	if installation, err := h.isInstallationHost(app, u.Hostname()); installation || err != nil {
		return nil, err
	}

	// An existing client is kept when the fetch fails, so that issued tokens
	// continue to work, but it cannot be authorized again until a fetch
	// succeeds.
	doc, err := h.fetchMetadataDocument(ctx, app, clientID)
	if err != nil {
		return nil, err
	}
	client, err := h.saveMetadataClient(app, clientID, existing, doc)
	if err != nil || client == nil {
		return nil, err
	}
	if doc.logoURI != "" {
		h.scheduleLogoUpload(app, client.Id, doc.logoURI)
	}
	return client, nil
}

// IsValidClientIDURL is isValidClientIdUrl: whether clientID is a valid
// metadata document URL. It must use https and have a path (a root path is
// allowed), and must not have a fragment, userinfo or dot path segments.
func IsValidClientIDURL(clientID string) bool {
	if utf8.RuneCountInString(clientID) > MaxClientIDLength {
		return false
	}
	// URL parsers treat backslashes as separators and remove tabs and
	// newlines, which would hide dot segments from the raw path check below.
	if strings.ContainsFunc(clientID, func(r rune) bool {
		return r == '\\' || r < 0x20 || r == 0x7f || r == '\uFEFF' || unicode.IsSpace(r)
	}) {
		return false
	}
	u, err := url.Parse(clientID)
	if err != nil || u.Hostname() == "" || !IsMetadataDocumentClientID(clientID) || strings.Contains(clientID, "#") {
		return false
	}
	// A parsed URL drops empty userinfo, as in "https://@host", so look for
	// the delimiter in the raw authority instead. Parsers also resolve dot
	// segments, so the raw path is inspected below.
	rest := strings.TrimPrefix(clientID, MetadataDocumentPrefix)
	end := strings.IndexAny(rest, "/?")
	if end < 0 {
		end = len(rest)
	}
	authority, path := rest[:end], rest[end:]
	if strings.Contains(authority, "@") {
		return false
	}
	// A trailing dot names the same host, so it could bypass host checks.
	if strings.HasSuffix(u.Hostname(), ".") {
		return false
	}
	if path, _, _ = strings.Cut(path, "?"); path == "" {
		return false
	}
	return !slices.ContainsFunc(strings.Split(path, "/"), func(segment string) bool {
		segment = percentDot.ReplaceAllString(segment, ".")
		return segment == "." || segment == ".."
	})
}

var percentDot = regexp.MustCompile(`(?i)%2e`)

// isInstallationHost is isInstallationHost: whether hostname serves this
// installation or its file storage, including workspace subdomains, custom
// workspace domains and custom share domains.
func (h *handlers) isInstallationHost(app core.App, hostname string) (bool, error) {
	host := hostname

	// The HTTP client maps a non-ASCII host as IDNA lookups do, so fullwidth
	// letters, fullwidth dots or ignored characters can name an ASCII host of
	// this installation. Check the host it connects to, as the Node server's
	// URL parser does; one it cannot map is never fetched.
	if strings.ContainsFunc(host, func(r rune) bool { return r >= utf8.RuneSelf }) {
		ascii, err := idna.Lookup.ToASCII(host)
		if err != nil {
			return true, nil
		}
		host = ascii
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if !auth.IsCustomDomain(h.deps.Auth, host) {
		return true, nil
	}
	for _, raw := range append([]string{h.deps.Auth.URL}, h.cfg.StorageURLs...) {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" && strings.ToLower(u.Hostname()) == host {
			return true, nil
		}
	}
	// The domain indexes only cover non-empty domains, so say so for SQLite
	// to use them.
	nonEmpty := dbx.NewExp("[[domain]] != ''")
	teams, err := app.CountRecords("teams", dbx.HashExp{"domain": host, "deletedAt": ""}, nonEmpty)
	if err != nil || teams > 0 {
		return teams > 0, err
	}
	shares, err := app.CountRecords("shares", dbx.HashExp{"domain": host}, nonEmpty)
	return shares > 0, err
}

// metadataDocument is the part of a validated metadata document that is
// kept, and when the cached copy expires.
type metadataDocument struct {
	clientID, clientName string
	redirectURIs         []string
	clientURI, logoURI   string
	expiresAt            time.Time
}

// get sends a GET request for a URL a client supplied, with the
// installation's address filtering, no redirects and a timeout, and reads
// up to limit bytes of the response body.
func (h *handlers) get(ctx context.Context, rawURL, accept string, limit int64, timeout time.Duration) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", accept)
	res, err := h.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(body)) > limit {
		return nil, nil, fmt.Errorf("content size at %s over limit: %d", rawURL, limit)
	}
	return res, body, nil
}

var jsonContentType = regexp.MustCompile(`(?i)^application/(?:[\w.-]+\+)?json$`)

// fetchMetadataDocument is fetchMetadataDocument: the validated document
// at clientID. Only a 200 response with a valid document is accepted.
func (h *handlers) fetchMetadataDocument(ctx context.Context, app core.App, clientID string) (metadataDocument, error) {
	res, body, err := h.get(ctx, clientID, "application/json", maxMetadataDocumentSize, metadataFetchTimeout)
	if err != nil {
		// Network errors can describe internal hosts, so they are only
		// logged.
		app.Logger().Warn("Failed to fetch OAuth client metadata document", "clientId", clientID, "error", err)
		return metadataDocument{}, errInvalidClientMetadata("The client metadata document could not be fetched")
	}
	if res.StatusCode != http.StatusOK {
		return metadataDocument{}, errInvalidClientMetadata("The client metadata document responded with status %d", res.StatusCode)
	}

	contentType := "an unknown type"
	// Repeated headers are joined, as fetch's Headers.get joins them, so a
	// second content type is not ignored.
	if values := res.Header.Values("Content-Type"); len(values) > 0 {
		mediaType, _, _ := strings.Cut(strings.Join(values, ", "), ";")
		contentType = strings.TrimSpace(mediaType)
	}
	if !jsonContentType.MatchString(contentType) {
		return metadataDocument{}, errInvalidClientMetadata("The client metadata document must be JSON, not %s", contentType)
	}

	var raw any
	if err := json.Unmarshal(body, &raw); err != nil {
		return metadataDocument{}, errInvalidClientMetadata("The client metadata document is not valid JSON")
	}
	doc, err := parseMetadataDocument(raw)
	if err != nil {
		return metadataDocument{}, err
	}
	if doc.clientID != clientID {
		return metadataDocument{}, errInvalidClientMetadata("The client_id in the client metadata document does not match its URL")
	}
	doc.expiresAt = cacheExpiry(res.Header, time.Now())
	return doc, nil
}

// privateKeyMembers are the JWK members that hold private or symmetric key
// material (RFC 7518 §6).
var privateKeyMembers = []string{"d", "p", "q", "dp", "dq", "qi", "oth", "k"}

// parseMetadataDocument validates a document as MetadataDocumentSchema
// does, reporting the first problem as zod words it.
func parseMetadataDocument(raw any) (metadataDocument, error) {
	invalid := func(path, msg string) error {
		return errInvalidClientMetadata("The client metadata document is invalid: %s %s", cmp.Or(path, "document"), msg)
	}
	expected := func(path, want string, v any) error {
		return invalid(path, fmt.Sprintf("Invalid input: expected %s, received %s", want, jsonType(v)))
	}
	length := func(path, kind string, n, min, max int) error {
		unit := "characters"
		if kind == "array" {
			unit = "items"
		}
		if n < min {
			return invalid(path, fmt.Sprintf("Too small: expected %s to have >=%d %s", kind, min, unit))
		}
		if n > max {
			return invalid(path, fmt.Sprintf("Too big: expected %s to have <=%d %s", kind, max, unit))
		}
		return nil
	}
	// str reads a string member; optional ones are checked for presence
	// first.
	str := func(m map[string]any, key string) (string, error) {
		v := field(m, key)
		s, ok := v.(string)
		if !ok {
			return "", expected(key, "string", v)
		}
		return s, nil
	}
	httpsURL := func(m map[string]any, key string, max int) (string, error) {
		if _, ok := m[key]; !ok {
			return "", nil
		}
		s, err := str(m, key)
		if err != nil {
			return "", err
		}
		if !isAbsoluteURL(s) || !strings.HasPrefix(strings.ToLower(s), "https:") {
			return "", invalid(key, "Invalid URL")
		}
		return s, length(key, "string", utf8.RuneCountInString(s), 0, max)
	}

	var doc metadataDocument
	m, ok := raw.(map[string]any)
	if !ok {
		return doc, expected("", "object", raw)
	}
	var err error
	if doc.clientID, err = str(m, "client_id"); err != nil {
		return doc, err
	}
	if doc.clientName, err = str(m, "client_name"); err != nil {
		return doc, err
	}
	if err := length("client_name", "string", utf8.RuneCountInString(doc.clientName), 1, MaxNameLength); err != nil {
		return doc, err
	}

	uris, ok := m["redirect_uris"].([]any)
	if !ok {
		return doc, expected("redirect_uris", "array", field(m, "redirect_uris"))
	}
	for i, v := range uris {
		path := fmt.Sprintf("redirect_uris.%d", i)
		s, ok := v.(string)
		if !ok {
			return doc, expected(path, "string", v)
		}
		if err := length(path, "string", utf8.RuneCountInString(s), 0, MaxRedirectURILength); err != nil {
			return doc, err
		}
		if !IsValidRedirectURI(s) {
			return doc, invalid(path, "Invalid redirect URI")
		}
		doc.redirectURIs = append(doc.redirectURIs, s)
	}
	if err := length("redirect_uris", "array", len(uris), 1, MaxRedirectURIs); err != nil {
		return doc, err
	}

	if doc.clientURI, err = httpsURL(m, "client_uri", MaxDeveloperURLLength); err != nil {
		return doc, err
	}
	if doc.logoURI, err = httpsURL(m, "logo_uri", MaxAvatarURLLength); err != nil {
		return doc, err
	}

	// Clients can list several methods, with the singular field as their
	// preference. Only public clients are supported, so "none" must be one
	// of them.
	methods := []string{"none"}
	if _, ok := m["token_endpoint_auth_method"]; ok {
		method, err := str(m, "token_endpoint_auth_method")
		if err != nil {
			return doc, err
		}
		methods = []string{method}
	}
	if v, ok := m["token_endpoint_auth_methods_supported"]; ok {
		list, ok := v.([]any)
		if !ok {
			return doc, expected("token_endpoint_auth_methods_supported", "array", v)
		}
		methods = methods[:0]
		for i, item := range list {
			s, ok := item.(string)
			if !ok {
				return doc, expected(fmt.Sprintf("token_endpoint_auth_methods_supported.%d", i), "string", item)
			}
			methods = append(methods, s)
		}
	}

	if v, ok := m["client_secret"]; ok {
		return doc, expected("client_secret", "never", v)
	}
	// Public keys are ignored, but a document with private key material is
	// invalid and must not be cached (draft section 4.1).
	if v, ok := m["jwks"]; ok {
		jwks, ok := v.(map[string]any)
		if !ok {
			return doc, expected("jwks", "object", v)
		}
		keys, ok := jwks["keys"].([]any)
		if !ok {
			return doc, expected("jwks.keys", "array", field(jwks, "keys"))
		}
		for i, k := range keys {
			path := fmt.Sprintf("jwks.keys.%d", i)
			key, ok := k.(map[string]any)
			if !ok {
				return doc, expected(path, "record", k)
			}
			if slices.ContainsFunc(privateKeyMembers, func(member string) bool { _, ok := key[member]; return ok }) {
				return doc, invalid(path, "jwks must not contain private key material")
			}
		}
	}
	if v, ok := m["client_secret_expires_at"]; ok {
		return doc, expected("client_secret_expires_at", "never", v)
	}

	if !slices.Contains(methods, "none") {
		return doc, invalid("token_endpoint_auth_method", "must allow the none method")
	}
	return doc, nil
}

// undefined stands for a missing member of a JSON object.
type undefined struct{}

// field is the member of m, or undefined.
func field(m map[string]any, key string) any {
	if v, ok := m[key]; ok {
		return v
	}
	return undefined{}
}

// jsonType names the type of a decoded JSON value as zod does.
func jsonType(v any) string {
	switch v.(type) {
	case undefined:
		return "undefined"
	case nil:
		return "null"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	case []any:
		return "array"
	default:
		return "object"
	}
}

var (
	maxAgeDirective = regexp.MustCompile(`^max-age\s*=\s*"?(\d+)"?$`)
	leadingInt      = regexp.MustCompile(`^\s*([+-]?\d+)`)
)

// cacheExpiry is cacheExpiry: when a document fetched at now expires,
// using HTTP caching semantics. no-store and no-cache expire it at once.
// Otherwise the freshness lifetime comes from max-age or Expires, less the
// current age of the response, clamped between the minimum and maximum
// cache durations.
func cacheExpiry(header http.Header, now time.Time) time.Time {
	var maxAge []string
	for _, d := range strings.Split(strings.ToLower(header.Get("Cache-Control")), ",") {
		d = strings.TrimSpace(d)
		if d == "no-store" || strings.HasPrefix(d, "no-cache") {
			return now
		}
		if maxAge == nil {
			maxAge = maxAgeDirective.FindStringSubmatch(d)
		}
	}

	// Milliseconds, as the Node server computes them.
	nowMs := float64(now.UnixMilli())
	responseTime := nowMs
	if date, err := http.ParseTime(header.Get("Date")); err == nil {
		responseTime = float64(date.UnixMilli())
	}
	// The current age is the larger of the Age header and the time since
	// the Date header (RFC 9111 section 4.2.3).
	ageHeader := 0.0
	if m := leadingInt.FindStringSubmatch(header.Get("Age")); m != nil {
		ageHeader, _ = strconv.ParseFloat(m[1], 64)
	}
	age := math.Max(ageHeader*1000, nowMs-responseTime)

	duration := 0.0
	if maxAge != nil {
		seconds, _ := strconv.ParseFloat(maxAge[1], 64)
		duration = seconds * 1000
	} else if expires := header.Get("Expires"); expires != "" {
		if at, err := http.ParseTime(expires); err == nil {
			duration = float64(at.UnixMilli()) - responseTime
		}
	}
	duration -= age

	duration = min(max(duration, float64(minMetadataCacheDuration.Milliseconds())), float64(maxMetadataCacheDuration.Milliseconds()))
	return now.Add(time.Duration(duration) * time.Millisecond)
}

// saveMetadataClient is saveClient: it creates or updates the cached
// client of a metadata document, and returns nil when the existing client
// was deleted meanwhile. The logo is not stored here; a background task
// copies it to file storage.
func (h *handlers) saveMetadataClient(app core.App, clientID string, existing *Client, doc metadataDocument) (*Client, error) {
	data := map[string]any{
		"name":              doc.clientName,
		"redirectUris":      doc.redirectURIs,
		"developerUrl":      doc.clientURI,
		"clientType":        ClientPublic,
		"published":         false,
		"metadataExpiresAt": doc.expiresAt,
	}
	if doc.logoURI == "" {
		data["avatarUrl"] = ""
	}

	if existing != nil {
		// The document took a while to fetch, and a save writes every field,
		// so the client is reloaded in the save's transaction rather than
		// write back what changed meanwhile, such as a copied logo or a
		// delete. A client deleted meanwhile is not found.
		var saved *Client
		err := app.RunInTransaction(func(tx core.App) error {
			fresh, err := FindClient(tx, existing.Id)
			if err != nil || fresh == nil {
				return err
			}
			fresh.Load(data)
			if err := tx.Save(fresh.Record); err != nil {
				return err
			}
			saved = fresh
			return nil
		})
		return saved, err
	}

	data["clientId"] = clientID
	c, _, err := NewClient(app, h.deps.SecretKey, data)
	if err != nil {
		return nil, err
	}
	if err := app.Save(c.Record); err != nil {
		// A concurrent request for the same URL created the row first.
		if found, _ := FindClientByClientID(app, clientID); found != nil {
			return found, nil
		}
		return nil, err
	}
	return &c, nil
}
