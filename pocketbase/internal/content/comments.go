package content

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The comment conversions need the editor's comment schema and parser, so
// they are served by the sidecar too (server/sidecar/comments.ts).

// DocumentSource is a stored document in the forms it has: base64 Y.js
// state, ProseMirror content or legacy markdown text. The sidecar reads
// the content first, then the state, then the text.
type DocumentSource struct {
	State   string `json:"state,omitempty"`
	Content Data   `json:"content,omitempty"`
	Text    string `json:"text,omitempty"`
}

// CommentAnchor is where to anchor a new inline comment: AnchorText (with
// AnchorPrefix and AnchorSuffix to pick an occurrence) or AnchorNodeID, the
// hash of a node (ProsemirrorHelper.getNodeHash).
type CommentAnchor struct {
	DocumentSource
	CommentID    string `json:"commentId"`
	UserID       string `json:"userId"`
	AnchorText   string `json:"anchorText,omitempty"`
	AnchorPrefix string `json:"anchorPrefix,omitempty"`
	AnchorSuffix string `json:"anchorSuffix,omitempty"`
	AnchorNodeID string `json:"anchorNodeId,omitempty"`
}

// Anchored is a document after a comment mark was added: its new Y.js
// state (base64) and content.
type Anchored struct {
	State   string `json:"state"`
	Content Data   `json:"content"`
}

// CommentMark is a comment mark in a document and the text it covers.
type CommentMark struct {
	ID     string `json:"id"`
	UserID string `json:"userId"`
	Text   string `json:"text"`
}

// Comments are the conversions of the comments.* endpoints. Sidecar and
// Stub implement them.
type Comments interface {
	// PrepareComment returns a comment's data from the request's text
	// (markdown, parsed with the comment parser) or data (validated against
	// the comment schema when sent, nil when not). It refuses invalid or
	// empty data and comments over the maximum length with a validation
	// error.
	PrepareComment(ctx context.Context, data Data, text string) (Data, error)

	// AnchorComment adds a new comment's mark to a document. A document
	// without state gets state built from its content. It returns nil when
	// the mark could not be applied, and a validation error when the anchor
	// is not in the document.
	AnchorComment(ctx context.Context, a CommentAnchor) (*Anchored, error)

	// CommentMarks lists the comment marks of a document
	// (DocumentHelper.getCommentMarks).
	CommentMarks(ctx context.Context, doc DocumentSource) ([]CommentMark, error)
}

var (
	_ Comments = (*Sidecar)(nil)
	_ Comments = (*Stub)(nil)
)

// ValidationMessage returns the message of the sidecar refusing the input
// (see IsValidation).
func ValidationMessage(err error) (string, bool) {
	var se *Error
	if errors.As(err, &se) && se.Status == http.StatusBadRequest {
		return se.Message, true
	}
	return "", false
}

// AnchorText is ProsemirrorHelper.getAnchorTextForComment: the texts of the
// comment's marks joined, or false when the comment has no mark.
func AnchorText(marks []CommentMark, commentID string) (string, bool) {
	var b strings.Builder
	found := false
	for _, m := range marks {
		if m.ID == commentID {
			found = true
			b.WriteString(m.Text)
		}
	}
	return b.String(), found
}

