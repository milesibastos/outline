// Package content is the Go side of the content conversions that stay in
// Node: Outline's documents are ProseMirror JSON and Y.js state, and the
// converters (markdown, plain text, HTML, Y.js) only exist in JavaScript.
// The Node sidecar (server/sidecar) serves them over HTTP; Converter is
// what the Go API calls, Sidecar is the HTTP client for it and Stub stands
// in for tests and for running without the sidecar.
package content

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/milesibastos/outline/pocketbase/internal/env"
)

// Data is ProseMirror JSON, kept raw: Go stores and forwards it, and only
// reads it for links (AttachmentIDs) or rewrites them (Apply).
type Data = json.RawMessage

// Empty is ProsemirrorDataHelper.getEmpty.
var Empty = Data(`{"type":"doc","content":[{"content":[],"type":"paragraph"}]}`)

// IsEmpty is ProsemirrorDataHelper.isEmpty: a document with no nodes or
// with one empty paragraph. No content, or null, is empty too.
func IsEmpty(data Data) bool {
	if len(data) == 0 || string(data) == "null" {
		return true
	}
	var doc struct {
		Type    string `json:"type"`
		Content []struct {
			Type    string            `json:"type"`
			Content []json.RawMessage `json:"content"`
		} `json:"content"`
	}
	if json.Unmarshal(data, &doc) != nil || doc.Type != "doc" {
		return false
	}
	if len(doc.Content) == 1 {
		return doc.Content[0].Type == "paragraph" && len(doc.Content[0].Content) == 0
	}
	return len(doc.Content) == 0
}

// IsDoc reports whether data is a ProseMirror document: JSON of type doc.
func IsDoc(data Data) bool {
	var doc struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(data, &doc) == nil && doc.Type == "doc"
}

// SidecarConcurrency bounds the sidecar calls one request makes at once.
const SidecarConcurrency = 8

// DocumentData is DocumentHelper.toProsemirror: a document's stored
// content, or for a document without, its Y.js state read by the sidecar,
// else its markdown text parsed.
func DocumentData(ctx context.Context, conv Converter, stored Data, state, text string) (Data, error) {
	if len(stored) > 0 {
		return stored, nil
	}
	if state != "" {
		return conv.StateToProsemirror(ctx, state)
	}
	return conv.MarkdownToProsemirror(ctx, text)
}

// EditMode is how documents.update applies new text: replace, append,
// prepend or patch (find and replace findText).
type EditMode string

const (
	EditReplace EditMode = "replace"
	EditAppend  EditMode = "append"
	EditPrepend EditMode = "prepend"
	EditPatch   EditMode = "patch"
)

// Update is a request to apply markdown to a document outside of
// collaboration, like documentUpdater with text. The current document is
// given as State (base64 Y.js), Content or Text, whichever it has.
type Update struct {
	State    string   `json:"state,omitempty"`
	Content  Data     `json:"content,omitempty"`
	Text     string   `json:"text,omitempty"`
	Markdown string   `json:"markdown"`
	EditMode EditMode `json:"editMode"`
	FindText string   `json:"findText,omitempty"`
	ActorID  string   `json:"actorId,omitempty"`
}

// MarkdownOptions are the options of ProsemirrorToMarkdown.
type MarkdownOptions struct {
	// Title is written as a level 1 heading first, when set, even when it
	// is empty, as DocumentHelper.toMarkdown does for an untitled document.
	Title *string

	// CommonMark writes portable CommonMark in place of Outline's own
	// markdown, for markdown that leaves Outline.
	CommonMark bool
}

// HTMLOptions are the options of ProsemirrorToHTML that the API uses.
type HTMLOptions struct {
	Title          string `json:"title,omitempty"`
	Centered       bool   `json:"centered,omitempty"`
	IncludeMermaid bool   `json:"includeMermaid,omitempty"`

	// HeadingPrefix is the document's headingPrefix preference.
	HeadingPrefix string `json:"headingPrefix,omitempty"`
}

// Updated is the document after an Update: its content, its markdown text
// and, when the request had a state, the new state.
type Updated struct {
	Content Data   `json:"content"`
	Text    string `json:"text"`
	State   string `json:"state,omitempty"`
}

