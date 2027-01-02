package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// ToolHandler handles a tools/call; it returns a ToolResult, ImageResult, Content, []Content, string or any JSON value, and a non-nil error answers as a JSON-RPC error.
type ToolHandler func(ctx context.Context, params map[string]any) (any, error)

// Tool is a registered MCP tool.
type Tool struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	InputSchema  map[string]any `json:"inputSchema"`
	OutputSchema map[string]any `json:"outputSchema,omitempty"`
	// Annotations are the tool's behaviour hints in tools/list; see WithAnnotations.
	Annotations *Annotations `json:"annotations,omitempty"`
	// Icons are the tool's icons in tools/list; see WithToolIcons.
	Icons []Icon `json:"icons,omitempty"`
	// Meta is the tool's `_meta` in tools/list.
	Meta    map[string]any `json:"_meta,omitempty"`
	Handler ToolHandler    `json:"-"`

	// Gate hides the tool from tools/list and refuses tools/call for callers it refuses; see WithToolGate.
	Gate func(ctx context.Context) error `json:"-"`

	// LaxArgs turns off inputSchema validation of tools/call arguments; see WithLaxArgs.
	LaxArgs bool `json:"-"`

	devImplied bool

	callHandler  ToolHandler
	handlerGates []func(context.Context) error
	listGate     func(ctx context.Context) error
}

// ToolOption customizes a tool at registration.
type ToolOption func(*Tool)

// WithOutputSchema declares the JSON Schema of the tool's structuredContent.
func WithOutputSchema(schema map[string]any) ToolOption {
	return func(t *Tool) { t.OutputSchema = schema }
}

// WithToolMeta sets the tool's `_meta`, serialized verbatim in tools/list.
func WithToolMeta(meta map[string]any) ToolOption {
	return func(t *Tool) { t.Meta = meta }
}

// WithLaxArgs registers a tool whose arguments are not validated against its inputSchema; the tool validates them itself.
func WithLaxArgs() ToolOption {
	return func(t *Tool) { t.LaxArgs = true }
}

// WithDevImplied marks a tool that exists only because dev mode turned it on, so UnregisterDevImpliedTools withdraws it on a non-loopback bind.
func WithDevImplied() ToolOption {
	return func(t *Tool) { t.devImplied = true }
}

// DevImplied reports whether the tool was registered with WithDevImplied.
func (t Tool) DevImplied() bool { return t.devImplied }

// WithToolGate attaches a per-caller gate that hides the tool from tools/list and refuses tools/call before argument validation. It panics on a nil gate.
func WithToolGate(gate func(ctx context.Context) error) ToolOption {
	if gate == nil {
		panic("mcp.WithToolGate: nil gate — a nil precondition would silently allow every caller")
	}
	return func(t *Tool) { t.Gate = gate }
}

func withListingGate(gate func(ctx context.Context) error) ToolOption {
	return func(t *Tool) { t.listGate = gate }
}

func (t Tool) listingGate() func(ctx context.Context) error {
	var gates []func(ctx context.Context) error
	if t.Gate != nil {
		gates = append(gates, t.Gate)
	}
	if t.listGate != nil {
		gates = append(gates, t.listGate)
	}
	gates = append(gates, t.handlerGates...)
	if len(gates) == 0 {
		return nil
	}
	if len(gates) == 1 {
		return gates[0]
	}
	return func(ctx context.Context) error {
		for _, g := range gates {
			if err := gatedCall(g, ctx); err != nil {
				return err
			}
		}
		return nil
	}
}

// Server is an MCP server holding tool, resource, template and prompt registries.
type Server struct {
	mu    sync.RWMutex
	tools map[string]Tool

	resources  map[string]Resource
	extensions map[string]json.RawMessage

	name         string
	version      string
	instructions string
	details      ServerDetails

	prompts map[string]Prompt

	templates map[string]ResourceTemplate

	listPageSize int

	cursorSecret []byte

	registerHook func(toolName string)

	devImpliedBarred bool
	warnUnannotated  bool
	annotationWarned map[string]struct{}
	callGate         func(toolName string) error

	serverGate func(ctx context.Context) error

	allowedHosts        []string
	allowedOrigins      []string
	requireLoopbackHost bool

	sseMu           sync.Mutex
	sseSubs         map[*sseSubscriber]struct{}
	resourceSubs    map[string]int
	resourceSubsBy  map[resourceSubKey]int
	listenSubs      map[string]int
	listenSubsBy    map[resourceSubKey]int
	listenEpoch     int
	sseSeatCap      int
	sseStreamLimit  int
	sseSeatOverflow SeatOverflowPolicy
	sseSeatOrder    map[string][]*sseSubscriber
	sseKeepAlive    time.Duration
}

