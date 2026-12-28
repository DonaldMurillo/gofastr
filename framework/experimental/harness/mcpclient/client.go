// Package mcpclient spawns stdio MCP servers and adapts their tools as a tool.ToolSource.
package mcpclient

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// Client speaks MCP (newline-delimited JSON-RPC 2.0) over stdio to a child process; safe for concurrent use.
type Client struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	mu      sync.Mutex
	nextID  atomic.Uint64
	pending map[uint64]chan response
	closed  atomic.Bool
}

// SpawnConfig adds child environment beyond the allowlist: Env entries ("KEY=VALUE") win on a name collision, InheritEnv names host vars to copy.
type SpawnConfig struct{ Env, InheritEnv []string }
type ToolDescriptor struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

// SHA256MismatchError reports a server binary whose hash is not the configured one.
type SHA256MismatchError struct{ Path, Expected, Actual string }

func (e *SHA256MismatchError) Error() string {
	return fmt.Sprintf("mcpclient: sha256 mismatch on %s: expected %s, got %s", e.Path, e.Expected, e.Actual)
}

// ErrClosed is returned by Call after Close.
var ErrClosed = errors.New("mcpclient: closed")

// Spawn starts the server with an allowlisted environment, refuses a binary whose hash differs from a non-empty expectedSHA256, and runs the initialize handshake.
func Spawn(ctx context.Context, cmd string, args []string, expectedSHA256 string) (*Client, error) {
	return SpawnWithConfig(ctx, cmd, args, expectedSHA256, SpawnConfig{})
}
func SpawnWithConfig(ctx context.Context, cmd string, args []string, expectedSHA256 string, cfg SpawnConfig) (*Client, error) {
	if expectedSHA256 != "" {
		got, err := sha256OfBinary(cmd)
		if err != nil {
			return nil, fmt.Errorf("mcpclient: hash %s: %w", cmd, err)
		}
		if got != expectedSHA256 {
			return nil, &SHA256MismatchError{cmd, expectedSHA256, got}
		}
	}
	c := exec.CommandContext(ctx, cmd, args...)
	c.Env, c.WaitDelay = buildChildEnv(cfg), 5*time.Second
	stdin, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.Start(); err != nil {
		return nil, err
	}
	cl := &Client{cmd: c, stdin: stdin, stdout: stdout, pending: map[uint64]chan response{}}
	go cl.readLoop()
	if err := cl.initialize(ctx); err != nil {
		_ = cl.Close()
		return nil, err
	}
	return cl, nil
}
func buildChildEnv(cfg SpawnConfig) []string {
	want := []string{"LANG", "LC_ALL", "LC_CTYPE", "PATH", "HOME", "TMPDIR", "USER", "LOGNAME"}
	if runtime.GOOS == "windows" {
		want = []string{"LANG", "LC_ALL", "PATH", "SYSTEMROOT", "COMSPEC", "PATHEXT", "TEMP", "TMP", "USERPROFILE"}
	}
	env, seen := make([]string, 0, len(cfg.Env)+len(want)+len(cfg.InheritEnv)), map[string]bool{}
	for _, kv := range cfg.Env {
		if name, _, ok := strings.Cut(kv, "="); ok && name != "" && !seen[name] {
			seen[name], env = true, append(env, kv)
		}
	}
	for _, name := range append(want, cfg.InheritEnv...) {
		if v, ok := os.LookupEnv(name); !seen[name] && ok {
			seen[name], env = true, append(env, name+"="+v)
		}
	}
	return env
}
func (c *Client) initialize(ctx context.Context) error {
	if _, err := c.Call(ctx, "initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "gofastr-harness", "version": "0.1.0"}}); err != nil {
		return fmt.Errorf("mcpclient: initialize: %w", err)
	}
	return c.Notify(ctx, "notifications/initialized", nil)
}
func (c *Client) ListTools(ctx context.Context) ([]ToolDescriptor, error) {
	resp, err := c.Call(ctx, "tools/list", nil)
	if err != nil {
		return nil, err
	}
	var parsed struct{ Tools []ToolDescriptor }
	//gofastr:allow(GOFASTR1407) readLoop's CheckObjectKeys walk refused duplicate and case-folded keys at every depth of the line this result came in
	if err := json.Unmarshal(resp, &parsed); err != nil {
		return nil, err
	}
	return parsed.Tools, nil
}

// CallTool sends tools/call for name with args and returns the raw result.
func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	return c.Call(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
}
func (c *Client) Notify(_ context.Context, method string, params any) error {
	return c.writeMsg(request{JSONRPC: "2.0", Method: method, Params: params})
}

