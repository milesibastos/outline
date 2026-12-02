package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// The protocol versions served, as @modelcontextprotocol/server 2.4.0
// negotiates them: 2025-era clients through initialize, and 2026-07-28
// clients through the per-request _meta envelope.
var (
	legacyProtocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05", "2024-10-07"}
	modernProtocolVersions = []string{"2026-07-28"}
)

// Keys of the 2026-07-28 per-request envelope and result _meta.
const (
	metaProtocolVersion    = "io.modelcontextprotocol/protocolVersion"
	metaClientInfo         = "io.modelcontextprotocol/clientInfo"
	metaClientCapabilities = "io.modelcontextprotocol/clientCapabilities"
	metaServerInfo         = "io.modelcontextprotocol/serverInfo"
	metaSubscriptionID     = "io.modelcontextprotocol/subscriptionId"
)

// Icon is an icon of the server, shown by clients.
type Icon struct {
	Src      string   `json:"src"`
	MimeType string   `json:"mimeType,omitempty"`
	Sizes    []string `json:"sizes,omitempty"`
}

// Implementation is the server's identity (serverInfo).
type Implementation struct {
	Name       string `json:"name"`
	Title      string `json:"title,omitempty"`
	Version    string `json:"version"`
	WebsiteURL string `json:"websiteUrl,omitempty"`
	Icons      []Icon `json:"icons,omitempty"`
}

// Resource is a resource the server serves, read on demand.
type Resource struct {
	URI         string
	Name        string
	Title       string
	Description string
	MimeType    string
	Read        func() (ResourceContents, error)
}

// ResourceContents is the content of a resource: text, or a blob as base64.
type ResourceContents struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

// Server answers MCP requests with a fixed set of tools and resources. It
// is built per request, like createMcpServer, since the tools depend on the
// caller's scopes.
type Server struct {
	Info         Implementation
	Instructions string

	// Extensions are the extensions advertised in the capabilities, such as
	// the skills extension, keyed by id.
	Extensions map[string]any

	// MaxToolInputElements bounds the number of values in tool arguments
	// (maxToolInputElements).
	MaxToolInputElements int

	tools     []*Tool
	resources []Resource
	methods   map[string]method
}

// method answers one extension request method, such as skills/list.
type method func(m *message) (any, error)

// AddTool registers a tool. Tools are listed in the order they are added.
func (s *Server) AddTool(t *Tool) { s.tools = append(s.tools, t) }

// AddResource registers a resource.
func (s *Server) AddResource(r Resource) { s.resources = append(s.resources, r) }

// handle registers a handler for a request method of an extension.
func (s *Server) handle(name string, fn method) {
	if s.methods == nil {
		s.methods = map[string]method{}
	}
	s.methods[name] = fn
}

func (s *Server) capabilities() map[string]any {
	c := map[string]any{
		"tools":     map[string]any{"listChanged": false},
		"resources": map[string]any{"listChanged": false, "subscribe": false},
	}
	if len(s.Extensions) > 0 {
		c["extensions"] = s.Extensions
	}
	return c
}

// errMethodNotFound is answered for a method the server does not serve.
func errMethodNotFound(name string) *Error {
	return protocolError(codeMethodNotFound, "Method not found")
}

// dispatch answers a request in the given era. A nil result is answered as
// an empty object.
func (s *Server) dispatch(m *message, modern bool) (any, error) {
	switch m.Method {
	case "initialize":
		if modern {
			return nil, errMethodNotFound(m.Method)
		}
		return s.initialize(m), nil
	case "server/discover":
		if !modern {
			return nil, errMethodNotFound(m.Method)
		}
		return s.discover(), nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return s.listTools(modern), nil
	case "tools/call":
		return s.callTool(m)
	case "resources/list":
		return s.listResources(), nil
	case "resources/templates/list":
		return map[string]any{"resourceTemplates": []any{}}, nil
	case "resources/read":
		return s.readResource(m)
	}
	if fn, ok := s.methods[m.Method]; ok {
		return fn(m)
	}
	return nil, errMethodNotFound(m.Method)
}

