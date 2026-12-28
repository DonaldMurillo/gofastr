package mcpserver

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/gate"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/resources"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// Server answers newline-delimited MCP JSON-RPC on an io.Reader/io.Writer pair, stdin and stdout by default.
type Server struct {
	Mux     *multiplex.Mux
	Catalog *resources.Catalog
	// IdentityClass is the class every command from this connection carries; New sets IdentityAgent, and each HTTP POST the verified token's class.
	IdentityClass control.IdentityClass
	// RequiredToken, when set, must equal $GOFASTR_HARNESS_TOKEN or Serve refuses to start.
	RequiredToken string
	// Claims scope the sessions and commands this connection may use; nil allows all.
	Claims          *auth.Claims
	principal       ids.Principal
	in              io.Reader
	out             io.Writer
	mu              sync.Mutex
	inflight        *inflightTable
	owner           [2]string
	httpHeader      http.Header
	envelopeRefused atomic.Bool
	oneMessage      bool
}
type inflightTable struct {
	mu      sync.Mutex
	cancels map[[3]string]context.CancelCauseFunc
	count   map[[2]string]int
}

const (
	maxInFlight      = 32
	maxEventsPerRead = 1000
)

var (
	errIDInFlight      = errors.New("request id already in flight")
	errTooManyInFlight = errors.New("too many requests in flight")
	errClientCancelled = errors.New("mcpserver: request cancelled by the client")
	errTokenRevoked    = errors.New("mcpserver: token revoked")
	closedEvents       = func() chan control.EventEnvelope { ch := make(chan control.EventEnvelope); close(ch); return ch }()
)

func newInflightTable() *inflightTable {
	return &inflightTable{cancels: map[[3]string]context.CancelCauseFunc{}, count: map[[2]string]int{}}
}
func requestKey(id any) string {
	if b, err := json.Marshal(id); err == nil {
		return string(b)
	}
	return fmt.Sprint(id)
}
func (t *inflightTable) track(ctx context.Context, owner [2]string, id any) (context.Context, func(), error) {
	key := [3]string{owner[0], owner[1], requestKey(id)}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, busy := t.cancels[key]; busy {
		return nil, nil, errIDInFlight
	}
	if t.count[owner] >= maxInFlight {
		return nil, nil, errTooManyInFlight
	}
	reqCtx, cancel := context.WithCancelCause(ctx)
	t.cancels[key], t.count[owner] = cancel, t.count[owner]+1
	return reqCtx, func() {
		t.mu.Lock()
		delete(t.cancels, key)
		if t.count[owner]--; t.count[owner] <= 0 {
			delete(t.count, owner)
		}
		t.mu.Unlock()
		cancel(nil)
	}, nil
}

// New returns a stdio Server whose clients are agent-class.
func New(mux *multiplex.Mux, catalog *resources.Catalog) *Server {
	return &Server{
		Mux: mux, Catalog: catalog, IdentityClass: control.IdentityAgent,
		principal: ids.Principal(ids.NewClientID()), inflight: newInflightTable(), in: os.Stdin, out: os.Stdout,
	}
}
func (s *Server) WithIO(in io.Reader, out io.Writer) *Server { s.in, s.out = in, out; return s }

func (s *Server) newScanner() *bufio.Scanner {
	scanner := bufio.NewScanner(s.in)
	scanner.Buffer(make([]byte, 64*1024), gate.MaxCommandBytes+1)
	if s.oneMessage {
		scanner.Split(func(d []byte, eof bool) (int, []byte, error) {
			if !eof || len(d) == 0 {
				return 0, nil, nil
			}
			return len(d), d, nil
		})
	}
	return scanner
}

