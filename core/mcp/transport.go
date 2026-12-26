package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mediatype"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/internal/sseframe"
)

const maxMCPBodyBytes = int(bodylimit.MaxJSONBodyBytes)

const sseWriteTimeout = 10 * time.Second

const sseKeepAliveEvery = 15 * time.Second

func decodeMCPRequest(w http.ResponseWriter, r *http.Request, req *Request) (ok, notification bool) {
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		i18n.HTTPError(w, r, http.StatusUnsupportedMediaType, i18n.StatusPhrase(http.StatusUnsupportedMediaType))
		return false, false
	}
	body := http.MaxBytesReader(w, r.Body, int64(maxMCPBodyBytes))
	defer body.Close()
	raw, err := io.ReadAll(body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errorAsMaxBytes(err, &maxErr) {
			i18n.HTTPError(w, r, http.StatusRequestEntityTooLarge, i18n.StatusPhrase(http.StatusRequestEntityTooLarge))
			return false, false
		}
		writeEnvelopeError(w, newErrorResponse(nil, ErrParse, "invalid JSON: "+handler.BodyReadDetail(err).Error()))
		return false, false
	}
	notification, errResp := DecodeRequest(raw, req)
	if errResp != nil {
		writeEnvelopeError(w, *errResp)
		return false, false
	}
	return true, notification
}

func writeEnvelopeError(w http.ResponseWriter, resp Response) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_, _ = w.Write(encodeResponse(resp))
}

// MarshalJSONRPCLine encodes msg as a newline-terminated JSON line. If msg
// cannot be marshaled, it logs the error and falls back to a JSON-RPC -32603
// internal error response under id (or a null id if id itself cannot marshal).
func MarshalJSONRPCLine(msg, id any, fallbackMsg string) []byte {
	b, err := json.Marshal(msg)
	if err == nil {
		return append(b, '\n')
	}
	slog.Error("mcp: response encode failed", slog.String("err", err.Error()))
	b, err = json.Marshal(newErrorResponse(id, ErrInternalError, fallbackMsg))
	if err != nil {
		b, _ = json.Marshal(newErrorResponse(nil, ErrInternalError, fallbackMsg)) //gofastr:allow(discardeddecode) the last-resort reply: a null id and a fixed message hold nothing that can fail to encode
	}
	return append(b, '\n')
}

func encodeResponse(resp Response) []byte {
	return MarshalJSONRPCLine(resp, resp.ID, "internal error")
}

// DecodeEnvelope decodes one JSON-RPC message into dst with numbers kept exact, answering -32700 for bytes that are not
// JSON and -32600 for an envelope handler.UnmarshalStrict refuses, such as one with a duplicate, case-folded or unknown key.
func DecodeEnvelope(raw []byte, dst any) *RPCError {
	if !json.Valid(raw) {
		return &RPCError{Code: ErrParse, Message: "invalid JSON"}
	}
	if err := handler.UnmarshalStrict(raw, dst, handler.UseNumber()); err != nil {
		return &RPCError{Code: ErrInvalidRequest, Message: "invalid request: " + err.Error()}
	}
	return nil
}

// DecodeRequest decodes one JSON-RPC message as every core/mcp transport does: DecodeEnvelope's checks, then a
// message with no id key is a notification, refused -32600 unless it carries jsonrpc 2.0 and a method. A refusal is
// answered before dispatch, 400 over HTTP; EnvelopeRefusal then checks a request's id and version.
func DecodeRequest(raw []byte, req *Request) (notification bool, errResp *Response) {
	if rpcErr := DecodeEnvelope(raw, req); rpcErr != nil {
		return false, &Response{JSONRPC: "2.0", Error: rpcErr}
	}
	var env struct {
		ID json.RawMessage `json:"id"`
	}
	//gofastr:allow(GOFASTR1407) raw already passed handler.UnmarshalStrict above, so both decodes read the one "id" key; this pass only reads whether it is present
	if err := json.Unmarshal(raw, &env); err != nil {
		resp := newErrorResponse(nil, ErrInvalidRequest, "invalid request: "+handler.JSONErrorDetail(err).Error())
		return false, &resp
	}
	if env.ID == nil {
		if req.JSONRPC != "2.0" || req.Method == "" {
			resp := newErrorResponse(nil, ErrInvalidRequest, "invalid request: a notification needs jsonrpc 2.0 and a method")
			return false, &resp
		}
		return true, nil
	}
	return false, nil
}

