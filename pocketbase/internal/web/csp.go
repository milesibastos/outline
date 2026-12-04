package web

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/list"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
)

// cspPolicy is the Content Security Policy of createCSPMiddleware in
// server/middlewares/csp.ts. Only style-src and script-src vary by
// request, so the directives around them are joined once.
type cspPolicy struct {
	// head ends before style-src, tail starts after script-src.
	head, tail string

	// style is the style-src directive of a response that adds no sources.
	style string

	// styleSrc and scriptSrc are the configured style and script sources.
	styleSrc, scriptSrc []string

	// unsafeInline replaces the nonce (DEVELOPMENT_UNSAFE_INLINE_CSP).
	unsafeInline bool
}

func newCSPPolicy(cfg Config, viteURL string) cspPolicy {
	getenv := cfg.getenv
	defaultSrc := []string{"'self'"}
	styleSrc := []string{"'self'", "'unsafe-inline'"}
	objectSrc := []string{cfg.Auth.URL, "'self'"}
	var scriptSrc []string

	if cfg.Auth.CloudHosted {
		scriptSrc = append(scriptSrc, "www.googletagmanager.com", "cdn.zapier.com")
		styleSrc = append(styleSrc, "cdn.zapier.com")
	}
	if cfg.isProduction() {
		scriptSrc = append(scriptSrc, cfg.Auth.URL)
	} else {
		// Vite's dev server.
		scriptSrc = append(scriptSrc, viteURL, "localhost:"+strconv.Itoa(cfg.Port+1))
	}
	if getenv("GOOGLE_ANALYTICS_ID") != "" {
		scriptSrc = append(scriptSrc, "www.googletagmanager.com", "www.google-analytics.com")
	}
	if cfg.CDNURL != "" {
		scriptSrc = append(scriptSrc, cfg.CDNURL)
		styleSrc = append(styleSrc, cfg.CDNURL)
		defaultSrc = append(defaultSrc, cfg.CDNURL)
	}
	objectSrc = append(objectSrc, bucketOrigins(getenv)...)
	if u, err := url.Parse(getenv("AWS_CLOUDFRONT_URL")); err == nil && u.Scheme != "" && u.Host != "" {
		objectSrc = append(objectSrc, u.Scheme+"://"+u.Host)
	}

	directive := func(name string, values ...string) string {
		return strings.Join(append([]string{name}, list.NonzeroUniques(values)...), " ")
	}
	return cspPolicy{
		head: strings.Join([]string{
			directive("base-uri", "'none'"),
			directive("default-src", defaultSrc...),
		}, ";"),
		tail: ";" + strings.Join([]string{
			directive("media-src", "*", "data:", "blob:"),
			directive("img-src", "*", "data:", "blob:"),
			directive("frame-src", "*", "data:"),
			directive("worker-src", "'self'"),
			directive("object-src", objectSrc...),

			// Not limited: self plus websockets does not work in Safari
			// (https://bugs.webkit.org/show_bug.cgi?id=201591).
			directive("connect-src", "*"),
		}, ";"),
		style:        directive("style-src", styleSrc...),
		styleSrc:     styleSrc,
		scriptSrc:    scriptSrc,
		unsafeInline: envBool(getenv, "DEVELOPMENT_UNSAFE_INLINE_CSP", false),
	}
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
	host := u.Host
	if bucket != "" {
		host = strings.TrimPrefix(host, bucket+".")
	}
	origins := []string{u.Scheme + "://" + host}

	// Without path-style the S3 client signs URLs on the bucket subdomain.
	if bucket != "" && !envBool(getenv, "AWS_S3_FORCE_PATH_STYLE", true) {
		origins = append(origins, u.Scheme+"://"+bucket+"."+host)
	}
	return origins
}

// cspSources are the sources a response allows on top of the policy's
// (allowScriptSrc and allowStyleSrc).
type cspSources struct {
	script, style []string
}

// header is the policy for a request on host, allowing the extra sources
// and scripts carrying nonce. Unless framable (allowFraming), only the same
// origin may embed the page.
func (p cspPolicy) header(host, nonce string, extra cspSources, framable bool) string {
	// The service worker imports the workbox runtime from /static on the
	// document's host, which may be a custom domain.
	scripts := slices.Concat(p.scriptSrc, []string{host + "/static/"}, extra.script)
	if p.unsafeInline {
		scripts = append(scripts, "'unsafe-inline'")
	} else {
		scripts = append(scripts, "'nonce-"+nonce+"'")
	}
	style := p.style
	if len(extra.style) > 0 {
		style = "style-src " + strings.Join(list.NonzeroUniques(slices.Concat(p.styleSrc, extra.style)), " ")
	}
	policy := p.head + ";" + style + ";script-src " + strings.Join(list.NonzeroUniques(scripts), " ") + p.tail
	if !framable {
		policy += ";frame-ancestors 'self'"
	}
	return policy
}

const nonceKey = "webCSPNonce"

// headers sets the headers of the pages and assets: the policy with a fresh
// nonce (csp.ts), helmet's Referrer-Policy and X-DNS-Prefetch-Control
// (server/services/web.ts) and appHeaders' Timing-Allow-Origin. A route
// that loads more scripts writes the policy again with writeCSP.
func (s *server) headers() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "outlineWebHeaders",
		Func: func(e *core.RequestEvent) error {
			nonce := security.RandomStringWithAlphabet(32, "0123456789abcdef")
			e.Set(nonceKey, nonce)

			h := e.Response.Header()
			s.writeCSP(e, cspSources{}, false)
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("X-DNS-Prefetch-Control", "on")
			h.Set("Timing-Allow-Origin", s.timingAllowOrigin)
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

// writeCSP sets the Content-Security-Policy header, allowing extra in
// addition to the configured sources, and any site to embed the page when
// framable.
func (s *server) writeCSP(e *core.RequestEvent, extra cspSources, framable bool) {
	e.Response.Header().Set("Content-Security-Policy", s.csp.header(e.Request.Host, cspNonce(e), extra, framable))
}