// Serve answers requests until the reader ends, each on its own goroutine, and waits for every answer.
func (s *Server) Serve(ctx context.Context) error {
	if s.RequiredToken != "" && subtle.ConstantTimeCompare([]byte(os.Getenv("GOFASTR_HARNESS_TOKEN")), []byte(s.RequiredToken)) != 1 {
		return errors.New("mcpserver: GOFASTR_HARNESS_TOKEN missing or wrong")
	}
	scanner := s.newScanner()
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, maxInFlight)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		req, notification, ok := s.decodeRequest(scanner.Bytes())
		if !ok {
			continue
		}
		if notification {
			s.handleNotification(req)
			continue
		}
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		s.startRequest(ctx, req, slots, &wg)
	}
	return scanner.Err()
}
func (s *Server) startRequest(ctx context.Context, req mcp.Request, slots chan struct{}, wg *sync.WaitGroup) {
	reqCtx, release, err := s.inflight.track(ctx, s.owner, req.ID)
	if err != nil {
		<-slots
		s.write(mcp.Response{ID: req.ID, Error: rpcErr(-32600, err.Error())})
		return
	}
	wg.Add(1)
	go func() {
		defer func() { release(); <-slots; wg.Done() }()
		if res, errObj := s.dispatchMethod(reqCtx, req); res != nil || errObj != nil {
			s.write(mcp.Response{ID: req.ID, Result: res, Error: errObj})
		}
	}()
}
func (s *Server) handleNotification(req mcp.Request) {
	var params struct{ RequestID json.RawMessage }
	if req.Method != "notifications/cancelled" || unmarshalMCPObject(req.Params, &params) != nil || len(params.RequestID) == 0 {
		return
	}
	s.inflight.mu.Lock()
	cancel := s.inflight.cancels[[3]string{s.owner[0], s.owner[1], requestKey(params.RequestID)}]
	s.inflight.mu.Unlock()
	if cancel != nil {
		//gofastr:allow(recovercallback) the table holds only cancel funcs inflightTable.track made with context.WithCancelCause; they do not panic and no host code is stored there
		cancel(errClientCancelled)
	}
}

func rpcErr(code int, msg string) *mcp.RPCError { return &mcp.RPCError{Code: code, Message: msg} }
func textRes(text string) map[string]any {
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}
}
func unmarshalMCPObject(data []byte, dst any) error {
	if err := handler.CheckObjectKeys(data, handler.FoldJSONKey); err != nil {
		return err
	}
	//gofastr:allow(GOFASTR1407) CheckObjectKeys above refused duplicate and case-folded keys at every depth; the plain decode keeps MCP's unknown-field tolerance
	return json.Unmarshal(data, dst)
}
func (s *Server) decodeRequest(line []byte) (mcp.Request, bool, bool) {
	if len(line) == 0 {
		return mcp.Request{}, false, false
	}
	var req mcp.Request
	notification, refusal := mcp.DecodeRequest(line, &req)
	if refusal == nil && s.httpHeader != nil {
		if refusal = mcp.HTTPHeaderRefusal(s.httpHeader, req, notification); refusal == nil && !notification {
			refusal = perRequestRevisionRefusal(s.httpHeader, req.ID)
		}
	}
	if refusal != nil {
		s.envelopeRefused.Store(true)
		s.write(*refusal)
		return mcp.Request{}, false, false
	}
	if !notification {
		if refusal := mcp.EnvelopeRefusal(req); refusal != nil {
			s.write(*refusal)
			return mcp.Request{}, false, false
		}
	}
	return req, notification, true
}
func perRequestRevisionRefusal(h http.Header, id any) *mcp.Response {
	values := h.Values(mcp.ProtocolVersionHeader)
	if len(values) != 1 {
		return nil
	}
	v := strings.TrimSpace(values[0])
	if !slices.Contains(mcp.SupportedProtocolVersions(), v) || slices.Contains(mcp.HandshakeProtocolVersions(), v) {
		return nil
	}
	return &mcp.Response{JSONRPC: "2.0", ID: id, Error: &mcp.RPCError{
		Code: mcp.ErrUnsupportedProtocolVersion, Message: "Unsupported protocol version: the harness negotiates its revision with initialize",
		Data: map[string]any{"supported": mcp.HandshakeProtocolVersions(), "requested": v},
	}}
}
func (s *Server) write(resp mcp.Response) {
	resp.JSONRPC = "2.0"
	line := mcp.MarshalJSONRPCLine(resp, resp.ID, "internal error: the result could not be encoded")
	s.mu.Lock()
	_, _ = s.out.Write(line)
	s.mu.Unlock()
}