// Mentions is ProsemirrorHelper.parseMentions for one mention type: the ids
// of the mention nodes of that type, each once, in document order.
func Mentions(data Data, mentionType string) []string {
	var doc mentionNode
	if json.Unmarshal(data, &doc) != nil {
		return nil
	}
	var ids []string
	seen := map[string]bool{}
	var walk func(n mentionNode)
	walk = func(n mentionNode) {
		if n.Type == "mention" {
			if n.Attrs.Type == mentionType && !seen[n.Attrs.ID] {
				seen[n.Attrs.ID] = true
				ids = append(ids, n.Attrs.ID)
			}
			return
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(doc)
	return ids
}

type mentionNode struct {
	Type  string `json:"type"`
	Attrs struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"attrs"`
	Content []mentionNode `json:"content"`
}

func (s *Sidecar) PrepareComment(ctx context.Context, data Data, text string) (Data, error) {
	in := map[string]any{}
	if data != nil {
		in["data"] = data
	}
	if text != "" {
		in["text"] = text
	}
	var out struct{ Data Data }
	err := s.call(ctx, "comments.prepare", in, &out)
	return out.Data, err
}

func (s *Sidecar) AnchorComment(ctx context.Context, a CommentAnchor) (*Anchored, error) {
	var out struct {
		State   *string
		Content Data
	}
	if err := s.call(ctx, "comments.anchor", a, &out); err != nil {
		return nil, err
	}
	if out.State == nil {
		return nil, nil
	}
	return &Anchored{State: *out.State, Content: out.Content}, nil
}

func (s *Sidecar) CommentMarks(ctx context.Context, doc DocumentSource) ([]CommentMark, error) {
	var out struct{ Marks []CommentMark }
	err := s.call(ctx, "documents.commentMarks", doc, &out)
	return out.Marks, err
}

// commentNodes are the nodes the stub accepts in comments, standing in for
// the comment schema.
var commentNodes = map[string]bool{
	"doc": true, "paragraph": true, "text": true, "hard_break": true, "image": true,
	"mention": true, "emoji": true, "bullet_list": true, "ordered_list": true,
	"checkbox_list": true, "list_item": true, "checkbox_item": true,
	"code_block": true, "code_fence": true, "blockquote": true,
}

// commentMaxLength is CommentValidation.maxLength.
const commentMaxLength = 10_000

func validation(msg string) error {
	return &Error{Status: 400, ID: "validation_error", Message: msg}
}

// PrepareComment checks data against a list of comment nodes and parses
// text as plain paragraphs.
func (s *Stub) PrepareComment(ctx context.Context, data Data, text string) (Data, error) {
	if data != nil {
		var doc stubNode
		if json.Unmarshal(data, &doc) != nil || doc.Type != "doc" || !doc.allowed() || !doc.hasContent() {
			return nil, validation("data: Invalid data")
		}
	}
	if text != "" {
		var err error
		if data, err = s.MarkdownToProsemirror(ctx, text); err != nil {
			return nil, err
		}
	}
	if data == nil {
		return nil, validation("One of data or text is required")
	}
	plain, err := plainText(data)
	if err != nil {
		return nil, err
	}
	if utf8.RuneCountInString(plain) > commentMaxLength {
		return nil, validation("Comment must be less than 10000 characters (data)")
	}
	return data, nil
}

// AnchorComment marks the first text node containing AnchorText, or the
// first node whose attrs.src is AnchorNodeID: the stub has no node hashes.
// Its state is base64 of the content JSON, as elsewhere in Stub.
func (s *Stub) AnchorComment(ctx context.Context, a CommentAnchor) (*Anchored, error) {
	doc, err := s.source(ctx, a.DocumentSource)
	if err != nil {
		return nil, err
	}
	mark := stubNode{Type: "comment", Attrs: map[string]any{"id": a.CommentID, "userId": a.UserID, "draft": false, "resolved": false}}
	switch {
	case a.AnchorText != "":
		if !doc.markText(a.AnchorText, mark) {
			return nil, validation("anchorText was not found in the document")
		}
	case a.AnchorNodeID != "":
		if !doc.markNode(a.AnchorNodeID, mark) {
			return nil, validation("anchorNodeId was not found in the document")
		}
	default:
		return nil, nil
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return &Anchored{State: base64.StdEncoding.EncodeToString(data), Content: data}, nil
}

// CommentMarks lists the comment marks on text nodes and in attrs.marks.
func (s *Stub) CommentMarks(ctx context.Context, src DocumentSource) ([]CommentMark, error) {
	doc, err := s.source(ctx, src)
	if err != nil {
		return nil, err
	}
	var out []CommentMark
	var walk func(n stubNode)
	walk = func(n stubNode) {
		attrMarks, _ := n.Attrs["marks"].([]any)
		for _, m := range n.Marks {
			if m.Type == "comment" {
				out = append(out, CommentMark{ID: str(m.Attrs["id"]), UserID: str(m.Attrs["userId"]), Text: n.Text})
			}
		}
		for _, m := range attrMarks {
			if m, _ := m.(map[string]any); m["type"] == "comment" {
				attrs, _ := m["attrs"].(map[string]any)
				out = append(out, CommentMark{ID: str(attrs["id"]), UserID: str(attrs["userId"])})
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(*doc)
	return out, nil
}

func (s *Stub) source(ctx context.Context, src DocumentSource) (*stubNode, error) {
	data, err := DocumentData(ctx, s, src.Content, src.State, src.Text)
	if err != nil {
		return nil, err
	}
	doc := &stubNode{}
	return doc, json.Unmarshal(data, doc)
}

// stubNode is a ProseMirror node with its attributes and marks.
type stubNode struct {
	Type    string         `json:"type"`
	Text    string         `json:"text,omitempty"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Marks   []stubNode     `json:"marks,omitempty"`
	Content []stubNode     `json:"content,omitempty"`
}

func (n *stubNode) allowed() bool {
	if !commentNodes[n.Type] {
		return false
	}
	for i := range n.Content {
		if !n.Content[i].allowed() {
			return false
		}
	}
	return true
}

// hasContent is ProsemirrorHelper.hasText's opposite of empty: some text
// that is not whitespace, or a leaf node such as an image or mention.
func (n *stubNode) hasContent() bool {
	if n.Type == "text" {
		return strings.TrimFunc(n.Text, unicode.IsSpace) != ""
	}
	if len(n.Content) == 0 && n.Type != "doc" && n.Type != "paragraph" && n.Type != "hard_break" {
		return true
	}
	for i := range n.Content {
		if n.Content[i].hasContent() {
			return true
		}
	}
	return false
}

// markText splits the first text node containing text so the occurrence
// carries the mark.
func (n *stubNode) markText(text string, mark stubNode) bool {
	for i, c := range n.Content {
		if c.Type == "text" {
			at := strings.Index(c.Text, text)
			if at < 0 {
				continue
			}
			var parts []stubNode
			for _, p := range []struct {
				text   string
				marked bool
			}{{c.Text[:at], false}, {text, true}, {c.Text[at+len(text):], false}} {
				if p.text == "" {
					continue
				}
				part := stubNode{Type: "text", Text: p.text, Marks: c.Marks}
				if p.marked {
					part.Marks = append(append([]stubNode(nil), c.Marks...), mark)
				}
				parts = append(parts, part)
			}
			n.Content = append(n.Content[:i], append(parts, n.Content[i+1:]...)...)
			return true
		}
		if n.Content[i].markText(text, mark) {
			return true
		}
	}
	return false
}

// markNode adds the mark to attrs.marks of the first node whose src is id.
func (n *stubNode) markNode(id string, mark stubNode) bool {
	if n.Type != "text" && str(n.Attrs["src"]) == id {
		marks, _ := n.Attrs["marks"].([]any)
		n.Attrs["marks"] = append(marks, map[string]any{"type": mark.Type, "attrs": mark.Attrs})
		return true
	}
	for i := range n.Content {
		if n.Content[i].markNode(id, mark) {
			return true
		}
	}
	return false
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
