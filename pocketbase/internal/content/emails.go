package content

import (
	"context"
	"html"
	"strings"
)

// SnippetKind is what EmailSnippet shows of a document.
type SnippetKind string

const (
	// SnippetContent is the whole content, as htmlForData renders a
	// comment.
	SnippetContent SnippetKind = "content"
	// SnippetLeading is the first blocks (leadingSnippet), for a published
	// document.
	SnippetLeading SnippetKind = "leading"
	// SnippetMention is the block around the first mention that Before
	// did not have (mentionSnippet).
	SnippetMention SnippetKind = "mention"
	// SnippetDiff is the changes from Before (diffSnippet).
	SnippetDiff SnippetKind = "diff"
)

// MentionFilter selects the mentions of one user or group.
type MentionFilter struct {
	Type    string `json:"type"`
	ModelID string `json:"modelId"`
}

// EmailSnippet asks for the HTML of document content shown in a
// notification email (server/sidecar/emails.ts).
type EmailSnippet struct {
	Kind    SnippetKind    `json:"kind"`
	Content Data           `json:"content"`
	Before  Data           `json:"before,omitempty"`
	Mention *MentionFilter `json:"mention,omitempty"`
	// BaseURL makes relative links absolute.
	BaseURL string `json:"baseUrl,omitempty"`
	// HeadingPrefix is the document's headingPrefix preference.
	HeadingPrefix string `json:"headingPrefix,omitempty"`
}

// Snippets renders document content for emails. Sidecar and Stub
// implement it.
type Snippets interface {
	// EmailSnippet returns the snippet's HTML with its CSS inlined, or ""
	// when there is nothing to show: no content, no new mention or no
	// change.
	EmailSnippet(ctx context.Context, s EmailSnippet) (string, error)
}

var (
	_ Snippets = (*Sidecar)(nil)
	_ Snippets = (*Stub)(nil)
)

func (s *Sidecar) EmailSnippet(ctx context.Context, in EmailSnippet) (string, error) {
	var out struct{ HTML *string }
	if err := s.call(ctx, "emails.snippet", in, &out); err != nil || out.HTML == nil {
		return "", err
	}
	return *out.HTML, nil
}

// EmailSnippet records the request and returns the content's text as
// paragraphs: a diff shows nothing without Before or when it is equal, and
// the other kinds show the whole content.
func (s *Stub) EmailSnippet(_ context.Context, in EmailSnippet) (string, error) {
	s.Snippets = append(s.Snippets, in)
	if in.Kind == SnippetDiff && (in.Before == nil || Equal(in.Before, in.Content)) {
		return "", nil
	}
	text, err := plainText(in.Content)
	if err != nil || text == "" {
		return "", err
	}
	var b strings.Builder
	for _, p := range strings.Split(text, "\n\n") {
		b.WriteString("<p>" + html.EscapeString(p) + "</p>")
	}
	return b.String(), nil
}