func (s *Server) dispatchMethod(ctx context.Context, req mcp.Request) (any, *mcp.RPCError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": mcp.NegotiateProtocolVersion(req.Params),
			"capabilities":    map[string]any{"tools": map[string]any{}, "resources": map[string]any{}, "prompts": map[string]any{}},
			"serverInfo":      map[string]any{"name": "gofastr-harness", "version": "0.1.0"},
		}, nil
	case "tools/list":
		return map[string]any{"tools": advertisedTools}, nil
	case "tools/call":
		return s.handleToolsCall(ctx, req.Params)
	case "resources/list":
		return map[string]any{"resources": advertisedResources}, nil
	case "resources/read":
		return s.handleResourcesRead(ctx, req.Params)
	case "prompts/list":
		skills := s.Catalog.ListSkills()
		out := make([]map[string]any, 0, len(skills))
		for _, sk := range skills {
			out = append(out, map[string]any{"name": sk.Name, "description": sk.Description})
		}
		return map[string]any{"prompts": out}, nil
	case "ping":
		return map[string]any{}, nil
	default:
		return nil, rpcErr(mcp.ErrMethodNotFound, fmt.Sprintf("method %q not found", req.Method))
	}
}

func mkTool(name, desc, schema string) map[string]any {
	return map[string]any{"name": name, "description": desc, "inputSchema": json.RawMessage(schema)}
}
func sessSchema(props, req string) string {
	return `{"type":"object","properties":{"sessionId":{"type":"string"}` + props + `},"required":["sessionId"` + req + `]}`
}

var (
	advertisedTools = []map[string]any{
		mkTool("harness.list_sessions", "List active and stored harness sessions.", `{"type":"object","properties":{}}`),
		mkTool("harness.run_agent_with_shell_access", "Run the inner harness agent. The agent has access to Bash, Read, Write, WebFetch tools: allowlisting this is allowlisting LLM-mediated RCE.",
			sessSchema(`,"prompt":{"type":"string"},"wait":{"type":"string","enum":["turn","none"]}`, `,"prompt"`)),
		mkTool("harness.cancel_turn", "Cancel the in-flight turn.", sessSchema("", "")),
		mkTool("harness.answer_permission", "Answer a permission prompt.",
			sessSchema(`,"callId":{"type":"string"},"decision":{"type":"string","enum":["allow","deny"]},"scope":{"type":"string"}`, `,"callId","decision"`)),
		mkTool("harness.set_model", "Set the active model for the session.", sessSchema(`,"model":{"type":"string"}`, `,"model"`)),
		mkTool("harness.enter_plan_mode", "Enter plan mode (read-only).", sessSchema("", "")),
		mkTool("harness.exit_plan_mode", "Exit plan mode.", sessSchema(`,"approve":{"type":"boolean"}`, "")),
	}
	advertisedResources = []map[string]any{
		{"uri": "harness/v1://sessions", "name": "Sessions"}, {"uri": "harness/v1://profiles", "name": "Profiles"},
		{"uri": "harness/v1://providers", "name": "Providers"}, {"uri": "harness/v1://tools", "name": "Tools"},
		{"uri": "harness/v1://skills", "name": "Skills"},
	}
)

func (s *Server) handleToolsCall(ctx context.Context, rawParams json.RawMessage) (any, *mcp.RPCError) {
	var params struct {
		Name      string
		Arguments json.RawMessage
	}
	if err := unmarshalMCPObject(rawParams, &params); err != nil {
		return nil, rpcErr(-32602, "bad params: "+err.Error())
	}
	switch params.Name {
	case "harness.list_sessions":
		b, err := json.Marshal(s.listSessions())
		if err != nil {
			return nil, rpcErr(-32603, "internal error: the result could not be encoded")
		}
		return textRes(string(b)), nil
	case "harness.run_agent_with_shell_access":
		return s.runAgentWithShellAccess(ctx, params.Arguments)
	case "harness.cancel_turn", "harness.answer_permission", "harness.set_model", "harness.enter_plan_mode", "harness.exit_plan_mode":
		return s.dispatchCommand(ctx, params.Name, params.Arguments)
	}
	return nil, mcp.ToolNotFound(params.Name)
}