// NewServer returns a server with empty registries.
func NewServer() *Server {
	return &Server{
		tools:        make(map[string]Tool),
		name:         "GoFastr MCP",
		version:      "1.0.0",
		listPageSize: defaultListPageSize,
		sseSubs:      make(map[*sseSubscriber]struct{}),
		sseSeatOrder: make(map[string][]*sseSubscriber),
		resourceSubs: make(map[string]int),
	}
}

// SetServerInfo sets the serverInfo name and version initialize advertises.
func (s *Server) SetServerInfo(name, version string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.name = name
	s.version = version
}

// SetServerName sets the serverInfo name initialize advertises.
func (s *Server) SetServerName(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.name = name
}

// SetInstructions sets the instructions initialize returns, which tell a client when to use the server's tools; empty omits them.
func (s *Server) SetInstructions(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.instructions = text
}

// Instructions returns the text SetInstructions set.
func (s *Server) Instructions() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.instructions
}

// SetAnnotationWarnings logs a warning, once per tool, for each tool other than a WithDevImplied one that leaves readOnlyHint,
// destructiveHint or openWorldHint unset: for the tools already registered when it is turned on, and for each later RegisterTool.
func (s *Server) SetAnnotationWarnings(on bool) {
	type pending struct{ name, missing string }
	var warn []pending
	s.mu.Lock()
	s.warnUnannotated = on
	if on {
		for _, name := range slices.Sorted(maps.Keys(s.tools)) {
			if missing := s.claimAnnotationWarning(s.tools[name]); missing != "" {
				warn = append(warn, pending{name, missing})
			}
		}
	}
	s.mu.Unlock()
	for _, w := range warn {
		logUnhintedTool(w.name, w.missing)
	}
}

func (s *Server) claimAnnotationWarning(t Tool) string {
	if !s.warnUnannotated || t.devImplied {
		return ""
	}
	if _, done := s.annotationWarned[t.Name]; done {
		return ""
	}
	missing := missingListingHints(t.Annotations)
	if len(missing) == 0 {
		return ""
	}
	if s.annotationWarned == nil {
		s.annotationWarned = make(map[string]struct{})
	}
	s.annotationWarned[t.Name] = struct{}{}
	return strings.Join(missing, ", ")
}

func logUnhintedTool(name, missing string) {
	slog.Warn("mcp: tool leaves annotation hints unset; directory listings such as ChatGPT's require them",
		slog.String("tool", textsafe.SanitizeControlBytes(name)),
		slog.String("missing", missing))
}

// ServerInfo returns the serverInfo name and version.
func (s *Server) ServerInfo() (name, version string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.name, s.version
}