// ProtocolVersionHeader is the HTTP header a client names its negotiated MCP revision in on every request after initialize.
const ProtocolVersionHeader = "MCP-Protocol-Version"

// VersionHeaderError is the -32600 refusal of a request whose MCP-Protocol-Version header values name a revision
// initialize does not negotiate, or repeat; nil when there is no header or method is initialize.
func VersionHeaderError(values []string, method string) *RPCError {
	if len(values) == 0 || method == "initialize" {
		return nil
	}
	requested := strings.TrimSpace(values[0])
	if len(values) == 1 && slices.Contains(handshakeProtocolVersions, requested) {
		return nil
	}
	if len(requested) > maxEchoedVersionBytes {
		requested = requested[:maxEchoedVersionBytes]
	}
	msg := "unsupported " + ProtocolVersionHeader
	if len(values) > 1 {
		msg = "repeated " + ProtocolVersionHeader
	}
	return &RPCError{Code: ErrInvalidRequest, Message: msg, Data: map[string]any{"supported": SupportedProtocolVersions(), "requested": requested}}
}

func refuseVersionHeader(w http.ResponseWriter, r *http.Request, req Request) bool {
	if resp := versionHeaderRefusal(r.Header, req); resp != nil {
		writeEnvelopeError(w, *resp)
		return true
	}
	return false
}

func versionHeaderRefusal(h http.Header, req Request) *Response {
	rpcErr := VersionHeaderError(h.Values(ProtocolVersionHeader), req.Method)
	if rpcErr == nil {
		return nil
	}
	return &Response{JSONRPC: "2.0", ID: replyID(req.ID), Error: rpcErr}
}

// Standard request headers the 2026-07-28 Streamable HTTP transport mirrors from the body.
const (
	MethodHeader = "Mcp-Method"
	NameHeader   = "Mcp-Name"
)

var nameHeaderMethods = map[string]bool{"tools/call": true, "resources/read": true, "prompts/get": true}

func refuseHTTPHeaders(w http.ResponseWriter, r *http.Request, req Request, notification bool) bool {
	if resp := HTTPHeaderRefusal(r.Header, req, notification); resp != nil {
		writeEnvelopeError(w, *resp)
		return true
	}
	return false
}

// HTTPHeaderRefusal is the 400 answer ServeHTTP and ServeSSE's POST give a decoded message for its MCP headers: the
// VersionHeaderError refusal, or -32020 for a per-request revision header on a request whose params._meta declares
// none and for a modern request whose headers disagree with its body; nil when the headers pass.
func HTTPHeaderRefusal(h http.Header, req Request, notification bool) *Response {
	if notification {
		if v := h.Values(ProtocolVersionHeader); len(v) == 1 && slices.Contains(modernProtocolVersions, strings.TrimSpace(v[0])) {
			return nil
		}
		return versionHeaderRefusal(h, req)
	}
	facts, rpcErr := readRequestFacts(req)
	if rpcErr != nil {
		return nil
	}
	if !facts.modern {
		values := h.Values(ProtocolVersionHeader)
		if len(values) == 1 && slices.Contains(modernProtocolVersions, strings.TrimSpace(values[0])) {
			if req.Method == "server/discover" {
				return nil
			}
			resp := headerMismatch(replyID(req.ID), ProtocolVersionHeader+" names a per-request revision but params._meta carries no "+MetaProtocolVersion)
			return &resp
		}
		return versionHeaderRefusal(h, req)
	}
	if msg := modernHeaderMismatch(h, req, facts); msg != "" {
		resp := headerMismatch(replyID(req.ID), msg)
		return &resp
	}
	return nil
}

func modernHeaderMismatch(h http.Header, req Request, facts requestFacts) string {
	version, msg := singleHeader(h, ProtocolVersionHeader)
	if msg != "" {
		return msg
	}
	if version != facts.version {
		return ProtocolVersionHeader + " header does not match params._meta " + MetaProtocolVersion
	}
	method, msg := singleHeader(h, MethodHeader)
	if msg != "" {
		return msg
	}
	if method != req.Method {
		return MethodHeader + " header does not match the request method"
	}
	if !nameHeaderMethods[req.Method] {
		return ""
	}
	name, msg := singleHeader(h, NameHeader)
	if msg != "" {
		return msg
	}
	decoded, ok := decodeHeaderValue(name)
	if !ok {
		return NameHeader + " header is not valid base64 inside its =?base64?...?= sentinel"
	}
	if !facts.hasName || decoded != facts.name {
		return NameHeader + " header does not match the request body"
	}
	return ""
}

