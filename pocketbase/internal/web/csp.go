package web

import (
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/hook"
)

// cspConfig holds the sources of the Content Security Policy that come
// from the environment (createCSPMiddleware in server/middlewares/csp.ts).
type cspConfig struct {
	defaultSrc []string
	scriptSrc  []string
	styleSrc   []string
	objectSrc  []string
	// unsafeInline replaces the nonce (DEVELOPMENT_UNSAFE_INLINE_CSP).
	unsafeInline bool
	// timingAllowOrigin is appHeaders' Timing-Allow-Origin.
	timingAllowOrigin string

	fileStorage       string
	s3AccelerateURL   string
	s3UploadBucketURL string
}

func cspConfigFromLookup(cfg Config, getenv func(string) string) cspConfig {
	baseURL := strings.TrimSuffix(cfg.Auth.URL, "/")
	c := cspConfig{
		defaultSrc:        []string{"'self'"},
		styleSrc:          []string{"'self'", "'unsafe-inline'"},
		objectSrc:         []string{baseURL, "'self'"},
		unsafeInline:      getenv("DEVELOPMENT_UNSAFE_INLINE_CSP") == "true",
		fileStorage:       getenv("FILE_STORAGE"),
		s3AccelerateURL:   getenv("AWS_S3_ACCELERATE_URL"),
		s3UploadBucketURL: getenv("AWS_S3_UPLOAD_BUCKET_URL"),
	}
	if cfg.Auth.CloudHosted {
		c.scriptSrc = append(c.scriptSrc, "www.googletagmanager.com", "cdn.zapier.com")
		c.styleSrc = append(c.styleSrc, "cdn.zapier.com")
	}
	if !cfg.isProduction() {
		port, vite := ":"+strconv.Itoa(cfg.Port), ":"+strconv.Itoa(cfg.Port+1)
		c.scriptSrc = append(c.scriptSrc, strings.Replace(baseURL, port, vite, 1), "localhost"+vite)
	} else {
		c.scriptSrc = append(c.scriptSrc, baseURL)
	}
	if getenv("GOOGLE_ANALYTICS_ID") != "" {
		c.scriptSrc = append(c.scriptSrc, "www.googletagmanager.com", "www.google-analytics.com")
	}
	if cfg.CDNURL != "" {
		c.scriptSrc = append(c.scriptSrc, cfg.CDNURL)
		c.styleSrc = append(c.styleSrc, cfg.CDNURL)
		c.defaultSrc = append(c.defaultSrc, cfg.CDNURL)
	}
	c.objectSrc = append(c.objectSrc, bucketOrigins(getenv)...)
	if u, err := url.Parse(getenv("AWS_CLOUDFRONT_URL")); err == nil && u.Scheme != "" && u.Host != "" {
		c.objectSrc = append(c.objectSrc, u.Scheme+"://"+u.Host)
	}

	c.timingAllowOrigin = baseURL
	if getenv("SENTRY_DSN") != "" {
		c.timingAllowOrigin += ", https://sentry.io"
	}
	return c
}

// bucketOrigins is getBucketOrigins in csp.ts: the origins attachments are
// read from, with and without the bucket subdomain.
func bucketOrigins(getenv func(string) string) []string {
	if v := getenv("AWS_S3_ACCELERATE_URL"); v != "" {
		if u, err := url.Parse(v); err == nil {
			return []string{u.Scheme + "://" + u.Host}
		}
		return nil
	}
	u, err := url.Parse(getenv("AWS_S3_UPLOAD_BUCKET_URL"))
	if err != nil || u.Host == "" {
		return nil
	}
	bucket := getenv("AWS_S3_UPLOAD_BUCKET_NAME")
	host := strings.TrimPrefix(u.Host, bucket+".")
	if bucket == "" {
		host = u.Host
	}
	origins := []string{u.Scheme + "://" + host}
	// Without path-style the S3 client signs URLs on the bucket subdomain.
	if bucket != "" && getenv("AWS_S3_FORCE_PATH_STYLE") == "false" {
		origins = append(origins, u.Scheme+"://"+bucket+"."+host)
	}
	return origins
}

const nonceKey = "webCSPNonce"

// skipHeaders lists the path prefixes that are not browser pages: the API,
// PocketBase's dashboard and the sidecar's routes. The Node server applies
// these headers after mounting /api.
var skipHeaders = []string{"/api/", "/_/", "/internal/", "/collaboration/"}

// headers sets the headers of browser pages: the policy with a fresh nonce
// (csp.ts), helmet's Referrer-Policy and X-DNS-Prefetch-Control
// (server/services/web.ts) and appHeaders' Timing-Allow-Origin. A route
// that loads more scripts writes the policy again with writeCSP.
func (s *server) headers() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineWebHeaders",
		Func: func(e *core.RequestEvent) error {
			p := e.Request.URL.Path
			if slices.ContainsFunc(skipHeaders, func(prefix string) bool { return strings.HasPrefix(p, prefix) }) {
				return e.Next()
			}
			b := make([]byte, 16)
			_, _ = rand.Read(b)
			nonce := hex.EncodeToString(b)
			e.Set(nonceKey, nonce)

			h := e.Response.Header()
			s.writeCSP(e, nonce, nil)
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("X-DNS-Prefetch-Control", "on")
			h.Set("Timing-Allow-Origin", s.cfg.csp.timingAllowOrigin)
			if s.cfg.isDevelopment() {
				h.Set("Document-Policy", "js-profiling")
			}
			return e.Next()
		},
	}
}

func cspNonce(e *core.RequestEvent) string {
	nonce, _ := e.Get(nonceKey).(string)
	return nonce
}

// writeCSP sets the Content-Security-Policy header, allowing scriptSrc in
// addition to the configured script sources (allowScriptSrc).
func (s *server) writeCSP(e *core.RequestEvent, nonce string, scriptSrc []string) {
	c := s.cfg.csp
	scripts := slices.Concat(c.scriptSrc,
		// The service worker imports the workbox runtime from /static on the
		// document's host, which may be a custom domain.
		[]string{e.Request.Host + "/static/"}, scriptSrc)
	if c.unsafeInline {
		scripts = append(scripts, "'unsafe-inline'")
	} else {
		scripts = append(scripts, "'nonce-"+nonce+"'")
	}

	directives := [][]string{
		{"base-uri", "'none'"},
		append([]string{"default-src"}, uniq(c.defaultSrc)...),
		append([]string{"style-src"}, uniq(c.styleSrc)...),
		append([]string{"script-src"}, uniq(scripts)...),
		{"media-src", "*", "data:", "blob:"},
		{"img-src", "*", "data:", "blob:"},
		{"frame-src", "*", "data:"},
		{"worker-src", "'self'"},
		append([]string{"object-src"}, uniq(c.objectSrc)...),
		// Not limited: self plus websockets does not work in Safari
		// (https://bugs.webkit.org/show_bug.cgi?id=201591).
		{"connect-src", "*"},
		{"frame-ancestors", "'self'"},
	}
	parts := make([]string, len(directives))
	for i, d := range directives {
		parts[i] = strings.Join(d, " ")
	}
	e.Response.Header().Set("Content-Security-Policy", strings.Join(parts, ";"))
}

// uniq drops repeated and empty values, keeping the first of each.
func uniq(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}