func (s *Server) dispatchCommand(ctx context.Context, name string, args json.RawMessage) (any, *mcp.RPCError) {
	var v struct {
		SessionID, CallID, Decision, Scope, Model string
		Approve                                   bool
	}
	if err := unmarshalMCPObject(args, &v); err != nil {
		return nil, rpcErr(-32602, err.Error())
	}
	sess, err := ids.ParseSession(v.SessionID)
	if err != nil {
		return nil, rpcErr(-32602, err.Error())
	}
	var cmd control.Command
	switch name {
	case "harness.cancel_turn":
		cmd = control.CancelTurn{SessionID: sess}
	case "harness.answer_permission":
		call, err := ids.ParseCall(v.CallID)
		if err != nil {
			return nil, rpcErr(-32602, err.Error())
		}
		cmd = control.AnswerPermission{SessionID: sess, CallID: call, Decision: control.Decision(v.Decision), Scope: control.PermitScope(v.Scope)}
	case "harness.set_model":
		cmd = control.SetModel{SessionID: sess, Model: v.Model}
	case "harness.enter_plan_mode":
		cmd = control.EnterPlanMode{SessionID: sess}
	case "harness.exit_plan_mode":
		cmd = control.ExitPlanMode{SessionID: sess, Approve: v.Approve}
	}
	if err := s.authorize(cmd.CommandKind(), sess); err != nil {
		return nil, rpcErr(-32600, err.Error())
	}
	if err := s.Mux.Dispatch(ctx, s.newClient(), cmd); err != nil {
		return nil, rpcErr(-32603, err.Error())
	}
	return textRes("ok"), nil
}

func (s *Server) newClient() *mcpClient {
	return &mcpClient{ids.NewClientID(), s.principal, s.IdentityClass}
}
func (s *Server) authorize(verb string, sess ids.SessionID) error {
	if s.Claims == nil {
		return nil
	}
	return s.Claims.Authorize(verb, sess)
}
func (s *Server) listSessions() []resources.SessionInfo {
	if s.Claims == nil {
		return s.Catalog.ListSessions()
	}
	return resources.SessionsAllowed(s.Catalog.ListSessions(), *s.Claims)
}

func (s *Server) runAgentWithShellAccess(ctx context.Context, args json.RawMessage) (any, *mcp.RPCError) {
	var inArgs struct{ SessionID, Prompt, Wait string }
	if err := unmarshalMCPObject(args, &inArgs); err != nil {
		return nil, rpcErr(-32602, err.Error())
	}
	sess, err := ids.ParseSession(inArgs.SessionID)
	if err != nil {
		return nil, rpcErr(-32602, err.Error())
	}
	if err := s.authorize("SendInput", sess); err != nil {
		return nil, rpcErr(-32600, err.Error())
	}
	eng := s.Mux.EngineFor(sess)
	if eng == nil {
		return nil, rpcErr(-32602, "unknown session "+inArgs.SessionID)
	}
	cli := s.newClient()
	if err := s.Mux.Attach(sess, cli); err != nil {
		return nil, rpcErr(-32603, err.Error())
	}
	defer s.Mux.Detach(sess, cli.ID())
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	sub := eng.Bus.Subscribe(subCtx)
	if err := s.Mux.Dispatch(ctx, cli, control.SendInput{SessionID: sess, Content: engine.SimpleInput(inArgs.Prompt)}); err != nil {
		return nil, rpcErr(-32603, err.Error())
	}
	if inArgs.Wait != "turn" {
		return textRes("Dispatched (wait=none). Subscribe to harness/v1://session/" + inArgs.SessionID + "/events for the stream."), nil
	}
	turn, err := awaitTurn(ctx, cli.ID(), sub)
	if err != nil {
		if ctx.Err() != nil {
			if cause := context.Cause(ctx); errors.Is(cause, errClientCancelled) || errors.Is(cause, errTokenRevoked) {
				_ = s.Mux.Dispatch(context.WithoutCancel(ctx), cli, control.CancelTurn{SessionID: sess})
			}
			return nil, nil
		}
		return nil, rpcErr(-32603, err.Error())
	}
	res := textRes(turn.text.String())
	res["_meta"] = map[string]any{"cost": turn.cost, "turns": 1, "toolCalls": turn.toolCalls}
	return res, nil
}

type turnSummary struct {
	text      strings.Builder
	cost      float64
	toolCalls []string
	lastError string
}