func singleHeader(h http.Header, name string) (string, string) {
	values := h.Values(name)
	if len(values) == 0 {
		return "", "missing " + name + " header"
	}
	if len(values) > 1 {
		return "", "repeated " + name + " header"
	}
	for _, c := range []byte(values[0]) {
		if (c < 0x20 || c > 0x7e) && c != '\t' {
			return "", name + " header holds a character outside visible ASCII, space and tab"
		}
	}
	return values[0], ""
}

func decodeHeaderValue(v string) (string, bool) {
	const prefix, suffix = "=?base64?", "?="
	if !strings.HasPrefix(v, prefix) || !strings.HasSuffix(v, suffix) || len(v) < len(prefix)+len(suffix) {
		return v, true
	}
	b, err := base64.StdEncoding.DecodeString(v[len(prefix) : len(v)-len(suffix)])
	if err != nil || !utf8.Valid(b) {
		return "", false
	}
	return string(b), true
}

func headerMismatch(id any, msg string) Response {
	return newErrorResponse(id, ErrHeaderMismatch, "Header mismatch: "+msg)
}

func httpStatusFor(resp Response) int {
	if resp.Error == nil {
		return http.StatusOK
	}
	switch resp.Error.Code {
	case ErrUnsupportedProtocolVersion, ErrHeaderMismatch, ErrMissingRequiredClientCapability:
		return http.StatusBadRequest
	case ErrMethodNotFound:
		if resp.modern {
			return http.StatusNotFound
		}
	}
	return http.StatusOK
}

// replyID is the id a transport-level refusal answers under: the request's own when it is a valid scalar, else null.
func replyID(id any) any {
	if !validRequestID(id) {
		return nil
	}
	return id
}

func errorAsMaxBytes(err error, target **http.MaxBytesError) bool {
	for e := err; e != nil; {
		if m, ok := e.(*http.MaxBytesError); ok {
			*target = m
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := e.(unwrapper)
		if !ok {
			return false
		}
		e = u.Unwrap()
	}
	return false
}

func (s *Server) originOK(r *http.Request) bool {
	s.mu.RLock()
	origins := s.allowedOrigins
	hosts := s.allowedHosts
	loopbackOnly := s.requireLoopbackHost
	s.mu.RUnlock()
	if !netguard.OriginAllowed(r, origins) {
		return false
	}
	if handler.IsCrossOriginFetchMetadata(r) && !originInAllowList(r, origins) {
		return false
	}
	if loopbackOnly && !netguard.IsLoopbackAuthority(r.Host) {
		return false
	}
	if len(hosts) == 0 {
		return true
	}
	for _, h := range hosts {
		if strings.EqualFold(r.Host, h) {
			return true
		}
	}
	return false
}

func originInAllowList(r *http.Request, allowed []string) bool {
	vals := r.Header.Values("Origin")
	if len(vals) != 1 || vals[0] == "" {
		return false
	}
	for _, o := range allowed {
		if strings.EqualFold(vals[0], o) {
			return true
		}
	}
	return false
}

// SetAllowedHosts pins the Host authorities the HTTP transports answer on; an empty list leaves Host unchecked.
func (s *Server) SetAllowedHosts(hosts []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.allowedHosts = append([]string(nil), hosts...)
}

// SetRequireLoopbackHost restricts the HTTP transports to loopback Host authorities; it stops DNS rebinding, not a direct TCP client, so pair it with a loopback bind.
func (s *Server) SetRequireLoopbackHost(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requireLoopbackHost = v
}

// SetAllowedOrigins permits cross-origin browser Origins, such as tunnels.
func (s *Server) SetAllowedOrigins(origins []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.allowedOrigins = append([]string(nil), origins...)
}

// ServeHTTP answers one JSON-RPC request per POST.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		i18n.HTTPError(w, r, http.StatusMethodNotAllowed, i18n.StatusPhrase(http.StatusMethodNotAllowed))
		return
	}
	if !s.originOK(r) {
		i18n.HTTPError(w, r, http.StatusForbidden, i18n.ReasonCrossOriginHost)
		return
	}

	w.Header().Set("Cache-Control", "no-store")

	var req Request
	ok, notification := decodeMCPRequest(w, r, &req)
	if !ok {
		return
	}
	if refuseHTTPHeaders(w, r, req, notification) {
		return
	}
	if notification {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	ctx := r.Context()
	ctx = context.WithValue(ctx, contextKey{}, r)

	resp := s.HandleRequest(ctx, req)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(httpStatusFor(resp))
	_, _ = w.Write(encodeResponse(resp))
}

