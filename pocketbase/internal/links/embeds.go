package links

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/milesibastos/outline/pocketbase/internal/cache"
	"github.com/milesibastos/outline/pocketbase/internal/env"
	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/urls"
)

// embed is an EmbedDescriptor of shared/editor/embeds as the server sees it:
// its id and the regexes its matcher tries (integration settings, which add
// a regex for a self-hosted domain, only exist in the browser).
type embed struct {
	id      string
	regexes []*regexp.Regexp

	// accept, when set, further checks a regex's submatches. It stands in for
	// the lookaheads of the JavaScript regexes, which Go's regexp lacks.
	accept func(m []string) bool
}

func (e embed) match(url string) bool {
	for _, re := range e.regexes {
		if m := re.FindStringSubmatch(url); m != nil && (e.accept == nil || e.accept(m)) {
			return true
		}
	}
	return false
}

// accepting sets accept.
func (e embed) accepting(accept func(m []string) bool) embed {
	e.accept = accept
	return e
}

func newEmbed(id string, patterns ...string) embed {
	e := embed{id: id}
	for _, p := range patterns {
		e.regexes = append(e.regexes, regexp.MustCompile(p))
	}
	return e
}

const uuidPattern = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`

// embeds are the descriptors in their order in shared/editor/embeds. The
// generic iframe embed, which matches any http(s) URL, is last. They are
// compiled on first use.
var embeds = sync.OnceValue(func() []embed {
	list := []embed{
		newEmbed("airtable", `^https://airtable.com/(?:embed/)?(app.*/)?(shr.*)$`, `^https://airtable.com/(app.*/)?(pag.*)/form$`),
		newEmbed("berrycast", `(?i)^https://(www\.)?berrycast.com/conversations/(.*)$`),
		newEmbed("bilibili", `(?i)^(?:https?://)?(www\.bilibili\.com)/video/([\w\d]+)?(\?\S+)?`),
		newEmbed("camunda", `^https?://modeler.cloud.camunda.io/(?:share|embed)/(.*)$`),
		newEmbed("canva", `^https://(?:www\.)?canva\.com/design/([/a-zA-Z0-9_-]*)$`),
		newEmbed("cawemo", `^https?://cawemo.com/(?:share|embed)/(.*)$`),
		newEmbed("clickup", `^https?://share\.clickup\.com/[a-z]/[a-z]/(.*)/(.*)$`, `^https?://sharing\.clickup\.com/[0-9]+/[a-z]/[a-z]/(.*)/(.*)$`),
		newEmbed("codepen", `^https://codepen.io/(.*?)/(pen|embed)/(.*)$`),
		newEmbed("dbdiagram", `^https://dbdiagram.io/(embed|e|d)/(\w+)(/.*)?$`),

		// (?!proxy)
		newEmbed("diagrams", `^https://viewer\.diagrams\.net/(.*)`).
			accepting(func(m []string) bool { return !strings.HasPrefix(m[1], "proxy") }),
		newEmbed("descript", `^https?://share\.descript\.com/view/(\w+)$`),
		newEmbed("dropbox", `^https?://(www.)?dropbox.com/(s|scl)/(.*)$`),
		newEmbed("figma", `^https://([w.-]+\.)?figma\.com/(file|proto|board|design)/([0-9a-zA-Z]{22,128})(?:/.*)?$`, `^https://([w.-]+\.)?figma\.com/embed(.*)$`),
		newEmbed("framer", `^https://framer.cloud/(.*)$`),

		// ([a-zA-Z\d](?:[a-zA-Z\d]|-(?=[a-zA-Z\d])){0,38}): at most 39 characters.
		newEmbed("github-gist", `^https://gist\.github\.com/([a-zA-Z\d](?:[a-zA-Z\d]|-[a-zA-Z\d])*)/(.*)$`).
			accepting(func(m []string) bool { return len(m[1]) <= 39 }),
		newEmbed("gitlab-snippet", `^https://gitlab\.com/(([a-zA-Z\d-]+)/)*-/snippets/\d+$`),
		newEmbed("gliffy", `^https?://go\.gliffy\.com/go/share/(.*)$`),
		newEmbed("google-maps", `^https?://www\.google\.com/maps/embed\?(.*)$`),
		newEmbed("google-drawings", `^https://docs\.google\.com/drawings/d/(.*)/(edit|preview)(.*)$`),
		newEmbed("google-drive", `^https?://drive\.google\.com/file/d/(.*)$`),
		newEmbed("google-docs", `^https?://docs\.google\.com/document/(.*)$`),
		newEmbed("google-sheets", `^https?://docs\.google\.com/spreadsheets/d/(.*)$`),
		newEmbed("google-slides", `^https?://docs\.google\.com/presentation/d/(.*)$`),
		newEmbed("google-calendar", `^https?://calendar\.google\.com/calendar/embed\?src=(.*)$`),
		newEmbed("google-forms", `^https?://docs\.google\.com/forms/d/(.+)$`),
		newEmbed("google-looker-studio", `^https?://(lookerstudio|datastudio)\.google\.com/(embed|u/0)/reporting/(.*)/page/(.*)(/edit)?$`),
		newEmbed("grist", `^https?://([a-z.-]+\.)?getgrist\.com/(.+)$`),
		newEmbed("instagram", `^https?://www\.instagram\.com/(p|reel)/([\w-]+)(/?utm_source=\w+)?`),
		newEmbed("invision", `^https://(invis\.io/.*|projects\.invisionapp\.com/share/.*)$`, `^https://(opal\.invisionapp\.com/static-signed/live-embed/.*)$`),
		newEmbed("jsfiddle", `^https?://jsfiddle\.net/(.*)/(.*)$`),
		newEmbed("linkedin", `^https://www\.linkedin\.com/(?:posts/.*-(ugcPost|activity)-(\d+)-.*|(embed)/(?:feed/update/urn:li:(?:ugcPost|share):(?:\d+)))`),
		newEmbed("loom", `^https://(www\.)?(use)?loom\.com/(embed|share)/(.*)$`),
		newEmbed("lucidchart",
			`^https?://(www\.|app\.)?(lucidchart\.com|lucid\.app)/documents/(embeddedchart|view|edit)/(?P<chartId>`+uuidPattern+`)(?:.*)?$`,
			`^https?://(www\.|app\.)?(lucid\.app|lucidchart\.com)/lucidchart/(?P<chartId>`+uuidPattern+`)/(embeddedchart|view|edit)(?:.*)?$`),
		newEmbed("marvel", `^https://marvelapp\.com/([A-Za-z0-9-]{6})/?$`),
		newEmbed("mindmeister", `^https://([w.-]+\.)?(mindmeister\.com|mm\.tt)(/maps/public_map_shell)?/(\d+)(\?t=.*)?(/.*)?$`),
		newEmbed("miro", `^https://(realtimeboard|miro)\.com/app/board/(.*)$`),
		newEmbed("mode", `^https://([w.-]+\.)?modeanalytics\.com/(.*)/reports/(.*)$`),
		newEmbed("otter", `^https?://otter\.ai/[su]/(.*)$`),
		newEmbed("pitch",
			`^https?://app\.pitch\.com/app/(?:presentation/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|public/player)/(.*)$`,
			`^https?://pitch\.com/embed/(.*)$`),
		newEmbed("prezi", `^https://prezi\.com/view/(.*)$`),
		newEmbed("scribe", `^https?://scribehow\.com/shared/(.*)$`),
		newEmbed("smartsuite", `^https?://app\.smartsuite\.com/shared/(.*)(?:\?)?(?:.*)$`),
		newEmbed("spotify", `^https?://open\.spotify\.com/(.*)$`),
		newEmbed("tella", `^https?://(?:www\.)?tella\.tv/video/([^/]+)(?:.*)?$`),
		newEmbed("tldraw", `^https?://(beta|www|old)\.tldraw\.com/[rsvopf]+/(.*)`),
		newEmbed("trello", `^https://trello\.com/(c|b)/([^/]*)(.*)?$`),
		newEmbed("typeform", `^https://([A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)\.typeform\.com/to/(.*)$`),
		newEmbed("valtown", `^https?://(?:www.)?val\.town/(?:v|embed)/(.*)$`),
		newEmbed("vimeo", `^(http|https)?://(www\.)?vimeo\.com/(?:channels/(?:\w+/)?|groups/([^/]*)/videos/|)(\d+)(?:/|\?)?([\d\w]+)?`),

		// (?!pin\/): boards and profiles, not pins.
		newEmbed("pinterest",
			`^(?:https?://)?(?:(?:www\.|[a-z]{2}\.)?pinterest\.(?:com|[a-z]{2,3}))/(([^/]+)/([^/]+)/?)$`,
			`^(?:https?://)?(?:(?:www\.|[a-z]{2}\.)?pinterest\.(?:com|[a-z]{2,3}))/(([^/]+)/?)$`).
			accepting(func(m []string) bool { return !strings.HasPrefix(m[1], "pin/") }),
		newEmbed("whimsical", `^https?://whimsical\.com/[0-9a-zA-Z_~-]*-([a-zA-Z0-9]+)/?$`),

		// (?=\/).*(?:watch|embed)?(?:.*v=|v\/|\/) after the host, without the
		// lookahead.
		newEmbed("youtube", `(?i)^(?:https?://)?(?:www\.|m\.)?(?:youtube(?:-nocookie)?\.com|youtu\.be)/(?:.*(?:v=|v/|/))?([a-zA-Z0-9_-]{11})([&?](.*))?$`),
		newEmbed("plant-uml", `(?i)^(?:https?://)?(?:www\.)?editor\.plantuml\.com/uml/([a-zA-Z0-9_-]+)([&?].*)?$`),
		newEmbed("embed", `^https?://(.*)$`),
	}

	// Dropbox is only offered with a Dropbox app.
	if env.Get("DROPBOX_APP_KEY") == "" {
		list = slices.DeleteFunc(list, func(e embed) bool { return e.id == "dropbox" })
	}
	return list
})

