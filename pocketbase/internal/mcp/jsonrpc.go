package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// JSON-RPC 2.0 error codes, and the MCP codes of @modelcontextprotocol/core
// (ProtocolErrorCode).
const (
	codeParseError                 = -32700
	codeInvalidRequest             = -32600
	codeMethodNotFound             = -32601
	codeInvalidParams              = -32602
	codeInternalError              = -32603
	codeConnectionClosed           = -32000
	codeHeaderMismatch             = -32020
	codeUnsupportedProtocolVersion = -32022
)

// Error is a JSON-RPC error, answered in place of a result.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *Error) Error() string { return e.Message }

func protocolError(code int, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// InvalidParams is the -32602 error, which tool handlers return for input
// the SDK would reject before calling them.
func InvalidParams(format string, args ...any) *Error {
	return protocolError(codeInvalidParams, format, args...)
}

// message is one JSON-RPC message: a request (method and id), a
// notification (method, no id) or a response (id and a result or error).
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`

	// hasMethod tells "method": "" from a missing method.
	hasMethod bool
}

// response is a JSON-RPC response to a request.
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

var nullID = json.RawMessage("null")

// parseMessage reads one JSON-RPC message, as JSONRPCMessageSchema does:
// "jsonrpc" must be "2.0", an id a string or a number, and a message a
// request, a notification or a response.
func parseMessage(raw json.RawMessage) (*message, bool) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, false
	}
	var m message
	if err := json.Unmarshal(raw, &m); err != nil || m.JSONRPC != "2.0" {
		return nil, false
	}
	if method, ok := fields["method"]; ok {
		if json.Unmarshal(method, &m.Method) != nil {
			return nil, false
		}
		m.hasMethod = true
	}
	if _, ok := fields["id"]; ok && !validID(m.ID) {
		return nil, false
	}
	if p, ok := fields["params"]; ok && !isObject(p) && !bytes.Equal(bytes.TrimSpace(p), []byte("null")) {
		return nil, false
	}
	switch {
	case m.hasMethod:
		return &m, true
	case m.ID != nil && (m.Result != nil || m.Error != nil):
		return &m, true
	}
	return nil, false
}

func validID(id json.RawMessage) bool {
	var v any
	if json.Unmarshal(id, &v) != nil {
		return false
	}
	switch v.(type) {
	case string, float64:
		return true
	}
	return false
}

func isObject(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '{'
}

func (m *message) isRequest() bool      { return m.hasMethod && m.ID != nil }
func (m *message) isNotification() bool { return m.hasMethod && m.ID == nil }

// params decodes the message's params, an empty object when there are none.
func (m *message) params() map[string]json.RawMessage {
	var p map[string]json.RawMessage
	_ = json.Unmarshal(m.Params, &p)
	if p == nil {
		p = map[string]json.RawMessage{}
	}
	return p
}

// meta is the message's params._meta object, or nil.
func (m *message) meta() map[string]json.RawMessage {
	raw, ok := m.params()["_meta"]
	if !ok {
		return nil
	}
	var meta map[string]json.RawMessage
	_ = json.Unmarshal(raw, &meta)
	return meta
}

// stringParam returns a string param, and whether it is one.
func (m *message) stringParam(name string) (string, bool) {
	raw, ok := m.params()[name]
	if !ok {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}