// SetRegisterHook sets a callback run for every registered tool; nil clears it.
func (s *Server) SetRegisterHook(fn func(toolName string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.registerHook = fn
}

// SetCallGate sets a gate by tool name; a refused tool answers as unknown and is left out of the listings; nil clears it.
func (s *Server) SetCallGate(fn func(toolName string) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.callGate = fn
}

// RegisterTool adds a tool; it errors on an empty name, a nil handler or a duplicate name.
func (s *Server) RegisterTool(name, description string, inputSchema map[string]any, fn ToolHandler, opts ...ToolOption) error {
	if name == "" {
		return fmt.Errorf("mcp: tool name must not be empty")
	}
	if fn == nil {
		return fmt.Errorf("mcp: tool handler must not be nil")
	}

	tool := Tool{
		Name:        name,
		Description: description,
		InputSchema: inputSchema,
		Handler:     fn,
	}
	for _, opt := range opts {
		opt(&tool)
	}
	tool.callHandler, tool.handlerGates = gatedParts(tool.Handler)

	s.mu.Lock()

	if tool.devImplied && s.devImpliedBarred {
		s.mu.Unlock()
		slog.Warn("mcp: dev-implied tool not registered: listener is not loopback",
			slog.String("tool", name))
		return nil
	}

	if _, exists := s.tools[name]; exists {
		s.mu.Unlock()
		return fmt.Errorf("mcp: tool %q already registered", name)
	}

	s.tools[name] = tool
	hook := s.registerHook
	missing := s.claimAnnotationWarning(tool)
	s.mu.Unlock()
	if missing != "" {
		logUnhintedTool(name, missing)
	}
	if hook != nil {
		hook(name)
	}
	s.notifySubscribers(sseNotification{
		method:   "notifications/tools/list_changed",
		itemGate: tool.listingGate(),
	})
	return nil
}

// UnregisterTool removes a tool and reports whether it was registered.
func (s *Server) UnregisterTool(name string) bool {
	s.mu.Lock()
	tool, ok := s.tools[name]
	if ok {
		delete(s.tools, name)
		delete(s.annotationWarned, name)
	}
	s.mu.Unlock()
	if !ok {
		return false
	}
	s.notifySubscribers(sseNotification{
		method:   "notifications/tools/list_changed",
		itemGate: tool.listingGate(),
	})
	return true
}

// UnregisterDevImpliedTools removes every WithDevImplied tool, returns their names sorted, and ignores later WithDevImplied registrations.
func (s *Server) UnregisterDevImpliedTools() []string {
	type withdrawn struct {
		name string
		gate func(ctx context.Context) error
	}
	s.mu.Lock()
	s.devImpliedBarred = true
	var out []withdrawn
	for name, tool := range s.tools {
		if tool.devImplied {
			delete(s.tools, name)
			delete(s.annotationWarned, name)
			out = append(out, withdrawn{name: name, gate: tool.listingGate()})
		}
	}
	s.mu.Unlock()
	if len(out) == 0 {
		return nil
	}
	sort.Slice(out, func(i, j int) bool {
		return (func(a, b withdrawn) int { return strings.Compare(a.name, b.name) })(out[i], out[j]) < 0
	})
	names := make([]string, len(out))
	for i, w := range out {
		names[i] = w.name
		s.notifySubscribers(sseNotification{
			method:   "notifications/tools/list_changed",
			itemGate: w.gate,
		})
	}
	return names
}

func (s *Server) getTool(name string) (Tool, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.tools[name]
	return t, ok
}

// HasTool reports whether a tool is registered under name, whatever its gates.
func (s *Server) HasTool(name string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.tools[name]
	return ok
}

// ListTools returns the tools the call gate allows, without applying per-caller gates; never serve it to a remote caller, use ListToolsFor.
func (s *Server) ListTools() []Tool {
	return s.listToolsUnfiltered()
}

// ListToolsFor returns the tools visible to the caller in ctx, as tools/list serves them.
func (s *Server) ListToolsFor(ctx context.Context) ([]Tool, error) {
	if err := s.checkServerGate(withListingCheck(ctx)); err != nil {
		return nil, err
	}
	return s.listTools(ctx), nil
}

func (s *Server) listTools(ctx context.Context) []Tool {
	tools := s.toolSnapshot(func(t Tool) bool { return !gateRefused(t.listingGate(), ctx) })
	sort.Slice(tools, func(i, j int) bool {
		return (func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })(tools[i], tools[j]) < 0
	})
	return tools
}

func (s *Server) toolSnapshot(keep func(Tool) bool) []Tool {
	var gate func(string) error
	return gatedSnapshot(s, func() map[string]Tool {
		gate = s.callGate
		return s.tools
	}, func(t Tool) Tool {
		t.Annotations = clonedAnnotations(t.Annotations)
		return t
	}, func(t Tool) bool {
		return (gate == nil || runCallGate(gate, t.Name) == nil) && keep(t)
	})
}

// gatedSnapshot copies registry, read under the read lock, with clone, then keeps what keep accepts after the lock is released.
func gatedSnapshot[T any](s *Server, registry func() map[string]T, clone func(T) T, keep func(T) bool) []T {
	s.mu.RLock()
	all := registry()
	snapshot := make([]T, 0, len(all))
	for _, v := range all {
		snapshot = append(snapshot, clone(v))
	}
	s.mu.RUnlock()
	return slices.DeleteFunc(snapshot, func(v T) bool { return !keep(v) })
}