// matchingEmbed is getMatchingEmbed: the id of the first embed that matches
// url, or "".
func matchingEmbed(url string) string {
	list := embeds()
	i := slices.IndexFunc(list, func(e embed) bool { return e.match(url) })
	if i < 0 {
		return ""
	}
	return list[i].id
}

// ConvertBareEmbedURLs is convertBareUrlsToEmbedMarkdown: each line that is
// only the URL of a known embed becomes the link [url](url). The generic
// iframe embed, which matches any URL, is not one (matchOnInput: false). As
// in Node, the Markdown parser keeps the line a link: no rule makes embed
// nodes from Markdown (see shared/editor/nodes/Embed.test.ts). Lines inside
// fenced or indented code blocks are code and are left as they are.
func ConvertBareEmbedURLs(text string) string {
	if !strings.Contains(text, "://") {
		return text
	}
	lines := strings.Split(text, "\n")
	inCode := codeBlockLines(lines)
	for i, line := range lines {
		if inCode[i] {
			continue
		}
		if url := strings.TrimFunc(line, urls.IsJSSpace); isBareURL(url) && matchingEmbed(url) != "embed" {
			lines[i] = line[:strings.Index(line, url)] + "[" + url + "](" + url + ")"
		}
	}
	return strings.Join(lines, "\n")
}

