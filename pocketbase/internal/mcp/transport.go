package mcp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
)

// This file serves MCP over Streamable HTTP as createMcpHandler of
// @modelcontextprotocol/server 2.4.0 does with responseMode "json" and the
// default stateless legacy fallback:
//
//   - A request whose params carry the 2026-07-28 _meta envelope is served
//     on the modern path: one JSON-RPC exchange per POST, answered as JSON,
//     with resultType, cache fields and serverInfo stamped on the result.
//   - Anything else (initialize, envelope-less requests, batches, posted
//     responses) is 2025-era traffic, served statelessly: requests are
//     answered as a text/event-stream, notifications with 202.
//
// Each request is classified from its body; the headers are checked
// against the body afterwards, as the SDK's ladder does.

// maxRequestBodySize is DEFAULT_MAX_REQUEST_BODY_SIZE (4 MiB).
const maxRequestBodySize = 4 << 20

// maxBatchSize is MAX_BATCH_SIZE.
const maxBatchSize = 100

// ServeHTTP answers one POST to the MCP endpoint.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		writeError(w, http.StatusUnsupportedMediaType, nil, protocolError(codeConnectionClosed, "Unsupported Media Type: Content-Type must be application/json"))
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBodySize+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, nil, protocolError(codeParseError, "Parse error: the request body could not be read"))
		return
	}
	if len(body) > maxRequestBodySize {
		writeError(w, http.StatusRequestEntityTooLarge, nil, protocolError(codeConnectionClosed, "Request body exceeds the maximum size of %d bytes", maxRequestBodySize))
		return
	}

	var parsed any
	if json.Unmarshal(body, &parsed) != nil || parsed == nil {
		// The legacy transport answers bodies that are not JSON.
		s.serveLegacy(w, r, nil)
		return
	}
	route, rejection := classify(r, body, parsed)
	if rejection != nil {
		writeError(w, rejection.status, echoID(parsed), rejection.err)
		return
	}
	if route.modern {
		s.serveModern(w, r, route)
		return
	}
	s.serveLegacy(w, r, route.messages)
}

// route is how a request is served: the 2026-07-28 exchange of one
// message, or the 2025-era messages of a body.
type route struct {
	modern   bool
	messages []*message
	version  string
}

// rejection is an answer given before a request is served.
type rejection struct {
	status int
	err    *Error
}

func reject(status, code int, format string, args ...any) *rejection {
	return &rejection{status, protocolError(code, format, args...)}
}