// Converter converts document content. Every method may fail when the
// sidecar is unreachable, and callers report that as an internal error.
type Converter interface {
	// MarkdownToProsemirror parses markdown, as DocumentHelper's parser.
	MarkdownToProsemirror(ctx context.Context, markdown string) (Data, error)

	// ProsemirrorToMarkdown serializes content as markdown.
	ProsemirrorToMarkdown(ctx context.Context, content Data, opts MarkdownOptions) (string, error)

	// ProsemirrorToRawMarkdown is the serializer's output without the
	// export normalization, which patch edits match against.
	ProsemirrorToRawMarkdown(ctx context.Context, content Data) (string, error)

	// ProsemirrorToHTML renders content as an HTML page, for export.
	ProsemirrorToHTML(ctx context.Context, content Data, opts HTMLOptions) (string, error)

	// ProsemirrorToStaticHTML renders content as the HTML article share
	// pages give bots (DocumentHelper.toStaticHTML), with opts' Title and
	// HeadingPrefix.
	ProsemirrorToStaticHTML(ctx context.Context, content Data, opts HTMLOptions) (string, error)

	// ProsemirrorToPlainText returns the text of content, for search.
	ProsemirrorToPlainText(ctx context.Context, content Data) (string, error)
	// DetectLanguage returns the ISO 639-1 code of the language of
	// content, or "" when unknown, as DocumentUpdateTextTask detects it.
	DetectLanguage(ctx context.Context, content Data) (string, error)
	// StateToProsemirror reads base64 Y.js state into ProseMirror JSON.
	StateToProsemirror(ctx context.Context, state string) (Data, error)
	// ProsemirrorToState encodes content as base64 Y.js state.
	ProsemirrorToState(ctx context.Context, content Data) (string, error)
	// ApplyUpdate applies markdown to a document (documents.update with text).
	ApplyUpdate(ctx context.Context, u Update) (*Updated, error)
	// RestoreRevision restores a document to a revision, as
	// Document.restoreFromRevision does.
	RestoreRevision(ctx context.Context, r RevisionRestore) (*Updated, error)
	// ApplyTemplate fills in a template's {date}, {time}, {datetime} and
	// {author} variables, as documentCreator does.
	ApplyTemplate(ctx context.Context, t TemplateApplication) (*AppliedTemplate, error)
	// ConvertImport converts a file to a document, the first half of
	// documentImporter.
	ConvertImport(ctx context.Context, f ImportFile) (*ConvertedImport, error)
	// SerializeImport returns the text and state of imported content, the
	// second half of documentImporter, once its images are copied.
	SerializeImport(ctx context.Context, content Data, title string) (*SerializedImport, error)

	// ConvertDocument is DocumentConverter.convert, which the Markdown
	// importer runs on each page: the title is the YAML frontmatter's, or
	// with ExtractTitle a leading heading's, or "" without either. A
	// Transform then reshapes the document.
	ConvertDocument(ctx context.Context, f ImportFile, opts ConvertOptions) (*ConvertedImport, error)
}

// ConvertOptions are the options of ConvertDocument.
type ConvertOptions struct {
	// ExtractTitle lifts a leading heading out as the title.
	ExtractTitle bool `json:"extractTitle"`

	// Transform is the name of an importer's transformDocument, which
	// the sidecar applies, or "" for none.
	Transform string `json:"transform,omitempty"`
}

// Notion converts the pages of a Notion import. The sidecar and the Stub
// implement it beside Converter.
type Notion interface {
	// NotionToProsemirror converts the blocks of a Notion page, with the
	// blocks they hold under "children", as NotionConverter.page.
	NotionToProsemirror(ctx context.Context, blocks any) (Data, error)
}

// RevisionRestore is a document's state, if it has any, and the revision
// to restore it to, by its content or, for an old revision, its text.
type RevisionRestore struct {
	State    string         `json:"state,omitempty"`
	Revision RevisionSource `json:"revision"`
}

// RevisionSource is a revision's stored content or text.
type RevisionSource struct {
	Content Data   `json:"content,omitempty"`
	Text    string `json:"text,omitempty"`
}

// TemplateApplication is a template and the user a document is created
// from it for, whose name and language fill in its variables.
type TemplateApplication struct {
	Template DocumentSource `json:"template"`
	Title    string         `json:"title"`
	User     TemplateUser   `json:"user"`
}

// TemplateUser is the user a template's variables are filled in for.
type TemplateUser struct {
	Name     string `json:"name"`
	Language string `json:"language,omitempty"`
}

// AppliedTemplate is a template with its variables filled in: the new
// document's title, content and markdown text.
type AppliedTemplate struct {
	Updated
	Title string `json:"title"`
}

// ImportFile is a file to import as a document.
type ImportFile struct {
	Data     []byte `json:"data"`
	FileName string `json:"fileName"`
	MimeType string `json:"mimeType"`
}