var (
	// codeFencePattern is codeFencePattern: the opening line of a fenced
	// code block, its fence and info string.
	codeFencePattern = regexp.MustCompile("^(`{3,}|~{3,})(.*)$")

	// listMarkerPattern is listItemPattern without its \s, which differs
	// in Go (see listItemMarker).
	listMarkerPattern = regexp.MustCompile(`^(?:[-+*]|[0-9]{1,9}[.)])`)

	// thematicBreakPattern is thematicBreakPattern: three or more *, - or _
	// characters, which may be spaced.
	thematicBreakPattern = regexp.MustCompile(`^(?:(?:\*[ \t]*){3,}|(?:-[ \t]*){3,}|(?:_[ \t]*){3,})$`)

	// setextUnderlinePattern is setextUnderlinePattern: the underline of a
	// setext heading.
	setextUnderlinePattern = regexp.MustCompile(`^(?:=+|-+)$`)

	// headingPattern is headingPattern: the start of an ATX heading.
	headingPattern = regexp.MustCompile(`^#{1,6}(?:[ \t]|$)`)
)

// openFence is OpenFence: a fenced code block that is open, the fence that
// opened it and the content indentation of the list item that holds it, or
// 0.
type openFence struct {
	marker string
	indent int
}

// openingFence is openingFence: the fence of a line, without its
// indentation and trailing whitespace, that opens a fenced code block, or
// "".
func openingFence(line string) string {
	m := codeFencePattern.FindStringSubmatch(line)

	// The info string of a backtick fence can not contain backticks.
	if m == nil || (m[1][0] == '`' && strings.Contains(m[2], "`")) {
		return ""
	}
	return m[1]
}