// classify is classifyInboundRequest: the era of a request, read from its
// body first and checked against its MCP-Protocol-Version and Mcp-Method
// headers.
func classify(r *http.Request, body []byte, parsed any) (route, *rejection) {
	headerVersion := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version"))
	methodHeader := strings.TrimSpace(r.Header.Get("Mcp-Method"))
	headerModern := headerVersion != "" && isModern(headerVersion)

	if items, ok := parsed.([]any); ok {
		if len(items) == 0 {
			return route{}, reject(http.StatusBadRequest, codeInvalidRequest, "Bad Request: empty JSON-RPC batch")
		}
		var raw []json.RawMessage
		_ = json.Unmarshal(body, &raw)
		messages := make([]*message, len(raw))
		for i, item := range raw {
			m, ok := parseMessage(item)
			if ok && m.hasMethod && m.meta[metaProtocolVersion] != nil {
				return route{}, reject(http.StatusBadRequest, codeInvalidRequest, "Bad Request: JSON-RPC batches may not contain requests for protocol revision 2026-07-28 or later")
			}
			if !ok {
				return route{}, reject(http.StatusBadRequest, codeInvalidRequest, "Bad Request: JSON-RPC batch contains an invalid message")
			}
			messages[i] = m
		}
		return route{messages: messages}, nil
	}
	m, ok := parseMessage(body)
	if !ok {
		return route{}, reject(http.StatusBadRequest, codeInvalidRequest, "Bad Request: the request body is not a valid JSON-RPC message")
	}
	legacy := route{messages: []*message{m}}
	if !m.hasMethod {
		// A posted response.
		return legacy, nil
	}
	meta := m.meta
	_, claimed := meta[metaProtocolVersion]

	if m.isRequest() {
		if m.Method == "initialize" && !(claimed && validEnvelope(meta) == "" && isModern(claimVersion(meta))) {
			if headerModern {
				return route{}, mismatch(headerVersion, "an initialize request (legacy handshake) was sent with a modern MCP-Protocol-Version header")
			}
			return legacy, nil
		}
		if claimed {
			if problem := validEnvelope(meta); problem != "" {
				return route{}, reject(http.StatusBadRequest, codeInvalidParams, "Invalid _meta envelope for protocol revision 2026-07-28: %s", problem)
			}
			version := claimVersion(meta)
			if headerVersion != "" && headerVersion != version {
				return route{}, mismatch(headerVersion, fmt.Sprintf("the body envelope names protocol version %s but the MCP-Protocol-Version header names %s", version, headerVersion))
			}
			if methodHeader != "" && methodHeader != m.Method {
				return route{}, mismatch(methodHeader, fmt.Sprintf("the body names method %s but the Mcp-Method header names %s", m.Method, methodHeader))
			}
			return route{modern: isModern(version), messages: []*message{m}, version: version}, nil
		}
		if headerModern {
			return route{}, reject(http.StatusBadRequest, codeInvalidParams, "Invalid params: the MCP-Protocol-Version header names protocol revision %s, but the request is missing the required per-request envelope key(s): %s", headerVersion, strings.Join(missingEnvelopeKeys(meta), ", "))
		}
		return legacy, nil
	}

	// A notification.
	if claimed {
		version := claimVersion(meta)
		if version == "" {
			return route{}, reject(http.StatusBadRequest, codeInvalidParams, "Invalid _meta envelope for protocol revision 2026-07-28: %s: expected a protocol version string", metaProtocolVersion)
		}
		if headerVersion != "" && headerVersion != version {
			return route{}, mismatch(headerVersion, fmt.Sprintf("the notification envelope names protocol version %s but the MCP-Protocol-Version header names %s", version, headerVersion))
		}
		headerModern, headerVersion = isModern(version), version
	}
	if headerModern {
		if methodHeader != "" && methodHeader != m.Method {
			return route{}, mismatch(methodHeader, fmt.Sprintf("the notification body names method %s but the Mcp-Method header names %s", m.Method, methodHeader))
		}
		return route{modern: true, messages: []*message{m}, version: headerVersion}, nil
	}
	return legacy, nil
}

func mismatch(header, body string) *rejection {
	return &rejection{http.StatusBadRequest, &Error{
		Code:    codeHeaderMismatch,
		Message: "Bad Request: the request headers and body disagree: " + body,
		Data:    map[string]any{"mismatch": map[string]any{"header": header, "body": body}},
	}}
}

func isModern(version string) bool { return version >= modernProtocolVersions[0] }

func claimVersion(meta map[string]json.RawMessage) string {
	var v string
	_ = json.Unmarshal(meta[metaProtocolVersion], &v)
	return v
}

// validEnvelope checks the 2026-07-28 request envelope: a protocol version
// string, client capabilities, and client info when present. It returns
// the first problem, as "key: problem".
func validEnvelope(meta map[string]json.RawMessage) string {
	if missing := missingEnvelopeKeys(meta); len(missing) > 0 && meta != nil {
		return missing[0] + ": missing"
	}
	var version string
	if json.Unmarshal(meta[metaProtocolVersion], &version) != nil {
		return metaProtocolVersion + ": Invalid input: expected string"
	}
	if !isObject(meta[metaClientCapabilities]) {
		return metaClientCapabilities + ": Invalid input: expected object"
	}
	if raw, ok := meta[metaClientInfo]; ok {
		var info struct {
			Name    *string `json:"name"`
			Version *string `json:"version"`
		}
		if !isObject(raw) || json.Unmarshal(raw, &info) != nil || info.Name == nil || info.Version == nil {
			return metaClientInfo + ": Invalid input"
		}
	}
	return ""
}

func missingEnvelopeKeys(meta map[string]json.RawMessage) []string {
	if meta == nil {
		return []string{"_meta"}
	}
	var missing []string
	for _, key := range []string{metaProtocolVersion, metaClientCapabilities} {
		if _, ok := meta[key]; !ok {
			missing = append(missing, key)
		}
	}
	return missing
}

