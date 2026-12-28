package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/DonaldMurillo/gofastr/core/handler"
)

const (
	ErrParse          = -32700
	ErrInvalidRequest = -32600
	ErrMethodNotFound = -32601
	ErrInvalidParams  = -32602
	ErrInternalError  = -32603

	// ErrResourceNotFound answers resources/read for a URI that is not registered or that the caller's gates hide.
	ErrResourceNotFound = -32002
)

// Request is a JSON-RPC 2.0 request.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is a JSON-RPC 2.0 response.
type Response struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *RPCError `json:"error,omitempty"`

	modern bool
}

// RPCError is a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`

	argsInvalid bool
}

// Error formats the code and message.
func (e *RPCError) Error() string {
	return fmt.Sprintf("RPC error %d: %s", e.Code, e.Message)
}

// HandleRequest dispatches one JSON-RPC 2.0 request and returns its response.
func (s *Server) HandleRequest(ctx context.Context, req Request) Response {
	if resp, refused := refuseEnvelope(req); refused {
		return resp
	}

	facts, rpcErr := readRequestFacts(req)
	if rpcErr != nil {
		return Response{JSONRPC: "2.0", ID: req.ID, Error: rpcErr}
	}
	if facts.modern || req.Method == "server/discover" {
		return s.handleModern(ctx, req, facts)
	}
	return s.dispatch(ctx, req)
}

func (s *Server) dispatch(ctx context.Context, req Request) Response {
	switch req.Method {
	case "tools/list", "resources/list", "resources/templates/list", "prompts/list":
		if err := s.checkServerGate(withListingCheck(ctx)); err != nil {
			return Response{JSONRPC: "2.0", ID: req.ID, Error: gateRefusal(err)}
		}
	case "tools/call", "resources/read", "resources/subscribe",
		"resources/unsubscribe", "prompts/get":
		ctx = withoutListingCheck(ctx)
		if err := s.checkServerGate(ctx); err != nil {
			return Response{JSONRPC: "2.0", ID: req.ID, Error: gateRefusal(err)}
		}
	}

	switch req.Method {
	case "tools/list":
		return s.handleToolsList(ctx, req)
	case "tools/call":
		return s.handleToolsCall(ctx, req)
	case "resources/list":
		return s.handleResourcesList(ctx, req)
	case "resources/read":
		return s.handleResourcesRead(ctx, req)
	case "resources/subscribe":
		return s.handleResourcesSubscribe(ctx, req)
	case "resources/unsubscribe":
		return s.handleResourcesUnsubscribe(ctx, req)
	case "resources/templates/list":
		return s.handleResourcesTemplatesList(ctx, req)
	case "prompts/list":
		return s.handlePromptsList(ctx, req)
	case "prompts/get":
		return s.handlePromptsGet(ctx, req)
	case "initialize":
		return s.handleInitialize(req)
	case "ping":
		return newSuccessResponse(req.ID, map[string]any{})
	default:
		return Response{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error: &RPCError{
				Code:    ErrMethodNotFound,
				Message: fmt.Sprintf("method %q not found", req.Method),
			},
		}
	}
}

// EnvelopeRefusal is the answer HandleRequest gives req before dispatch: -32600 for an id that is not a string, a
// number or null, or a jsonrpc other than "2.0", and -32602 for params holding a duplicate or case-folded key; nil when
// req passes. Over HTTP it answers 200.
func EnvelopeRefusal(req Request) *Response {
	if !validRequestID(req.ID) {
		resp := newErrorResponse(nil, ErrInvalidRequest, "invalid request: id must be a string, a number or null")
		return &resp
	}
	if req.JSONRPC != "2.0" {
		resp := newErrorResponse(req.ID, ErrInvalidRequest, "invalid or missing jsonrpc version")
		return &resp
	}
	if len(req.Params) > 0 {
		if err := handler.CheckObjectKeys(req.Params, handler.FoldJSONKey); err != nil {
			resp := newErrorResponse(req.ID, ErrInvalidParams, "invalid params: "+err.Error())
			return &resp
		}
	}
	return nil
}

func refuseEnvelope(req Request) (Response, bool) {
	if resp := EnvelopeRefusal(req); resp != nil {
		return *resp, true
	}
	return Response{}, false
}

func validRequestID(id any) bool {
	switch id.(type) {
	case nil, string, json.Number, float64, float32,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64:
		return true
	}
	return false
}

func newSuccessResponse(id any, result any) Response {
	return Response{
		JSONRPC: "2.0",
		ID:      id,
		Result:  result,
	}
}

func newErrorResponse(id any, code int, message string) Response {
	return Response{
		JSONRPC: "2.0",
		ID:      id,
		Error: &RPCError{
			Code:    code,
			Message: message,
		},
	}
}

// LatestProtocolVersion is the newest MCP revision the server speaks, a modern one that a request declares in its own `_meta`.
const LatestProtocolVersion = "2026-07-28"

// LatestHandshakeVersion is the newest revision initialize negotiates, answered when a client asks initialize for one it cannot serve.
const LatestHandshakeVersion = "2025-11-25"

var modernProtocolVersions = []string{LatestProtocolVersion}

var handshakeProtocolVersions = []string{LatestHandshakeVersion, "2025-06-18", "2025-03-26"}

var supportedProtocolVersions = append(append([]string(nil), modernProtocolVersions...), handshakeProtocolVersions...)

// SupportedProtocolVersions returns a copy of every MCP revision the server speaks, newest first: the modern ones a
// request declares per request, then the ones initialize negotiates.
func SupportedProtocolVersions() []string {
	return append([]string(nil), supportedProtocolVersions...)
}

// HandshakeProtocolVersions returns a copy of the MCP revisions initialize negotiates, newest first.
func HandshakeProtocolVersions() []string {
	return append([]string(nil), handshakeProtocolVersions...)
}

// NegotiateProtocolVersion is the revision initialize answers for its params: the one the client asked for when initialize
// negotiates it, and LatestHandshakeVersion otherwise.
func NegotiateProtocolVersion(params json.RawMessage) string {
	var p struct {
		ProtocolVersion json.RawMessage `json:"protocolVersion"`
	}
	if len(params) == 0 || json.Unmarshal(params, &p) != nil {
		return LatestHandshakeVersion
	}
	var requested string
	if json.Unmarshal(p.ProtocolVersion, &requested) != nil {
		return LatestHandshakeVersion
	}
	for _, v := range handshakeProtocolVersions {
		if v == requested {
			return v
		}
	}
	return LatestHandshakeVersion
}

func (s *Server) handleInitialize(req Request) Response {
	s.mu.RLock()
	serverInfo, instructions := s.serverInfoLocked(), s.instructions
	s.mu.RUnlock()
	capabilities := map[string]any{
		"tools": map[string]any{"listChanged": true},
	}
	if s.hasResources() || s.hasTemplates() {
		capabilities["resources"] = map[string]any{"listChanged": true, "subscribe": true}
	}
	if s.hasPrompts() {
		capabilities["prompts"] = map[string]any{"listChanged": true}
	}
	s.appendExtensionCapabilities(capabilities)
	result := map[string]any{
		"protocolVersion": NegotiateProtocolVersion(req.Params),
		"capabilities":    capabilities,
		"serverInfo":      serverInfo,
	}
	if instructions != "" {
		result["instructions"] = instructions
	}
	return newSuccessResponse(req.ID, result)
}