func awaitTurn(ctx context.Context, originator ids.ClientID, sub <-chan control.EventEnvelope) (*turnSummary, error) {
	turn, deadline := &turnSummary{}, time.After(5*time.Minute)
	for {
		select {
		case <-deadline:
			return nil, errors.New("turn timed out after 5 minutes")
		case <-ctx.Done():
			return nil, ctx.Err()
		case env, ok := <-sub:
			if !ok {
				return nil, errors.New("the session closed before the turn ended")
			}
			if env.Originator != originator {
				continue
			}
			ev, _ := control.DecodeEvent(env)
			if done, err := turn.apply(ev); done {
				return turn, err
			}
		}
	}
}
func (t *turnSummary) apply(ev control.Event) (bool, error) {
	switch v := ev.(type) {
	case control.TextDelta:
		t.text.WriteString(v.Text)
	case control.ToolCallStarted:
		t.toolCalls = append(t.toolCalls, v.Tool)
	case control.CostIncremented:
		t.cost += v.USD
	case control.Error:
		t.lastError = v.Message
	case control.TurnEnded:
		if !v.Failed() {
			return true, nil
		}
		if t.lastError != "" {
			return true, errors.New("turn ended: " + v.Reason + "; last error: " + t.lastError)
		}
		return true, errors.New("turn ended: " + v.Reason)
	}
	return false, nil
}

func resourceJSON(uri string, body any) (any, *mcp.RPCError) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, rpcErr(-32603, "internal error: the result could not be encoded")
	}
	return map[string]any{"contents": []map[string]any{{"uri": uri, "mimeType": "application/json", "text": string(b)}}}, nil
}
func (s *Server) handleResourcesRead(ctx context.Context, rawParams json.RawMessage) (any, *mcp.RPCError) {
	var params struct{ URI string }
	if err := unmarshalMCPObject(rawParams, &params); err != nil {
		return nil, rpcErr(-32602, err.Error())
	}
	if sess, since, ok, err := parseEventsURI(params.URI); ok {
		if err == nil {
			err = s.authorize("", sess)
		}
		if err != nil {
			return nil, rpcErr(-32602, err.Error())
		}
		eng := s.Mux.EngineFor(sess)
		if eng == nil {
			return nil, rpcErr(-32602, "unknown session: "+string(sess))
		}
		events := eng.Bus.Backlog(ctx, since, maxEventsPerRead)
		if events == nil {
			events = []control.EventEnvelope{}
		}
		return resourceJSON(params.URI, events)
	}
	switch params.URI {
	case "harness/v1://sessions":
		return resourceJSON(params.URI, s.listSessions())
	case "harness/v1://profiles":
		return resourceJSON(params.URI, s.Catalog.ListProfiles())
	case "harness/v1://providers":
		return resourceJSON(params.URI, s.Catalog.ListProviders(context.Background()))
	case "harness/v1://tools":
		return resourceJSON(params.URI, s.Catalog.ListTools())
	case "harness/v1://skills":
		return resourceJSON(params.URI, s.Catalog.ListSkills())
	}
	return nil, rpcErr(-32602, "unknown URI: "+params.URI)
}
func parseEventsURI(uri string) (ids.SessionID, uint64, bool, error) {
	rest, ok := strings.CutPrefix(uri, "harness/v1://session/")
	path, query, _ := strings.Cut(rest, "?")
	idPart, ok2 := strings.CutSuffix(path, "/events")
	if !ok || !ok2 {
		return "", 0, false, nil
	}
	sess, err := ids.ParseSession(idPart)
	if err != nil {
		return "", 0, true, fmt.Errorf("invalid session id in %s", uri)
	}
	if query == "" {
		return sess, 0, true, nil
	}
	vals, err := url.ParseQuery(query)
	if err != nil || len(vals) != 1 || len(vals["since"]) != 1 {
		return "", 0, true, errors.New("events URI takes one since=<id> parameter")
	}
	since, resume, err := control.ParseEventID(vals["since"][0])
	if err != nil || !resume {
		return "", 0, true, errors.New("since must be an event id")
	}
	return sess, since, true, nil
}

type mcpClient struct {
	id        ids.ClientID
	principal ids.Principal
	class     control.IdentityClass
}

func (c *mcpClient) ID() ids.ClientID                                     { return c.id }
func (c *mcpClient) Principal() ids.Principal                             { return c.principal }
func (c *mcpClient) IdentityClass() control.IdentityClass                 { return c.class }
func (*mcpClient) Subscribe(context.Context) <-chan control.EventEnvelope { return closedEvents }
func (*mcpClient) Send(context.Context, control.Command) error            { return nil }
func (*mcpClient) Close() error                                           { return nil }