// serveModern serves one 2026-07-28 exchange.
func (s *Server) serveModern(w http.ResponseWriter, r *http.Request, rt route) {
	m := rt.messages[0]
	if !slices.Contains(modernProtocolVersions, rt.version) {
		writeError(w, http.StatusBadRequest, m.ID, &Error{
			Code:    codeUnsupportedProtocolVersion,
			Message: "Unsupported protocol version: " + rt.version,
			Data:    map[string]any{"supported": modernProtocolVersions, "requested": rt.version},
		})
		return
	}
	if !m.isRequest() {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if err := checkStandardHeaders(r, m); err != nil {
		writeError(w, err.status, m.ID, err.err)
		return
	}
	if m.Method == "subscriptions/listen" {
		s.listen(w, m)
		return
	}

	result, err := s.dispatch(m, true)
	if err != nil {
		pe := asProtocolError(err)
		status := http.StatusOK
		if pe.Code == codeMethodNotFound {
			status = http.StatusNotFound
		}
		writeError(w, status, m.ID, pe)
		return
	}
	writeJSON(w, http.StatusOK, response{JSONRPC: "2.0", ID: m.ID, Result: s.stamp(m.Method, result)})
}

// checkStandardHeaders is validateStandardRequestHeaders: a modern request
// must name its protocol version and method in headers, and its tool or
// resource in Mcp-Name.
func checkStandardHeaders(r *http.Request, m *message) *rejection {
	if r.Header.Get("MCP-Protocol-Version") == "" {
		return mismatch("(missing)", fmt.Sprintf("the body envelope names protocol version %s but the required MCP-Protocol-Version header is absent", claimVersion(m.meta)))
	}
	if r.Header.Get("Mcp-Method") == "" {
		return mismatch("(missing)", fmt.Sprintf("the body names method %s but the required Mcp-Method header is absent", m.Method))
	}
	field := map[string]string{"tools/call": "name", "prompts/get": "name", "resources/read": "uri"}[m.Method]
	if field == "" {
		return nil
	}
	value, ok := m.stringParam(field)
	header := strings.TrimSpace(r.Header.Get("Mcp-Name"))
	if header == "" {
		if !ok {
			return nil
		}
		return mismatch("(missing)", fmt.Sprintf("the body carries params.%s=%q but the required Mcp-Name header is absent", field, value))
	}
	decoded, valid := decodeParamValue(header)
	if !valid {
		return mismatch(header, "the Mcp-Name header carries an invalid Base64 sentinel value")
	}
	if ok && decoded != value {
		return mismatch(header, fmt.Sprintf("the body carries params.%s=%q but the Mcp-Name header names %q", field, value, decoded))
	}
	return nil
}

// stamp is the 2026-07-28 encode contract: resultType, the cache fields of
// cacheable results, and the server's identity in _meta.
func (s *Server) stamp(method string, result any) any {
	out := toObject(result)
	if _, ok := out["resultType"]; !ok {
		out["resultType"] = "complete"
	}
	if out["resultType"] == "complete" && slices.Contains(cacheableMethods, method) {
		if _, ok := out["ttlMs"]; !ok {
			out["ttlMs"] = 0
		}
		if _, ok := out["cacheScope"]; !ok {
			out["cacheScope"] = "private"
		}
	}
	meta, _ := out["_meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	if _, ok := meta[metaServerInfo]; !ok {
		meta[metaServerInfo] = s.Info
	}
	out["_meta"] = meta
	return out
}

// cacheableMethods are CACHEABLE_RESULT_METHODS.
var cacheableMethods = []string{"tools/list", "prompts/list", "resources/list", "resources/templates/list", "resources/read", "server/discover"}

// listen answers subscriptions/listen. Nothing the server offers changes,
// so it acknowledges an empty filter and completes the subscription at once.
func (s *Server) listen(w http.ResponseWriter, m *message) {
	var filter struct {
		Notifications map[string]any `json:"notifications"`
	}
	if json.Unmarshal(m.Params, &filter) != nil || filter.Notifications == nil {
		writeJSON(w, http.StatusOK, response{JSONRPC: "2.0", ID: m.ID, Error: InvalidParams("Invalid params: 'notifications' is required and must be a valid SubscriptionFilter")})
		return
	}
	writeSSEHeaders(w)
	writeEvent(w, map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/subscriptions/acknowledged",
		"params": map[string]any{
			"notifications": map[string]any{},
			"_meta":         map[string]any{metaSubscriptionID: m.ID},
		},
	})
	writeEvent(w, response{JSONRPC: "2.0", ID: m.ID, Result: map[string]any{
		"resultType": "complete",
		"_meta":      map[string]any{metaSubscriptionID: m.ID, metaServerInfo: s.Info},
	}})
}