type request struct {
	JSONRPC string `json:"jsonrpc"`
	ID      uint64 `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      uint64          `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Call sends a JSON-RPC request and waits for its response, ctx, or a scanner error that stops the read loop while the call is pending.
func (c *Client) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if c.closed.Load() {
		return nil, ErrClosed
	}
	id, respCh := c.nextID.Add(1), make(chan response, 1)
	c.mu.Lock()
	c.pending[id] = respCh
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.pending, id); c.mu.Unlock() }()
	if err := c.writeMsg(request{JSONRPC: "2.0", ID: id, Method: method, Params: params}); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-respCh:
		if r.Error != nil {
			return nil, fmt.Errorf("mcpclient: %s: %s", method, r.Error.Message)
		}
		return r.Result, nil
	}
}
func (c *Client) writeMsg(req request) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.stdin.Write(append(body, '\n'))
	return err
}
func (c *Client) failPending(err error) {
	c.mu.Lock()
	for id, ch := range c.pending {
		select {
		case ch <- response{ID: id, Error: &rpcError{Message: "read: " + err.Error()}}:
		default:
		}
	}
	c.mu.Unlock()
}
func (c *Client) readLoop() {
	scanner := bufio.NewScanner(c.stdout)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	defer func() {
		if err := scanner.Err(); err != nil {
			c.failPending(err)
		}
	}()
	for scanner.Scan() {
		var r response
		line := scanner.Bytes()
		if handler.CheckObjectKeys(line, handler.FoldJSONKey) != nil {
			continue
		}
		//gofastr:allow(GOFASTR1407) the CheckObjectKeys walk above already refused duplicate and case-folded keys at every depth; this Unmarshal only decodes a vetted line
		if json.Unmarshal(line, &r) != nil || r.ID == 0 {
			continue
		}
		c.mu.Lock()
		ch := c.pending[r.ID]
		c.mu.Unlock()
		if ch != nil {
			select {
			case ch <- r:
			default:
			}
		}
	}
}

// Close kills the child process and waits for it; later calls return nil.
func (c *Client) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil
	}
	_ = c.stdin.Close()
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	return c.cmd.Wait()
}
func sha256OfBinary(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Source is a tool.ToolSource exposing a server's tools as "<name>.<tool>".
type Source struct {
	client          *Client
	name, discovery string
	tools           []ToolDescriptor
}

// NewSource returns a Source for the server c under name; discovery ("eager" or "lazy") is recorded but not yet acted on.
func NewSource(name, discovery string, c *Client) *Source {
	return &Source{client: c, name: name, discovery: discovery}
}

// Name returns "mcp:" plus the server name.
func (s *Source) Name() string { return "mcp:" + s.name }
func (s *Source) Tools(ctx context.Context) ([]tool.Tool, error) {
	descs, err := s.client.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	s.tools = descs
	out := make([]tool.Tool, 0, len(descs))
	for _, d := range descs {
		name := d.Name
		if !strings.HasPrefix(name, s.name+".") {
			name = s.name + "." + name
		}
		out = append(out, &mcpTool{s, name, d.Description, d.InputSchema})
	}
	return out, nil
}

type mcpTool struct {
	source            *Source
	name, description string
	schema            json.RawMessage
}

func (t *mcpTool) Name() string        { return t.name }
func (t *mcpTool) Description() string { return t.description }
func (t *mcpTool) InputSchema() []byte { return t.schema }
func (*mcpTool) Mutating() bool        { return true }
func mcpErrResult(msg string) *tool.ToolResult {
	return &tool.ToolResult{IsError: true, Content: []control.ContentBlock{{Type: "text", Text: msg}}}
}
func (t *mcpTool) Run(ctx context.Context, call tool.ToolCall, _ tool.EventSink) (*tool.ToolResult, error) {
	result, err := t.source.client.CallTool(ctx, strings.TrimPrefix(call.Name, t.source.name+"."), call.Input)
	if err != nil {
		return mcpErrResult(err.Error()), nil
	}
	var parsed struct {
		Content []control.ContentBlock
		IsError bool
	}
	//gofastr:allow(GOFASTR1407) readLoop's CheckObjectKeys walk refused duplicate and case-folded keys at every depth of the line this result came in
	if err := json.Unmarshal(result, &parsed); err != nil {
		return mcpErrResult(fmt.Sprintf("mcp result parse error: %v", err)), nil
	}
	return &tool.ToolResult{IsError: parsed.IsError, Content: parsed.Content}, nil
}