// listItemMarker is listItemMarker: the marker of a line, without its
// indentation and trailing whitespace, that starts a list item, or "". The
// marker is followed by JavaScript whitespace or nothing. After a paragraph
// line, an empty item or an ordered one that does not start at 1 continues
// the paragraph instead.
func listItemMarker(line string, paragraphOpen bool) string {
	loc := listMarkerPattern.FindStringIndex(line)
	if loc == nil {
		return ""
	}
	marker := line[:loc[1]]
	if r, _ := utf8.DecodeRuneInString(line[loc[1]:]); loc[1] < len(line) && !urls.IsJSSpace(r) {
		return ""
	}
	if !paragraphOpen {
		return marker
	}
	if len(line) == len(marker) {
		return ""
	}
	if marker[0] >= '0' && marker[0] <= '9' {
		if n, _ := strconv.Atoi(marker[:len(marker)-1]); n != 1 {
			return ""
		}
	}
	return marker
}

// codeBlockLines is codeBlockLines: whether each line is inside a code
// block as CommonMark parses it, a fenced one (fences included) or an
// indented one, at the top level or in a list item. Lines in blockquotes
// start with ">", so they are never bare URLs and are not followed.
func codeBlockLines(lines []string) []bool {
	result := make([]bool, len(lines))

	// listIndents are the content indentation of each open list item, the
	// innermost last.
	var listIndents []int
	var fence *openFence

	// canStartCode is whether no paragraph is open, so that an indented
	// line starts code; emptyItem whether the previous line was a list item
	// without content.
	canStartCode, emptyItem := true, false
	for i, line := range lines {
		width, rest := splitIndent(line)
		trimmed := strings.TrimRightFunc(rest, urls.IsJSSpace)
		blank := trimmed == ""

		// A line indented less than the list item that holds a fence ends
		// both.
		if fence != nil && (blank || width >= fence.indent) {
			// A closing fence has at least as many of the same character as
			// the opening one, and nothing else, indented less than 4 columns.
			if width-fence.indent < 4 && len(trimmed) >= len(fence.marker) && strings.Trim(trimmed, fence.marker[:1]) == "" {
				fence = nil
			}
			result[i], canStartCode = true, true
			continue
		}
		fence = nil

		if blank {
			// A list item can begin with at most one blank line.
			if emptyItem {
				listIndents = listIndents[:len(listIndents)-1]
			}
			emptyItem, canStartCode = false, true
			continue
		}
		emptyItem = false

		marker := openingFence(trimmed)
		item := listItemMarker(trimmed, !canStartCode)
		thematicBreak := thematicBreakPattern.MatchString(trimmed)
		heading := headingPattern.MatchString(trimmed)

		// A line that continues no paragraph, or starts a block, closes the
		// list items it is not indented into.
		if canStartCode || marker != "" || item != "" || thematicBreak || heading || strings.HasPrefix(trimmed, ">") {
			for len(listIndents) > 0 && width < listIndents[len(listIndents)-1] {
				listIndents = listIndents[:len(listIndents)-1]
			}
		}
		indent := 0
		if len(listIndents) > 0 {
			indent = listIndents[len(listIndents)-1]
		}

		// Indented 4 columns into its list item, a line is code, unless it
		// continues a paragraph.
		if width-indent >= 4 {
			result[i] = canStartCode
			continue
		}

		switch {
		case marker != "":
			fence = &openFence{marker: marker, indent: indent}
			result[i], canStartCode = true, true
		case thematicBreak || (!canStartCode && width >= indent && setextUnderlinePattern.MatchString(trimmed)):
			canStartCode = true
		case item != "":
			after, content := splitIndent(trimmed[len(item):])
			spaces := after
			if after == 0 || after > 4 || content == "" {
				spaces = 1
			}
			itemIndent := width + len(item) + spaces
			listIndents = append(listIndents, itemIndent)

			// A list item can start with a fenced code block.
			itemFence := ""
			if after <= 4 {
				itemFence = openingFence(content)
			}
			if itemFence != "" {
				fence = &openFence{marker: itemFence, indent: itemIndent}
				result[i] = true
			}
			emptyItem = content == ""
			canStartCode = emptyItem || itemFence != ""
		default:
			canStartCode = heading
		}
	}
	return result
}

// splitIndent is splitIndent: the indentation of line in columns, with tabs
// stopping at multiples of 4 as in CommonMark, and the line without it.
func splitIndent(line string) (width int, rest string) {
	i := 0
	for ; i < len(line); i++ {
		switch line[i] {
		case ' ':
			width++
		case '\t':
			width += 4 - width%4
		default:
			return width, line[i:]
		}
	}
	return width, ""
}