// ServeStdio answers newline-delimited JSON-RPC from in to out; it returns at EOF, with ctx's error once ctx ends,
// or with the error of a reply it could not write.
func (s *Server) ServeStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64<<10), maxMCPBodyBytes+2)
	encoder := json.NewEncoder(out)
	tooLong := func() error {
		return errors.Join(bufio.ErrTooLong, encoder.Encode(Response{
			JSONRPC: "2.0",
			Error: &RPCError{
				Code:    ErrInvalidParams,
				Message: fmt.Sprintf("request line exceeds %d bytes", maxMCPBodyBytes),
			},
		}))
	}

	lines := make(chan []byte)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		defer close(lines)
		for scanner.Scan() {
			select {
			case lines <- bytes.Clone(scanner.Bytes()):
			case <-stop:
				return
			}
		}
	}()

	for {
		var line []byte
		var open bool
		select {
		case <-ctx.Done():
			return ctx.Err()
		case line, open = <-lines:
		}
		if !open {
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(line) == 0 {
			continue
		}
		if len(line) > maxMCPBodyBytes {
			return tooLong()
		}

		var req Request
		notification, errResp := DecodeRequest(line, &req)
		if errResp != nil {
			if _, err := out.Write(encodeResponse(*errResp)); err != nil {
				return err
			}
			continue
		}

		if notification {
			continue
		}

		resp := s.HandleRequest(ctx, req)
		if _, err := out.Write(encodeResponse(resp)); err != nil {
			return err
		}
	}

	err := scanner.Err()
	if errors.Is(err, bufio.ErrTooLong) {
		return tooLong()
	}
	return err
}

// ServeSSE returns a handler answering JSON-RPC POSTs at path and holding a GET stream of server notifications.
func (s *Server) ServeSSE(path string) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			s.ssePostHandler(w, r)
			return
		}

		if r.Method == http.MethodGet {
			s.sseStream(w, r, path)
			return
		}

		i18n.HTTPError(w, r, http.StatusMethodNotAllowed, i18n.StatusPhrase(http.StatusMethodNotAllowed))
	})

	return mux
}

