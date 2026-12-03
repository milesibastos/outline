package web

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/pocketbase/pocketbase/core"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// This file is server/routes/embeds.ts: the pages that the editor frames to
// embed GitLab snippets, GitHub gists, Dropbox files and Pinterest boards.
// Each loads the provider's script under a policy that allows it, resizes
// its frame through postMessage, and leaves when it is not framed.

// embedPaths are the embed pages, by path.
var embedPaths = []string{"/embeds/gitlab", "/embeds/github", "/embeds/dropbox", "/embeds/pinterest"}

// escapeHTML is the escape-html package, which embeds.ts escapes the url
// with before parsing it.
var escapeHTML = strings.NewReplacer(`"`, "&quot;", "&", "&amp;", "'", "&#39;", "<", "&lt;", ">", "&gt;").Replace

// embed is renderEmbed. A url of another provider than the path's falls
// through to the app.
func (s *server) embed(e *core.RequestEvent) error {
	raw := "undefined"
	if q := e.Request.URL.Query(); q.Has("url") {
		raw = q.Get("url")
	}
	u := escapeHTML(raw)
	if u == "" {
		return api.InvalidRequestError("url is required")
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" && parsed.Opaque == "" {
		return api.InvalidRequestError("Invalid URL provided")
	}
	host := strings.TrimSuffix(strings.ToLower(parsed.Host), ":443")
	if parsed.Scheme != "https" {
		return s.app(e)
	}

	var page embedPage
	switch {
	case host == "gitlab.com" && e.Request.URL.Path == "/embeds/gitlab":
		page = embedPage{
			sources: cspSources{script: []string{"gitlab.com"}, style: []string{"gitlab.com"}},
			style:   "body { margin: 0; .gitlab-embed-snippets { margin: 0; } }",
			body:    `<script type="text/javascript" src="` + u + `.js"></script>`,
		}
	case host == "gist.github.com" && e.Request.URL.Path == "/embeds/github":
		id := "undefined"
		if parts := strings.Split(parsed.EscapedPath(), "/"); len(parts) > 2 {
			id = parts[2]
		}
		page = embedPage{
			sources: cspSources{script: []string{"gist.github.com"}, style: []string{"github.githubassets.com"}},
			style:   "*{ font-size:12px; } body { margin: 0; } .gist .blob-wrapper.data { max-height:300px; overflow:auto; }",
			body:    `<script type="text/javascript" src="https://gist.github.com/` + id + `.js"></script>`,
		}
	case host == "www.dropbox.com" && e.Request.URL.Path == "/embeds/dropbox":
		page = embedPage{
			sources: cspSources{script: []string{"www.dropbox.com"}},
			style:   "body { margin: 0; }",
			body: `<a href="` + parsed.String() + `" class="dropbox-embed">
<script type="text/javascript" src="https://www.dropbox.com/static/api/2/dropins.js"
id="dropboxjs" data-app-key="` + s.cfg.getenv("DROPBOX_APP_KEY") + `"></script>`,
		}
	case (host == "pinterest.com" || strings.HasSuffix(host, ".pinterest.com")) && e.Request.URL.Path == "/embeds/pinterest":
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
		page = embedPage{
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
		}
	default:
		return s.app(e)
	}
	return s.writeEmbed(e, page)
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

	// The style line of Pinterest's page is a block of its own.
	style := "<style>" + p.style + "</style>"
	if p.closeHTML {
		style = "<style>\n" + p.style + "\n</style>"
	}
	body := `
<html>
<head>
` + style + `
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
// schemes.
const pinterestStyle = `  html, body, iframe {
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
  }`