// ConvertedImport is a file converted to a document: its content, and the
// title and icon it declares, or its name as the title.
type ConvertedImport struct {
	Content Data   `json:"content"`
	Title   string `json:"title"`
	Icon    string `json:"icon"`
}

// SerializedImport is imported content's Markdown and base64 Y.js state.
type SerializedImport struct {
	Text  string `json:"text"`
	State string `json:"state"`
}

// Collaboration notifies the collaboration server of changes made through
// the API, replacing the Redis pub/sub of Outline's APIUpdateExtension and
// AuthenticationExtension.
type Collaboration interface {
	// Reload makes connected editors load the document's stored state.
	Reload(ctx context.Context, documentID string) error
	// Disconnect closes editors whose access may have changed.
	Disconnect(ctx context.Context, target DisconnectTarget) error
}

// EmptyDoc is the ProseMirror data of empty markdown.
var EmptyDoc = Data(`{"type":"doc","content":[{"type":"paragraph"}]}`)

// DisconnectTarget selects the connections to close: those that match
// every field set, as AuthorizationScope. The sidecar asks the server for
// the members of GroupID and the documents in CollectionID.
type DisconnectTarget struct {
	UserIDs      []string `json:"userIds,omitempty"`
	GroupID      string   `json:"groupId,omitempty"`
	CollectionID string   `json:"collectionId,omitempty"`
	DocumentIDs  []string `json:"documentIds,omitempty"`
}

