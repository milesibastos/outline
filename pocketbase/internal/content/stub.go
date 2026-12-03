package content

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"html"
	"path"
	"regexp"
	"strings"
)

// Stub is a Converter and Collaboration for tests. It treats markdown as
// plain paragraphs and keeps no Y.js: its "state" is base64 of the content
// JSON. Reloads and disconnects are recorded.
type Stub struct {
	Reloaded     []string
	Disconnected []DisconnectTarget

	// Snippets are the email snippets asked for.
	Snippets []EmailSnippet

	// Language is what DetectLanguage returns.
	Language string

	// ImportError, when set, is what ConvertImport fails with.
	ImportError error

	// ImportContent, when set, is the content ConvertImport returns.
	ImportContent Data

	// Converted are the options of each ConvertDocument.
	Converted []ConvertOptions

	// ReloadError, when set, is what Reload fails with, after recording
	// the reload.
	ReloadError error

	// OnRestoreRevision, when set, runs first in each RestoreRevision.
	OnRestoreRevision func(RevisionRestore)

	// OnApplyUpdate, when set, runs first in each ApplyUpdate.
	OnApplyUpdate func(Update)
}

type node struct {
	Type    string         `json:"type"`
	Text    string         `json:"text,omitempty"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Content []node         `json:"content,omitempty"`
}

func (s *Stub) MarkdownToProsemirror(_ context.Context, markdown string) (Data, error) {
	return json.Marshal(paragraphs(markdown, func(p string) []node { return []node{{Type: "text", Text: p}} }))
}

func (s *Stub) ProsemirrorToMarkdown(_ context.Context, content Data, opts MarkdownOptions) (string, error) {
	text, err := plainText(content)
	if opts.Title != nil {
		text = "# " + *opts.Title + "\n\n" + text
	}
	return text, err
}

func (s *Stub) ProsemirrorToRawMarkdown(_ context.Context, content Data) (string, error) {
	return plainText(content)
}

// ProsemirrorToHTML renders the text of content as paragraphs, with the
// title as a heading.
func (s *Stub) ProsemirrorToHTML(_ context.Context, content Data, opts HTMLOptions) (string, error) {
	text, err := plainText(content)
	var b strings.Builder
	b.WriteString("<html><body>")
	if opts.Title != "" {
		b.WriteString("<h1>" + html.EscapeString(opts.Title) + "</h1>")
	}
	for _, p := range strings.Split(text, "\n\n") {
		b.WriteString("<p>" + html.EscapeString(p) + "</p>")
	}
	b.WriteString("</body></html>")
	return b.String(), err
}

// ProsemirrorToStaticHTML renders the text of content as paragraphs in an
// article, with the title as a heading.
func (s *Stub) ProsemirrorToStaticHTML(_ context.Context, content Data, opts HTMLOptions) (string, error) {
	text, err := plainText(content)
	var b strings.Builder
	b.WriteString("<article>")
	if opts.Title != "" {
		b.WriteString(`<h1 dir="ltr">` + html.EscapeString(opts.Title) + "</h1>")
	}
	b.WriteString(`<div id="content" class="ProseMirror exported">`)
	for _, p := range strings.Split(text, "\n\n") {
		b.WriteString("<p>" + html.EscapeString(p) + "</p>")
	}
	b.WriteString("</div></article>")
	return b.String(), err
}

// DetectLanguage returns Language, set by tests.
func (s *Stub) DetectLanguage(context.Context, Data) (string, error) {
	return s.Language, nil
}

func (s *Stub) ProsemirrorToPlainText(_ context.Context, content Data) (string, error) {
	return plainText(content)
}

func (s *Stub) StateToProsemirror(_ context.Context, state string) (Data, error) {
	return base64.StdEncoding.DecodeString(state)
}

func (s *Stub) ProsemirrorToState(_ context.Context, content Data) (string, error) {
	return base64.StdEncoding.EncodeToString(content), nil
}

// RestoreRevision gives the revision's content (or its text as
// paragraphs) with the trailing paragraph the sidecar adds after a last
// block that is not a paragraph or heading, and stub state when the
// document has state.
func (s *Stub) RestoreRevision(ctx context.Context, r RevisionRestore) (*Updated, error) {
	if s.OnRestoreRevision != nil {
		s.OnRestoreRevision(r)
	}
	content := r.Revision.Content
	if len(content) == 0 {
		var err error
		if content, err = s.MarkdownToProsemirror(ctx, r.Revision.Text); err != nil {
			return nil, err
		}
	}
	content, err := withTrailingParagraph(content)
	if err != nil {
		return nil, err
	}
	text, err := plainText(content)
	if err != nil {
		return nil, err
	}
	out := &Updated{Content: content, Text: text}
	if r.State != "" {
		out.State, _ = s.ProsemirrorToState(ctx, content)
	}
	return out, nil
}

// ConvertImport reads the file as markdown. A first line "# <title>" is the
// title, otherwise the file name without its extension. It fails with
// ImportError when set.
func (s *Stub) ConvertImport(ctx context.Context, f ImportFile) (*ConvertedImport, error) {
	if s.ImportError != nil {
		return nil, s.ImportError
	}
	title, text, ok := cutHeading(string(f.Data))
	if !ok {
		title = strings.TrimSuffix(f.FileName, path.Ext(f.FileName))
	}
	content, err := s.MarkdownToProsemirror(ctx, text)
	if err != nil {
		return nil, err
	}
	return &ConvertedImport{Content: s.importContent(content), Title: title}, nil
}

// ConvertDocument reads the file as markdown, as ConvertImport does, but
// with no title unless the first line is a heading and ExtractTitle is set.
// It records the options and applies no Transform.
// Mention markdown, @[label](mention://<id>/document/<modelId>), becomes a
// mention node and image markdown an image node, so that importers' links
// and files can be followed.
func (s *Stub) ConvertDocument(_ context.Context, f ImportFile, opts ConvertOptions) (*ConvertedImport, error) {
	s.Converted = append(s.Converted, opts)
	if s.ImportError != nil {
		return nil, s.ImportError
	}
	text, title := string(f.Data), ""
	if opts.ExtractTitle {
		if heading, rest, ok := cutHeading(text); ok {
			title, text = heading, rest
		}
	}
	content, err := json.Marshal(paragraphs(text, stubInline))
	if err != nil {
		return nil, err
	}
	return &ConvertedImport{Content: s.importContent(content), Title: title}, nil
}

// importContent is ImportContent when set, otherwise content.
func (s *Stub) importContent(content Data) Data {
	if s.ImportContent != nil {
		return s.ImportContent
	}
	return content
}

// cutHeading cuts a first line "# <title>" from the text.
func cutHeading(text string) (title, rest string, ok bool) {
	heading, rest, _ := strings.Cut(text, "\n")
	if !strings.HasPrefix(heading, "# ") {
		return "", text, false
	}
	return strings.TrimPrefix(heading, "# "), rest, true
}

// paragraphs is a document of the text's paragraphs, whose nodes inline
// gives.
func paragraphs(text string, inline func(string) []node) node {
	doc := node{Type: "doc"}
	for _, p := range strings.Split(strings.TrimSpace(text), "\n\n") {
		para := node{Type: "paragraph"}
		if p = strings.TrimSpace(p); p != "" {
			para.Content = inline(p)
		}
		doc.Content = append(doc.Content, para)
	}
	return doc
}

// stubInlineNode is mention or image markdown.
var stubInlineNode = regexp.MustCompile(`@\[([^\]]*)\]\(mention://([^/)]+)/(\w+)/([^)]+)\)|!\[([^\]]*)\]\(([^)\s]+)\)`)

// stubInline is text with its mention and image markdown as nodes.
func stubInline(text string) []node {
	var out []node
	last := 0
	for _, m := range stubInlineNode.FindAllStringSubmatchIndex(text, -1) {
		if m[0] > last {
			out = append(out, node{Type: "text", Text: text[last:m[0]]})
		}
		if m[2] >= 0 {
			out = append(out, node{Type: "mention", Attrs: map[string]any{
				"id": text[m[4]:m[5]], "type": text[m[6]:m[7]], "modelId": text[m[8]:m[9]], "label": text[m[2]:m[3]],
			}})
		} else {
			out = append(out, node{Type: "image", Attrs: map[string]any{"alt": text[m[10]:m[11]], "src": text[m[12]:m[13]]}})
		}
		last = m[1]
	}
	if last < len(text) {
		out = append(out, node{Type: "text", Text: text[last:]})
	}
	return out
}

// ApplyTemplate replaces {author} with the user's name and {date},
// {time} and {datetime} with "<language> date", "<language> time" and
// "<language> datetime" in the title and in the text of the template's
// content (or state, or text), which it returns as paragraphs.
func (s *Stub) ApplyTemplate(ctx context.Context, t TemplateApplication) (*AppliedTemplate, error) {
	replace := strings.NewReplacer(
		"{author}", t.User.Name,
		"{date}", t.User.Language+" date",
		"{time}", t.User.Language+" time",
		"{datetime}", t.User.Language+" datetime",
	).Replace
	text := t.Template.Text
	data := t.Template.Content
	if len(data) == 0 && t.Template.State != "" {
		var err error
		if data, err = s.StateToProsemirror(ctx, t.Template.State); err != nil {
			return nil, err
		}
	}
	if len(data) > 0 {
		var err error
		if text, err = plainText(data); err != nil {
			return nil, err
		}
	}
	text = replace(text)
	content, err := s.MarkdownToProsemirror(ctx, text)
	if err != nil {
		return nil, err
	}
	return &AppliedTemplate{Title: replace(t.Title), Updated: Updated{Content: content, Text: text}}, nil
}

// SerializeImport returns the text of content and its stub state.
func (s *Stub) SerializeImport(ctx context.Context, content Data, _ string) (*SerializedImport, error) {
	text, err := plainText(content)
	if err != nil {
		return nil, err
	}
	state, _ := s.ProsemirrorToState(ctx, content)
	return &SerializedImport{Text: text, State: state}, nil
}

// NotionToProsemirror makes a paragraph of the text of each block, and an
// image of each image block.
func (s *Stub) NotionToProsemirror(_ context.Context, blocks any) (Data, error) {
	raw, err := json.Marshal(blocks)
	if err != nil {
		return nil, err
	}
	var list []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	doc := map[string]any{"type": "doc", "content": []any{}}
	for _, block := range list {
		var typ string
		_ = json.Unmarshal(block["type"], &typ)
		var body struct {
			RichText []struct {
				PlainText string `json:"plain_text"`
			} `json:"rich_text"`
			File     struct{ URL string } `json:"file"`
			External struct{ URL string } `json:"external"`
		}
		_ = json.Unmarshal(block[typ], &body)
		if typ == "image" {
			doc["content"] = append(doc["content"].([]any), map[string]any{"type": "image", "attrs": map[string]any{"src": body.File.URL + body.External.URL, "alt": ""}})
			continue
		}
		var text strings.Builder
		for _, t := range body.RichText {
			text.WriteString(t.PlainText)
		}
		para := map[string]any{"type": "paragraph"}
		if text.Len() > 0 {
			para["content"] = []any{map[string]any{"type": "text", "text": text.String()}}
		}
		doc["content"] = append(doc["content"].([]any), para)
	}
	return json.Marshal(doc)
}

func (s *Stub) ApplyUpdate(ctx context.Context, u Update) (*Updated, error) {
	if s.OnApplyUpdate != nil {
		s.OnApplyUpdate(u)
	}
	current := u.Text
	if len(u.Content) > 0 {
		current, _ = plainText(u.Content)
	} else if u.State != "" {
		data, err := s.StateToProsemirror(ctx, u.State)
		if err != nil {
			return nil, err
		}
		current, _ = plainText(data)
	}
	text := u.Markdown
	switch u.EditMode {
	case EditAppend:
		text = joinParagraphs(current, u.Markdown)
	case EditPrepend:
		text = joinParagraphs(u.Markdown, current)
	case EditPatch:
		if !strings.Contains(current, u.FindText) {
			// The message of MarkdownEditHelper, which the sidecar answers with.
			return nil, &Error{Status: 400, ID: "validation_error", Message: "The specified text was not found in the document"}
		}
		text = strings.Replace(current, u.FindText, u.Markdown, 1)
	}
	data, err := s.MarkdownToProsemirror(ctx, text)
	if err != nil {
		return nil, err
	}
	out := &Updated{Content: data, Text: text}
	if u.State != "" {
		out.State, _ = s.ProsemirrorToState(ctx, data)
	}
	return out, nil
}

func (s *Stub) Reload(_ context.Context, documentID string) error {
	s.Reloaded = append(s.Reloaded, documentID)
	return s.ReloadError
}

func (s *Stub) Disconnect(_ context.Context, target DisconnectTarget) error {
	s.Disconnected = append(s.Disconnected, target)
	return nil
}

func joinParagraphs(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "\n\n" + b
}

// plainText joins the text of each top-level block with blank lines.
// withTrailingParagraph appends an empty paragraph to content whose last
// block is not a paragraph or heading, as withTrailingNode does, and keeps
// the rest of content as it is.
func withTrailingParagraph(content Data) (Data, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(content, &doc); err != nil {
		return nil, err
	}
	var blocks []json.RawMessage
	if raw, ok := doc["content"]; ok {
		if err := json.Unmarshal(raw, &blocks); err != nil {
			return nil, err
		}
	}
	if len(blocks) == 0 {
		return content, nil
	}
	var last node
	if err := json.Unmarshal(blocks[len(blocks)-1], &last); err != nil {
		return nil, err
	}
	if last.Type == "paragraph" || last.Type == "heading" {
		return content, nil
	}
	raw, err := json.Marshal(append(blocks, json.RawMessage(`{"type":"paragraph"}`)))
	if err != nil {
		return nil, err
	}
	doc["content"] = raw
	return json.Marshal(doc)
}

func plainText(content Data) (string, error) {
	if len(content) == 0 || string(content) == "null" {
		return "", nil
	}
	var doc node
	if err := json.Unmarshal(content, &doc); err != nil {
		return "", err
	}
	var blocks []string
	for _, block := range doc.Content {
		blocks = append(blocks, nodeText(block))
	}
	return strings.Join(blocks, "\n\n"), nil
}

func nodeText(n node) string {
	switch n.Type {
	case "text":
		return n.Text
	case "image":
		alt, _ := n.Attrs["alt"].(string)
		src, _ := n.Attrs["src"].(string)
		return "![" + alt + "](" + src + ")"
	case "mention":
		label, _ := n.Attrs["label"].(string)
		modelID, _ := n.Attrs["modelId"].(string)
		if n.Attrs["type"] == "collection" {
			return "[" + label + "](/collection/" + modelID + ")"
		}
		return "[" + label + "](/doc/" + modelID + ")"
	}
	var b strings.Builder
	for _, c := range n.Content {
		b.WriteString(nodeText(c))
	}
	return b.String()
}