func (s *Server) ssePostHandler(w http.ResponseWriter, r *http.Request) {
	if !s.originOK(r) {
		i18n.HTTPError(w, r, http.StatusForbidden, i18n.ReasonCrossOriginHost)
		return
	}
	w.Header().Set("Cache-Control", "no-store")

	var req Request
	ok, notification := decodeMCPRequest(w, r, &req)
	if !ok {
		return
	}
	if refuseHTTPHeaders(w, r, req, notification) {
		return
	}
	if notification {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	ctx := r.Context()
	ctx = context.WithValue(ctx, contextKey{}, r)
	ctx = context.WithValue(ctx, listenKey{}, true)

	if req.Method == "subscriptions/listen" {
		if facts, rpcErr := readRequestFacts(req); rpcErr == nil && facts.modern && slices.Contains(modernProtocolVersions, facts.version) {
			s.serveListen(w, r, ctx, req)
			return
		}
	}

	if mediatype.Fold(r.Header.Get("Accept")) == "text/event-stream" {
		resp := s.HandleRequest(ctx, req)
		if status := httpStatusFor(resp); status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write(encodeResponse(resp))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(httpStatusFor(resp))

		data := bytes.TrimSuffix(encodeResponse(resp), []byte("\n"))
		StreamSSE(w, "message", string(data))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		return
	}

	resp := s.HandleRequest(ctx, req)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(httpStatusFor(resp))
	_, _ = w.Write(encodeResponse(resp))
}

func (s *Server) sseGetHandler(w http.ResponseWriter, r *http.Request) {
	s.sseStream(w, r, "/sse")
}

func (s *Server) sseStream(w http.ResponseWriter, r *http.Request, path string) {
	if !s.originOK(r) {
		i18n.HTTPError(w, r, http.StatusForbidden, i18n.ReasonCrossOriginHost)
		return
	}

	if v := r.Header.Values(ProtocolVersionHeader); len(v) == 1 && slices.Contains(modernProtocolVersions, strings.TrimSpace(v[0])) {
		i18n.HTTPError(w, r, http.StatusMethodNotAllowed, i18n.StatusPhrase(http.StatusMethodNotAllowed))
		return
	}
	if refuseVersionHeader(w, r, Request{}) {
		return
	}

	ctx := context.WithValue(r.Context(), contextKey{}, r)

	if err := s.checkServerGate(ctx); err != nil {
		i18n.HTTPError(w, r, http.StatusForbidden, i18n.StatusPhrase(http.StatusForbidden))
		return
	}

	key := sseSeatKey(ctx, r)
	sub, ok := s.addSSESubscriber(ctx, key)
	if !ok {
		i18n.HTTPError(w, r, http.StatusTooManyRequests, i18n.ReasonTooManyStreams)
		return
	}
	defer s.removeSSESubscriber(sub)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	s.pumpSSE(w, r, sub, "endpoint", path, func(n sseNotification) ([]byte, bool) {
		data, err := json.Marshal(jsonrpcNotification{JSONRPC: "2.0", Method: n.method, Params: n.params})
		return data, err == nil
	})
}

// pumpSSE writes the opening event and then every notification encode accepts to sub's stream, with keep-alives, until
// the request ends, the stream is dropped, a write fails or the caller's principal no longer holds. It reports whether
// the server ended the stream (dropped or no longer held) while it could still be written, and writes a final event
// through the returned func, which is nil otherwise.
func (s *Server) pumpSSE(w http.ResponseWriter, r *http.Request, sub *sseSubscriber, openEvent, openData string, encode func(sseNotification) ([]byte, bool)) func(event, data string) bool {
	rc := http.NewResponseController(w)
	ew := &errWriter{w: w}
	writeSSEEvent := func(event, data string) bool {
		if err := rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout)); err != nil {
			if !errors.Is(err, http.ErrNotSupported) {
				return false
			}
		}
		StreamSSE(ew, event, data)
		if ew.err != nil {
			return false
		}
		if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		_ = rc.SetWriteDeadline(time.Time{})
		return true
	}

	if !writeSSEEvent(openEvent, openData) {
		return nil
	}

	callerHeld := func() (context.Context, bool) {
		live, held := handler.RecheckPrincipal(sub.ctx)
		if !held || handler.GetTenantID(live) != handler.GetTenantID(sub.ctx) {
			return nil, false
		}
		return live, true
	}

	every := s.sseKeepAlive
	if every <= 0 {
		every = sseKeepAliveEvery
	}
	keepAlive := time.NewTicker(every)
	defer keepAlive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-keepAlive.C:
			if _, held := callerHeld(); !held {
				return writeSSEEvent
			}
			if !writeSSEComment(rc, ew) {
				return nil
			}
		case n, ok := <-sub.ch:
			if !ok {
				return writeSSEEvent
			}
			live, held := callerHeld()
			if !held {
				return writeSSEEvent
			}
			if !s.subscriberMayReceive(live, n) {
				continue
			}
			data, ok := encode(n)
			if !ok {
				continue
			}
			if !writeSSEEvent("message", string(data)) {
				return nil
			}
		}
	}
}

func writeSSEComment(rc *http.ResponseController, ew *errWriter) bool {
	if err := rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return false
	}
	if _, err := io.WriteString(ew, ": keep-alive\n\n"); err != nil {
		return false
	}
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return false
	}
	_ = rc.SetWriteDeadline(time.Time{})
	return true
}

type contextKey struct{}

// WithRequest stores the inbound request in ctx for tool handlers and gates.
func WithRequest(ctx context.Context, r *http.Request) context.Context {
	return context.WithValue(ctx, contextKey{}, r)
}

// RequestFromContext returns the inbound request the transport stored, if any.
func RequestFromContext(ctx context.Context) (*http.Request, bool) {
	r, ok := ctx.Value(contextKey{}).(*http.Request)
	return r, ok
}

type errWriter struct {
	w   io.Writer
	err error
}

func (ew *errWriter) Write(p []byte) (int, error) {
	if ew.err != nil {
		return 0, ew.err
	}
	n, err := ew.w.Write(p)
	if err != nil {
		ew.err = err
	}
	return n, err
}

// StreamSSE writes one SSE event, cutting event at its first CR, LF or NUL and writing each line of data as its own data line.
func StreamSSE(w io.Writer, event, data string) {
	var b strings.Builder
	sseframe.AppendBytes(&b, "", event, false, data)
	_, _ = io.WriteString(w, b.String())
}