// serveLegacy serves 2025-era messages statelessly, as
// WebStandardStreamableHTTPServerTransport without sessions. messages is
// nil when the body is not JSON.
func (s *Server) serveLegacy(w http.ResponseWriter, r *http.Request, messages []*message) {
	accept := r.Header.Get("Accept")
	if !strings.Contains(accept, "application/json") || !strings.Contains(accept, "text/event-stream") {
		writeError(w, http.StatusNotAcceptable, nil, protocolError(codeConnectionClosed, "Not Acceptable: Client must accept both application/json and text/event-stream"))
		return
	}
	if messages == nil {
		writeError(w, http.StatusBadRequest, nil, protocolError(codeParseError, "Parse error: Invalid JSON"))
		return
	}
	if len(messages) > maxBatchSize {
		writeError(w, http.StatusBadRequest, nil, protocolError(codeInvalidRequest, "Invalid Request: Batch must not exceed %d messages", maxBatchSize))
		return
	}
	initialize := slices.ContainsFunc(messages, func(m *message) bool { return m.isRequest() && m.Method == "initialize" })
	if initialize && len(messages) > 1 {
		writeError(w, http.StatusBadRequest, nil, protocolError(codeInvalidRequest, "Invalid Request: Only one initialization request is allowed"))
		return
	}
	if v := r.Header.Get("MCP-Protocol-Version"); !initialize && v != "" && !slices.Contains(legacyProtocolVersions, v) {
		writeError(w, http.StatusBadRequest, nil, protocolError(codeConnectionClosed, "Bad Request: Unsupported protocol version: %s (supported versions: %s)", v, strings.Join(legacyProtocolVersions, ", ")))
		return
	}
	if !slices.ContainsFunc(messages, (*message).isRequest) {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	writeSSEHeaders(w)
	for _, m := range messages {
		if !m.isRequest() {
			continue
		}
		res := response{JSONRPC: "2.0", ID: m.ID}
		if result, err := s.dispatch(m, false); err != nil {
			res.Error = asProtocolError(err)
		} else {
			res.Result = result
		}
		writeEvent(w, res)
	}
}

// decodeParamValue decodes an Mcp-Name value, which is either plain or a
// "=?base64?...?=" sentinel.
func decodeParamValue(v string) (string, bool) {
	inner, ok := strings.CutPrefix(v, "=?base64?")
	if !ok {
		return v, true
	}
	inner, ok = strings.CutSuffix(inner, "?=")
	if !ok {
		return "", false
	}
	b, err := base64.StdEncoding.DecodeString(inner)
	if err != nil {
		b, err = base64.RawStdEncoding.DecodeString(inner)
	}
	return string(b), err == nil
}

// asProtocolError is the JSON-RPC error of a failed request: its own when it
// is one, an internal error otherwise.
func asProtocolError(err error) *Error {
	var pe *Error
	if errors.As(err, &pe) {
		return pe
	}
	return protocolError(codeInternalError, "Internal error")
}

// toObject turns a result into a JSON object, so fields can be added.
func toObject(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	out := map[string]any{}
	if b, err := json.Marshal(v); err == nil {
		_ = json.Unmarshal(b, &out)
	}

	// Unmarshal sets the map to nil for a null result, such as a nil
	// *Result, and stamp then writes to it.
	if out == nil {
		out = map[string]any{}
	}
	return out
}

func isJSONContentType(v string) bool {
	t, _, err := mime.ParseMediaType(v)
	return err == nil && t == "application/json"
}

// echoID is the id of a request body, echoed on errors answered before it is
// served, or null.
func echoID(parsed any) json.RawMessage {
	obj, ok := parsed.(map[string]any)
	if !ok {
		return nil
	}
	if _, ok := obj["method"].(string); !ok {
		return nil
	}
	switch id := obj["id"].(type) {
	case string, float64:
		b, _ := json.Marshal(id)
		return b
	}
	return nil
}

func writeError(w http.ResponseWriter, status int, id json.RawMessage, err *Error) {
	if id == nil {
		id = nullID
	}
	writeJSON(w, status, response{JSONRPC: "2.0", ID: id, Error: err})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, stringify(v))
}

func writeSSEHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
}

func writeEvent(w http.ResponseWriter, v any) {
	_, _ = io.WriteString(w, "event: message\ndata: "+stringify(v)+"\n\n")
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}