// guarded runs fn and reports whether it panicked, logging the recovered panic, scrubbed, with operation, attrs and the stack.
func guarded(operation string, fn func(), attrs ...slog.Attr) (panicked bool) {
	defer func() {
		if rec := recover(); rec != nil {
			attrs = append([]slog.Attr{slog.String("operation", operation)}, attrs...)
			attrs = append(attrs, slog.String("panic", textsafe.Recovered(rec)), slog.String("stack", string(debug.Stack())))
			slog.Default().LogAttrs(context.Background(), slog.LevelError, "panic in MCP "+operation+" recovered", attrs...)
			panicked = true
		}
	}()
	fn()
	return false
}

func nameAttr(key, name string) slog.Attr {
	return slog.String(key, textsafe.SanitizeControlBytes(name))
}

type listingCheckKey struct{}
type notificationCheckKey struct{}

// IsListingCheck reports whether ctx is running an explicit listing visibility
// check (tools/list, ListToolsFor, resources/list, resources/templates/list,
// prompts/list) rather than a direct invocation or notification fanout.
func IsListingCheck(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(listingCheckKey{}).(bool)
	return v
}

// IsNotificationCheck reports whether ctx is running an SSE notification
// visibility check (such as list_changed or resource updated fanout) rather
// than an explicit listing or direct invocation.
func IsNotificationCheck(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(notificationCheckKey{}).(bool)
	return v
}

func withListingCheck(ctx context.Context) context.Context {
	return context.WithValue(ctx, listingCheckKey{}, true)
}

func withNotificationCheck(ctx context.Context) context.Context {
	return context.WithValue(context.WithValue(ctx, listingCheckKey{}, false), notificationCheckKey{}, true)
}

func gateRefused(gate func(ctx context.Context) error, ctx context.Context) bool {
	if gate == nil {
		return false
	}
	var err error
	checkCtx := withListingCheck(ctx)
	return guarded("listing gate", func() { err = gate(checkCtx) }) || err != nil
}

func (s *Server) checkToolGate(ctx context.Context, t Tool) (err error) {
	if t.Gate == nil {
		return nil
	}
	if guarded("tool gate", func() { err = t.Gate(ctx) }, nameAttr("tool", t.Name)) {
		return &RPCError{Code: ErrInternalError, Message: "internal tool error"}
	}
	return err
}

func gateRefusal(err error) *RPCError {
	if rpcErr, ok := errors.AsType[*RPCError](err); ok {
		return rpcErr
	}
	return &RPCError{Code: ErrInvalidParams, Message: err.Error()}
}

func runCallGate(gate func(toolName string) error, name string) (err error) {
	if guarded("call gate", func() { err = gate(name) }, nameAttr("tool", name)) {
		return errors.New("internal tool error")
	}
	return err
}

func (s *Server) listToolsUnfiltered() []Tool {
	return s.toolSnapshot(func(Tool) bool { return true })
}

// SetGate sets a server-wide gate over every tools, resources and prompts method and the notification stream; initialize and ping stay open; nil clears it.
func (s *Server) SetGate(gate func(ctx context.Context) error) {
	s.mu.Lock()
	s.serverGate = gate
	s.mu.Unlock()
}

func (s *Server) checkServerGate(ctx context.Context) (err error) {
	s.mu.RLock()
	gate := s.serverGate
	s.mu.RUnlock()
	if gate == nil {
		return nil
	}
	if guarded("server gate", func() { err = gate(ctx) }) {
		return errors.New("internal tool error")
	}
	return err
}

// CallTool runs a tool in process with its own gates and argument validation, but not the server-wide gate.
func (s *Server) CallTool(ctx context.Context, name string, params map[string]any) (any, error) {
	//gofastr:allow(nilmapwrite) omitted arguments reach the handler as a nil map by contract (mcp.md, schema enforcement)
	return s.callTool(ctx, name, params)
}

