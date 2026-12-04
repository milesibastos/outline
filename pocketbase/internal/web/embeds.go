package web

import (
	"net/http"
	"net/url"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// This file is server/routes/embeds.ts: the pages that the editor frames to
// embed GitLab snippets, GitHub gists, Dropbox files and Pinterest boards.
// Each loads the provider's script under a policy that allows it, resizes
// its frame through postMessage, and leaves when it is not framed.

// embedProviders build the embed pages, by path, for an https url (as
// given, escaped, and parsed) of their provider; false for any other.
var embedProviders = map[string]func(s *server, u string, parsed *url.URL, host string) (embedPage, bool){
	"/embeds/gitlab": func(_ *server, u string, _ *url.URL, host string) (embedPage, bool) {
		return embedPage{
			sources: cspSources{script: []string{"gitlab.com"}, style: []string{"gitlab.com"}},
			style:   "body { margin: 0; .gitlab-embed-snippets { margin: 0; } }",
			body:    `<script type="text/javascript" src="` + u + `.js"></script>`,
		}, host == "gitlab.com"
	},
	"/embeds/github": func(_ *server, _ string, parsed *url.URL, host string) (embedPage, bool) {
		id := "undefined"
		if parts := strings.Split(parsed.EscapedPath(), "/"); len(parts) > 2 {
			id = parts[2]
		}
		return embedPage{
			sources: cspSources{script: []string{"gist.github.com"}, style: []string{"github.githubassets.com"}},
			style:   "*{ font-size:12px; } body { margin: 0; } .gist .blob-wrapper.data { max-height:300px; overflow:auto; }",
			body:    `<script type="text/javascript" src="https://gist.github.com/` + id + `.js"></script>`,
		}, host == "gist.github.com"
	},
	"/embeds/dropbox": func(s *server, _ string, parsed *url.URL, host string) (embedPage, bool) {
		return embedPage{
			sources: cspSources{script: []string{"www.dropbox.com"}},
			style:   "body { margin: 0; }",
			body: `<a href="` + parsed.String() + `" class="dropbox-embed">
<script type="text/javascript" src="https://www.dropbox.com/static/api/2/dropins.js"
id="dropboxjs" data-app-key="` + s.cfg.getenv("DROPBOX_APP_KEY") + `"></script>`,
		}, host == "www.dropbox.com"
	},
	"/embeds/pinterest": func(_ *server, u string, parsed *url.URL, host string) (embedPage, bool) {
		var parts []string
		for _, p := range strings.Split(parsed.EscapedPath(), "/") {
			if p != "" {
				parts = append(parts, p)
			}
		}
		pinType := "embedBoard"
		if len(parts) == 1 || len(parts) == 2 && strings.HasPrefix(parts[1], "_") {
			pinType = "embedUser"
		}
		pinterest := []string{"assets.pinterest.com", "widgets.pinterest.com"}
		return embedPage{
			sources: cspSources{script: pinterest, style: pinterest},
			style:   pinterestStyle,
			body: `<div class="pinterest-container">
  <a
    data-pin-do="` + pinType + `"
    data-pin-board-width="100%"
    href="` + u + `"
    style="width:100%;max-width:none;"
  ></a>
</div>
<script type="text/javascript" async defer src="https://assets.pinterest.com/js/pinit.js"></script>`,
			closeHTML: true,
		}, host == "pinterest.com" || strings.HasSuffix(host, ".pinterest.com")
	},
}

// embed is renderEmbed. A url of another provider than the path's falls
// through to the app.
func (s *server) embed(e *core.RequestEvent) error {
	raw := "undefined"
	if q := e.Request.URL.Query(); q.Has("url") {
		raw = q.Get("url")
	}
	u := urls.EscapeHTML(raw)
	if u == "" {
		return api.InvalidRequestError("url is required")
	}
	// As WHATWG's parser does, ignore the C0 controls and spaces around the
	// url and the tabs and newlines in it.
	parsed, err := url.Parse(urlNewlines.Replace(strings.TrimFunc(u, func(r rune) bool { return r <= ' ' })))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" && parsed.Opaque == "" && hostSchemes[parsed.Scheme] {
		return api.InvalidRequestError("Invalid URL provided")
	}
	host := strings.TrimSuffix(asciiLower(parsed.Host), ":443")
	build, ok := embedProviders[e.Request.URL.Path]
	if ok && parsed.Scheme == "https" {
		if page, ok := build(s, u, parsed, host); ok {
			return s.writeEmbed(e, page)
		}
	}
	return s.app(e)
}

// hostSchemes are the special schemes whose urls WHATWG's parser rejects
// without a host. Other urls without one, such as file:///x, are valid and
// fall through to the app.
var hostSchemes = map[string]bool{"http": true, "https": true, "ws": true, "wss": true, "ftp": true}

// urlNewlines removes the tabs and newlines that WHATWG's parser ignores
// anywhere in a url.
var urlNewlines = strings.NewReplacer("\t", "", "\n", "", "\r", "")

// asciiLower lowercases the ASCII letters of s only, as WHATWG's parser does
// before it maps the rest of a host. strings.ToLower would also fold
// letters such as U+0130 to "i", so that a host the browser resolves
// elsewhere would pass for a provider's.
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// embedPage is what an embed page varies in.
type embedPage struct {
	sources cspSources

	// style is the page's stylesheet and body what loads the provider's
	// script.
	style, body string

	// closeHTML ends the page with </html>, which only Pinterest's has.
	closeHTML bool
}

// writeEmbed answers with the embed page, under a policy that allows its
// provider's sources.
func (s *server) writeEmbed(e *core.RequestEvent, p embedPage) error {
	s.writeCSP(e, p.sources, false)
	e.Response.Header().Set("X-Frame-Options", "sameorigin")
	nonce := cspNonce(e)

	body := `
<html>
<head>
<style>` + p.style + `</style>
<base target="_parent">
<script nonce="` + nonce + `">
  if (window.self === window.top) {
    window.location.href = window.location.origin;
  }
</script>
</head>
<body>
` + p.body + `
<script nonce="` + nonce + `">
  const resizeObserver = new ResizeObserver((entries) => {
    for (const entry of entries) {
      window.parent.postMessage({ "type": "frame-resized", "value": entry.contentRect.height }, '*');
    }
  });
  resizeObserver.observe(document.body);
</script>
</body>
`
	if p.closeHTML {
		body += "</html>"
	}
	return e.HTML(http.StatusOK, body)
}

// pinterestStyle makes Pinterest's widget fill the frame, in both color
// schemes. Unlike the others, it is a block of lines.
const pinterestStyle = `
  html, body, iframe {
    margin: 0;
    padding: 0;
    width: 100%;
    min-height: 100px;
  }
  .pinterest-container {
    width: 100%;
    max-width: 100vw;
    display: flex;
    justify-content: center;
  }

  .pinterest-container > span {
    width: 100% !important;
    max-width: none !important;
  }

  .pinterest-container iframe {
    width: 100% !important;
    max-width: none !important;
  }

  span[class*="_bd"] {
    height: 100% !important;
  }

  @media (prefers-color-scheme: dark) {
    .pinterest-container > span {
      border-color: rgb(35, 38, 41) !important;
      background-color: rgb(22, 25, 28) !important;
    }

    [class$="_pinner"],
    [class$="_board"] {
      color: #e6e6e6 !important;
    }
    [class$="_button"] {
      border-color: rgb(38, 42, 50) !important;
      background-color: rgba(3, 58, 120, 0.1) !important;
    }
  }
`