// isBareURL is bareUrlPattern (/^https?:\/\/\S+$/) on a trimmed line.
func isBareURL(s string) bool {
	rest, ok := strings.CutPrefix(s, "https://")
	if !ok {
		rest, ok = strings.CutPrefix(s, "http://")
	}
	return ok && rest != "" && !strings.ContainsFunc(rest, urls.IsJSSpace)
}

// embedCheck is EmbedCheckResult.
type embedCheck struct {
	Embeddable bool   `json:"embeddable"`
	Reason     string `json:"reason,omitempty"`
}

// checkEmbeddability is server/utils/embeds.ts: whether url can be shown in
// an iframe. Known embeds can; other URLs are fetched and their framing
// headers read.
func checkEmbeddability(ctx context.Context, url string) embedCheck {
	switch matchingEmbed(url) {
	case "":
		return embedCheck{Reason: "no-match"}
	case "embed":
		return cachedFetchCheck(ctx, url)
	default:
		// A known embed.
		return embedCheck{Embeddable: true}
	}
}

// cachedFetchCheck is fetchCheck cached for a day, as urls.checkEmbed's
// CacheHelper.getDataOrSet: concurrent checks of a URL fetch it once. The
// result is shared and stored, so the fetch is not canceled with the request
// that starts it (fetchCheck bounds it), and the key holds a hash of url so
// that a long one is not kept in memory.
func cachedFetchCheck(ctx context.Context, url string) embedCheck {
	ctx = context.WithoutCancel(ctx)
	sum := sha256.Sum256([]byte(url))
	result, _, _ := cache.GetOrSet(cache.Default, "embed:"+hex.EncodeToString(sum[:]), cache.DefaultTTL, func() (embedCheck, bool, error) {
		return fetchCheck(ctx, url), true, nil
	})
	return result
}

// fetchCheck requests url and reads its framing headers.
func fetchCheck(ctx context.Context, url string) embedCheck {
	// GET, as HEAD is unreliable for many servers.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return embedCheck{Embeddable: true, Reason: "timeout"}
	}
	req.Header.Set("User-Agent", fetch.UserAgent)
	res, err := httpClient.Do(req)
	if err != nil {
		// On timeout or network error, be optimistic and allow embedding.
		return embedCheck{Embeddable: true, Reason: "timeout"}
	}
	res.Body.Close()

	h := res.Header
	switch {
	case res.StatusCode >= 400:
		return embedCheck{Reason: "http-error"}
	case blockedByXFrameOptions(strings.Join(h.Values("X-Frame-Options"), ",")):
		return embedCheck{Reason: "x-frame-options"}
	case blockedByCSP(strings.Join(h.Values("Content-Security-Policy"), ",")):
		return embedCheck{Reason: "csp-frame-ancestors"}
	case blockedByCOEP(strings.Join(h.Values("Cross-Origin-Embedder-Policy"), ", ")):
		return embedCheck{Reason: "coep"}
	}
	return embedCheck{Embeddable: true}
}

// blockedByXFrameOptions is isBlockedByXFrameOptions: DENY, SAMEORIGIN and
// the deprecated ALLOW-FROM all keep this server from framing the page.
func blockedByXFrameOptions(value string) bool {
	for option := range strings.SplitSeq(value, ",") {
		o := strings.ToUpper(strings.TrimSpace(option))
		if o == "DENY" || o == "SAMEORIGIN" || strings.HasPrefix(o, "ALLOW-FROM") {
			return true
		}
	}
	return false
}

// blockedByCSP is isBlockedByCSP: whether a policy's first frame-ancestors
// directive leaves this server out.
func blockedByCSP(value string) bool {
	for policy := range strings.SplitSeq(value, ",") {
		// No directive leaves sources empty, which blocks nothing.
		var sources []string
		for directive := range strings.SplitSeq(policy, ";") {
			parts := strings.Fields(directive)
			if len(parts) > 0 && strings.EqualFold(parts[0], "frame-ancestors") {
				sources = parts[1:]
				break
			}
		}
		if len(sources) == 1 && (sources[0] == "'none'" || sources[0] == "'self'") {
			return true
		}
		if slices.Contains(sources, "*") {
			continue
		}

		// Specific origins, which are unlikely to list this server.
		if slices.ContainsFunc(sources, func(s string) bool { return s != "'self'" && s != "'none'" }) {
			return true
		}
	}
	return false
}

// blockedByCOEP is isBlockedByCOEP: any policy but unsafe-none.
func blockedByCOEP(value string) bool {
	return value != "" && strings.ToLower(strings.TrimSpace(value)) != "unsafe-none"
}