// CallToolFor runs a tool for a remote caller arriving through another surface: the server-wide gate first, then everything CallTool runs.
func (s *Server) CallToolFor(ctx context.Context, name string, params map[string]any) (any, error) {
	if err := s.checkServerGate(withoutListingCheck(ctx)); err != nil {
		return nil, gateRefusal(err)
	}
	//gofastr:allow(nilmapwrite) omitted arguments reach the handler as a nil map by contract (mcp.md, schema enforcement)
	return s.callTool(ctx, name, params)
}

// ToolNotFound is the -32602 answer to a tools/call naming a tool the server does not have or hides from the caller.
func ToolNotFound(name string) *RPCError {
	return &RPCError{Code: ErrInvalidParams, Message: fmt.Sprintf("tool %q not found", name)}
}

func (s *Server) callTool(ctx context.Context, name string, params map[string]any) (any, error) {
	ctx = withoutListingCheck(ctx)
	t, ok := s.getTool(name)
	if !ok {
		return nil, ToolNotFound(name)
	}
	if err := s.checkCallGates(ctx, name, t); err != nil {
		return nil, err
	}
	if !t.LaxArgs {
		if err := validateToolArgs(t.InputSchema, params); err != nil {
			return nil, &RPCError{
				Code:        ErrInvalidParams,
				Message:     err.Error(),
				argsInvalid: true,
			}
		}
	}

	result, err := s.invokeHandler(ctx, t, params)
	if err != nil {
		return nil, s.formatCallError(ctx, name, err)
	}
	return result, nil
}

func withoutListingCheck(ctx context.Context) context.Context {
	return context.WithValue(context.WithValue(ctx, listingCheckKey{}, false), notificationCheckKey{}, false)
}

func (s *Server) checkCallGates(ctx context.Context, name string, t Tool) error {
	s.mu.RLock()
	gate := s.callGate
	s.mu.RUnlock()
	if gate != nil {
		if err := runCallGate(gate, name); err != nil {
			return ToolNotFound(name)
		}
	}
	if gErr := s.checkToolGate(ctx, t); gErr != nil {
		return maskedRefusalRPC(gErr, ToolNotFound(name))
	}
	for _, hGate := range t.handlerGates {
		if gErr := gatedCall(hGate, ctx); gErr != nil {
			return maskedRefusalRPC(gErr, ToolNotFound(name))
		}
	}
	return nil
}

func (s *Server) formatCallError(ctx context.Context, name string, err error) error {
	if errors.Is(err, errGatedHidden) {
		return ToolNotFound(name)
	}
	if rpcErr, ok := callerFacingError(ctx, err); ok {
		return rpcErr
	}
	slog.Error("mcp: tool handler failed",
		slog.String("tool", name),
		slog.String("err", err.Error()))
	return &RPCError{
		Code:    ErrInternalError,
		Message: "internal tool error",
	}
}

func callerFacingError(ctx context.Context, err error) (*RPCError, bool) {
	if rpcErr, ok := errors.AsType[*RPCError](err); ok {
		if rpcErr.argsInvalid {
			out := *rpcErr
			out.argsInvalid = false
			return &out, true
		}
		return rpcErr, true
	}
	refusal, ok := errors.AsType[*handler.Error](err)
	if !ok || refusal.Code < 400 || refusal.Code >= 500 {
		return nil, false
	}
	message := refusal.Message
	data := map[string]any{"code": refusal.Code}
	if !refusal.Reason.IsZero() {
		message = refusal.Reason.Text(ctx, refusal.Params)
		data["reason"] = refusal.Reason.Code()
	}
	if fields, reasons := handler.ViolationBodies(ctx, refusal.Violations); len(fields) > 0 {
		data["fields"], data["field_reasons"] = fields, reasons
	}
	return &RPCError{Code: ErrInvalidParams, Message: message, Data: data}, true
}

func (s *Server) invokeHandler(ctx context.Context, t Tool, params map[string]any) (result any, err error) {
	ctx = enterTool(ctx)
	h := t.Handler
	if t.callHandler != nil {
		h = t.callHandler
	}
	if guarded("tool handler", func() { result, err = h(ctx, params) }, nameAttr("tool", t.Name)) {
		return nil, &RPCError{Code: ErrInternalError, Message: "internal tool error"}
	}
	return result, err
}
