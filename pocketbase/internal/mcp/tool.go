package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// Annotations are a tool's behavior hints. Every hint is always sent, so
// clients never fall back to their own defaults.
type Annotations struct {
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
	ReadOnlyHint    bool `json:"readOnlyHint"`
}

// ReadOnly are the hints of a tool that only reads.
var ReadOnly = Annotations{IdempotentHint: true, ReadOnlyHint: true}

// Tool is a tool clients can call.
type Tool struct {
	Name        string
	Title       string
	Description string
	Annotations Annotations
	Input       Schema

	// Run calls the tool with the validated arguments. An error is
	// answered as a tool result with isError, unless it is an *Error,
	// which is answered as a protocol error.
	Run func(args Args) (*Result, error)
}

func (t *Tool) definition() map[string]any {
	return map[string]any{
		"name":        t.Name,
		"title":       t.Title,
		"description": t.Description,
		"inputSchema": t.Input.JSONSchema(),
		"annotations": t.Annotations,
	}
}

// Content is a content block of a tool result.
type Content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Result is a tool result.
type Result struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// Text is a text content block.
func Text(s string) Content { return Content{Type: "text", Text: s} }

// JSONText is a text content block holding v as JSON, encoded like
// JSON.stringify.
func JSONText(v any) Content { return Text(stringify(v)) }

// Success is util.success for one value: a single JSON text block.
func Success(v any) *Result { return &Result{Content: []Content{JSONText(v)}} }

// SuccessList is util.success for a list: a JSON text block per item, or a
// single "[]" block when there are none, so clients that reject empty
// content can tell zero results from a broken response.
func SuccessList[T any](items []T) *Result {
	if len(items) == 0 {
		return &Result{Content: []Content{Text("[]")}}
	}
	content := make([]Content, len(items))
	for i, item := range items {
		content[i] = JSONText(item)
	}
	return &Result{Content: content}
}

// ErrorResult is util.error: the message as a tool result with isError.
func ErrorResult(message string) *Result {
	return &Result{Content: []Content{Text(message)}, IsError: true}
}

// ErrorText is errToString: the message an error is reported with.
func ErrorText(err error) string {
	var ae *api.Error
	var errorer api.Errorer
	switch {
	case errors.As(err, &ae):
		return ae.Message
	case errors.As(err, &errorer):
		return errorer.APIError().Message
	}
	return err.Error()
}

// stringify encodes v like JSON.stringify: without escaping HTML.
func stringify(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "null"
	}
	return strings.TrimSuffix(b.String(), "\n")
}