// Error is an error the sidecar answered with.
type Error struct {
	Status  int    `json:"-"`
	ID      string `json:"error"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("sidecar: %s: %s", e.ID, e.Message) }

// IsValidation reports whether err is the sidecar rejecting the input, such
// as a patch whose findText is not in the document.
func IsValidation(err error) bool {
	var se *Error
	return errors.As(err, &se) && se.Status == http.StatusBadRequest
}

// Sidecar calls the Node sidecar over HTTP.
type Sidecar struct {
	URL    string
	Secret string
	Client *http.Client
}

// NewSidecar returns a client for the sidecar at url, authenticated with
// secret.
func NewSidecar(url, secret string) *Sidecar {
	return &Sidecar{
		URL:    strings.TrimRight(url, "/"),
		Secret: secret,
		Client: &http.Client{Timeout: 30 * time.Second},
	}
}

// SidecarFromEnv returns a client configured by SIDECAR_URL (default
// http://127.0.0.1:3002) and SIDECAR_SECRET.
func SidecarFromEnv() *Sidecar {
	url := env.Get("SIDECAR_URL")
	if url == "" {
		url = "http://127.0.0.1:3002"
	}
	return NewSidecar(url, env.Get("SIDECAR_SECRET"))
}

// importTimeout bounds an import's calls, which convert whole files and
// can outlast the client's timeout: Outline's import task has no limit.
const importTimeout = 5 * time.Minute

// MaxImportSize is the largest file ConvertImport can send: the sidecar
// reads request bodies up to 50MB, and the file travels base64 encoded.
const MaxImportSize = 37 << 20

func (s *Sidecar) call(ctx context.Context, method string, in, out any) error {
	return s.callWith(ctx, s.Client, method, in, out)
}

// callImport is call with at least importTimeout, or no timeout when the
// client has none.
func (s *Sidecar) callImport(ctx context.Context, method string, in, out any) error {
	client := *s.Client
	if client.Timeout > 0 {
		client.Timeout = max(client.Timeout, importTimeout)
	}
	return s.callWith(ctx, &client, method, in, out)
}

func (s *Sidecar) callWith(ctx context.Context, client *http.Client, method string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL+"/"+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if s.Secret != "" {
		req.Header.Set("Authorization", "Bearer "+s.Secret)
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("sidecar %s: %w", method, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return fmt.Errorf("sidecar %s: %w", method, err)
	}
	if res.StatusCode != http.StatusOK {
		se := &Error{Status: res.StatusCode}
		if json.Unmarshal(raw, se) != nil || se.ID == "" {
			se.ID, se.Message = "sidecar_error", strings.TrimSpace(string(raw))
		}
		return se
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("sidecar %s: %w", method, err)
	}
	return nil
}

func (s *Sidecar) MarkdownToProsemirror(ctx context.Context, markdown string) (Data, error) {
	var out struct{ Content Data }
	err := s.call(ctx, "markdown.toProsemirror", map[string]any{"markdown": markdown}, &out)
	return out.Content, err
}

func (s *Sidecar) ProsemirrorToMarkdown(ctx context.Context, content Data, opts MarkdownOptions) (string, error) {
	in := map[string]any{"content": content, "commonMark": opts.CommonMark}
	if opts.Title != nil {
		in["title"] = *opts.Title
	}
	var out struct{ Markdown string }
	err := s.call(ctx, "prosemirror.toMarkdown", in, &out)
	return out.Markdown, err
}

func (s *Sidecar) ProsemirrorToRawMarkdown(ctx context.Context, content Data) (string, error) {
	var out struct{ Markdown string }
	err := s.call(ctx, "prosemirror.serialize", map[string]any{"content": content}, &out)
	return out.Markdown, err
}

func (s *Sidecar) ProsemirrorToHTML(ctx context.Context, content Data, opts HTMLOptions) (string, error) {
	in := struct {
		Content Data `json:"content"`
		HTMLOptions
	}{content, opts}
	var out struct{ HTML string }
	err := s.call(ctx, "prosemirror.toHTML", in, &out)
	return out.HTML, err
}

func (s *Sidecar) ProsemirrorToStaticHTML(ctx context.Context, content Data, opts HTMLOptions) (string, error) {
	in := map[string]any{"content": content, "title": opts.Title, "headingPrefix": opts.HeadingPrefix}
	var out struct{ HTML string }
	err := s.call(ctx, "prosemirror.toStaticHTML", in, &out)
	return out.HTML, err
}

func (s *Sidecar) ProsemirrorToPlainText(ctx context.Context, content Data) (string, error) {
	var out struct{ Text string }
	err := s.call(ctx, "prosemirror.toPlainText", map[string]any{"content": content}, &out)
	return out.Text, err
}

func (s *Sidecar) DetectLanguage(ctx context.Context, content Data) (string, error) {
	var out struct{ Language *string }
	err := s.call(ctx, "prosemirror.detectLanguage", map[string]any{"content": content}, &out)
	if out.Language == nil {
		return "", err
	}
	return *out.Language, err
}

func (s *Sidecar) StateToProsemirror(ctx context.Context, state string) (Data, error) {
	var out struct{ Content Data }
	err := s.call(ctx, "state.toProsemirror", map[string]any{"state": state}, &out)
	return out.Content, err
}

func (s *Sidecar) ProsemirrorToState(ctx context.Context, content Data) (string, error) {
	var out struct{ State string }
	err := s.call(ctx, "prosemirror.toState", map[string]any{"content": content}, &out)
	return out.State, err
}

func (s *Sidecar) ApplyUpdate(ctx context.Context, u Update) (*Updated, error) {
	out := &Updated{}
	if err := s.call(ctx, "documents.applyUpdate", u, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Sidecar) RestoreRevision(ctx context.Context, r RevisionRestore) (*Updated, error) {
	out := &Updated{}
	if err := s.call(ctx, "documents.restoreRevision", r, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Sidecar) ApplyTemplate(ctx context.Context, t TemplateApplication) (*AppliedTemplate, error) {
	out := &AppliedTemplate{}
	if err := s.call(ctx, "documents.applyTemplate", t, out); err != nil {
		return nil, err
	}
	return out, nil
}

// ConvertImport sends the file base64 encoded, as encoding/json does
// with bytes.
func (s *Sidecar) ConvertImport(ctx context.Context, f ImportFile) (*ConvertedImport, error) {
	out := &ConvertedImport{}
	if err := s.callImport(ctx, "documents.convertImport", f, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Sidecar) ConvertDocument(ctx context.Context, f ImportFile, opts ConvertOptions) (*ConvertedImport, error) {
	in := struct {
		ImportFile
		ConvertOptions
	}{f, opts}
	out := &ConvertedImport{}
	if err := s.callImport(ctx, "documents.convert", in, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Sidecar) SerializeImport(ctx context.Context, content Data, title string) (*SerializedImport, error) {
	out := &SerializedImport{}
	if err := s.callImport(ctx, "documents.serializeImport", map[string]any{"content": content, "title": title}, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Sidecar) NotionToProsemirror(ctx context.Context, blocks any) (Data, error) {
	var out struct{ Content Data }
	err := s.callImport(ctx, "notion.toProsemirror", map[string]any{"blocks": blocks}, &out)
	return out.Content, err
}

func (s *Sidecar) Reload(ctx context.Context, documentID string) error {
	return s.call(ctx, "collaboration.reload", map[string]any{"documentId": documentID}, nil)
}

func (s *Sidecar) Disconnect(ctx context.Context, target DisconnectTarget) error {
	return s.call(ctx, "collaboration.disconnect", target, nil)
}