// initialize negotiates a 2025-era version: the client's when it is served,
// the latest otherwise.
func (s *Server) initialize(m *message) any {
	version, _ := m.stringParam("protocolVersion")
	if !slices.Contains(legacyProtocolVersions, version) {
		version = legacyProtocolVersions[0]
	}
	out := map[string]any{
		"protocolVersion": version,
		"capabilities":    s.capabilities(),
		"serverInfo":      s.Info,
	}
	if s.Instructions != "" {
		out["instructions"] = s.Instructions
	}
	return out
}

func (s *Server) discover() any {
	out := map[string]any{
		"supportedVersions": modernProtocolVersions,
		"capabilities":      s.capabilities(),
	}
	if s.Instructions != "" {
		out["instructions"] = s.Instructions
	}
	return out
}

func (s *Server) listTools(modern bool) any {
	tools := make([]any, len(s.tools))
	for i, t := range s.tools {
		tools[i] = t.definition()
	}
	return map[string]any{"tools": tools}
}

// callTool runs a tool. An unknown tool is a protocol error, while invalid
// arguments and failures of the tool are tool results with isError, as in
// McpServer.
func (s *Server) callTool(m *message) (any, error) {
	name, ok := m.stringParam("name")
	if !ok {
		return nil, InvalidParams("Invalid params: name: Invalid input: expected string")
	}
	i := slices.IndexFunc(s.tools, func(t *Tool) bool { return t.Name == name })
	if i < 0 {
		return nil, InvalidParams("Tool %s not found", name)
	}
	t := s.tools[i]

	var args map[string]any
	if raw, ok := m.params()["arguments"]; ok {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, InvalidParams("Invalid params: arguments: Invalid input: expected record")
		}
	}
	if s.MaxToolInputElements > 0 && countElements(args, s.MaxToolInputElements) > s.MaxToolInputElements {
		return ErrorResult(fmt.Sprintf("Invalid arguments for tool %s: arguments contain more than the maximum of %d elements", name, s.MaxToolInputElements)), nil
	}
	parsed, err := t.Input.Parse(args)
	if err != nil {
		return ErrorResult(fmt.Sprintf("Input validation error: Invalid arguments for tool %s: %s", name, err.Error())), nil
	}
	result, err := t.Run(parsed)
	if err != nil {
		var pe *Error
		if errors.As(err, &pe) {
			return nil, pe
		}
		return ErrorResult(ErrorText(err)), nil
	}
	return result, nil
}

// countElements is toolInputElementCount: the number of values in v,
// counting nested arrays and objects, stopping once it passes limit.
func countElements(v any, limit int) int {
	n := 0
	var walk func(v any)
	walk = func(v any) {
		if n > limit {
			return
		}
		switch v := v.(type) {
		case []any:
			n += len(v)
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			n += len(v)
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(v)
	return n
}

func (s *Server) listResources() any {
	resources := make([]any, len(s.resources))
	for i, r := range s.resources {
		entry := map[string]any{"uri": r.URI, "name": r.Name}
		if r.Title != "" {
			entry["title"] = r.Title
		}
		if r.Description != "" {
			entry["description"] = r.Description
		}
		if r.MimeType != "" {
			entry["mimeType"] = r.MimeType
		}
		resources[i] = entry
	}
	return map[string]any{"resources": resources}
}

func (s *Server) readResource(m *message) (any, error) {
	uri, ok := m.stringParam("uri")
	if !ok {
		return nil, InvalidParams("Invalid params: uri: Invalid input: expected string")
	}
	for _, r := range s.resources {
		if r.URI == uri {
			contents, err := r.Read()
			if err != nil {
				return nil, err
			}
			return map[string]any{"contents": []ResourceContents{contents}}, nil
		}
	}
	return nil, &Error{Code: codeInvalidParams, Message: "Resource not found: " + uri, Data: map[string]any{"uri": uri}}
}
