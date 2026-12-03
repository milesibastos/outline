package api

// This file is the text/html branch of Koa's onerror (server/onerror.ts),
// with server/static/error.prod.html.

import (
	_ "embed"
	"html"
	"strconv"
	"strings"
)

//go:embed error.html
var errorPage string

// errorHTML is the error page for an error, as a browser that prefers HTML
// gets it.
func errorHTML(ae *Error) string {
	return strings.NewReplacer(
		"//inject-message//", html.EscapeString(ae.Message),
		"//inject-status//", strconv.Itoa(ae.Status),
	).Replace(errorPage)
}

// prefersHTML is ctx.accepts("json", "html") === "html": whether the
// Accept header ranks text/html above application/json. A tie, or no
// Accept header, is JSON.
func prefersHTML(accept string) bool {
	if strings.TrimSpace(accept) == "" {
		return false
	}
	h, j := AcceptRank(accept, "text/html"), AcceptRank(accept, "application/json")
	return h.Q > 0 && h.Better(j) && !j.Better(h)
}

// Rank is how an Accept header ranks a media type: its quality, how
// specific the matching entry is and where it is.
type Rank struct {
	Q           float64
	specificity int
	index       int
}

// Better is whether a ranks above b, the earlier entry winning a tie.
func (a Rank) Better(b Rank) bool {
	if a.Q != b.Q {
		return a.Q > b.Q
	}
	if a.specificity != b.specificity {
		return a.specificity > b.specificity
	}
	return a.index <= b.index
}

// AcceptRank finds the Accept entry that best matches the media type, as
// the negotiator package does.
func AcceptRank(accept, mediaType string) Rank {
	typ, sub, _ := strings.Cut(mediaType, "/")
	best := Rank{index: -1}
	for i, entry := range strings.Split(accept, ",") {
		params := strings.Split(strings.TrimSpace(entry), ";")
		t, s, _ := strings.Cut(strings.ToLower(strings.TrimSpace(params[0])), "/")
		q := 1.0
		for _, p := range params[1:] {
			if v, ok := strings.CutPrefix(strings.TrimSpace(p), "q="); ok {
				q, _ = strconv.ParseFloat(v, 64)
			}
		}
		specificity := 0
		switch {
		case t == typ && s == sub:
			specificity = 2
		case t == typ && s == "*":
			specificity = 1
		case t == "*" && s == "*":
		default:
			continue
		}
		if best.index < 0 || specificity > best.specificity || (specificity == best.specificity && q > best.Q) {
			best = Rank{Q: q, specificity: specificity, index: i}
		}
	}
	if best.index < 0 {
		return Rank{index: 1 << 30}
	}
	return best
}
