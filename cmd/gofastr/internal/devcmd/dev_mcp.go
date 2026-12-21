package devcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

const (
	bridgeListTimeout = 5 * time.Second
	bridgeCallTimeout = 2 * time.Minute
	bridgeMaxAnswer   = 16 << 20
	bridgeMaxPages    = 50
	bridgeListTries   = 5
)

// Seams: how often the bridge looks at the record, and how long a call waits for a build to settle.
var (
	bridgePoll = 250 * time.Millisecond
	bridgeWait = 30 * time.Second
	// bridgeStart is how long dev_status waits for a gofastr dev that was only just launched.
	bridgeStart = 3 * time.Second
)

const bridgeInstructions = "The running GoFastr app of this project, through its gofastr dev loop. " +
	"This connection outlives the app: it works while the app builds, fails to build, crashes or restarts, and before gofastr dev starts. " +
	"After you save an edit, call dev_status with after_build set to the last build number you saw: it waits for the rebuild and returns the compiler error if it failed. " +
	"When a request answers 500 or the app is down, call dev_output for the panic and its stack. " +
	"The other tools are the app's own and need it running."

// IsMCP reports whether dev's arguments ask for the bridge, whose stdout is the MCP stream.
func IsMCP(args []string) bool { return len(args) > 0 && args[0] == "mcp" }

func runDevMCP(args []string) {
	if cli.HasHelpFlag(args) {
		printDevUsage()
		return
	}
	dir := "."
	if _, err := cli.ParseFlags(args, map[string]*string{"--dir": &dir}, nil); err != nil {
		cli.Fail("%v", err)
		cli.OsExit(2)
		return
	}
	abs, err := filepath.Abs(dir)
	if err == nil {
		err = checkDevDir(abs)
	}
	if err != nil {
		cli.Fail("%v", err)
		cli.OsExit(1)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), ShutdownSignals...)
	defer stop()
	bridge, err := newDevBridge(devstate.Dir(abs), cli.ProtocolStdout())
	if err == nil {
		err = bridge.serve(ctx, os.Stdin)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		cli.Fail("gofastr dev mcp: %v", err)
		cli.OsExit(1)
	}
}

// devBridge is the stdio MCP server of `gofastr dev mcp`: the record's tools, answered from disk, and the tools of
// the app that is up, forwarded to its /mcp.
type devBridge struct {
	dir    string
	srv    *mcp.Server
	out    *lockedWriter
	client *http.Client

	ready chan struct{}

	seen  appKey
	tries int
	tools map[string]appTool
}

// appKey is one app process of one loop.
type appKey struct {
	loop, app, build int
}

type appTool struct {
	Name         string           `json:"name"`
	Description  string           `json:"description"`
	InputSchema  map[string]any   `json:"inputSchema"`
	OutputSchema map[string]any   `json:"outputSchema"`
	Annotations  *mcp.Annotations `json:"annotations"`
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func newDevBridge(dir string, out io.Writer) (*devBridge, error) {
	b := &devBridge{
		dir: dir, srv: mcp.NewServer(), out: &lockedWriter{w: out}, ready: make(chan struct{}), tools: map[string]appTool{},
		// The app is on this machine; a proxy from the environment must not see its traffic.
		client: &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}},
	}
	b.srv.SetServerName("gofastr dev")
	b.srv.SetInstructions(bridgeInstructions)
	for _, t := range devstate.Tools(dir) {
		schema, handler := t.Schema, t.Handler
		if t.Name == devstate.StatusTool {
			schema = map[string]any{"type": "object", "properties": map[string]any{
				"after_build": map[string]any{"type": "integer", "minimum": 0, "description": "Wait up to 30 seconds for a build newer than this number to finish, then report it. Pass the last build number you saw, after you save."},
			}}
			handler = b.status
		}
		if err := b.srv.RegisterTool(t.Name, t.Description, schema, handler, mcp.WithAnnotations(mcp.Annotations{
			ReadOnlyHint: mcp.Bool(true), DestructiveHint: mcp.Bool(false), IdempotentHint: mcp.Bool(true), OpenWorldHint: mcp.Bool(false),
		})); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func (b *devBridge) serve(ctx context.Context, in io.Reader) error {
	ctx, cancel := context.WithCancel(ctx)
	var follow sync.WaitGroup
	defer follow.Wait()
	defer cancel()
	b.refresh(ctx)
	follow.Go(func() { b.follow(ctx) })
	return b.srv.ServeStdio(ctx, &handshakeReader{r: in, ready: b.ready}, b.out)
}

// handshakeReader closes ready once the client has said it is initialized, before which a server may not notify it.
type handshakeReader struct {
	r     io.Reader
	tail  []byte
	ready chan struct{}
	done  bool
}

func (h *handshakeReader) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	if h.done {
		return n, err
	}
	const want = "notifications/initialized"
	h.tail = append(h.tail, p[:n]...)
	if bytes.Contains(h.tail, []byte(want)) {
		h.done, h.tail = true, nil
		close(h.ready)
	} else if keep := len(want); len(h.tail) > keep {
		h.tail = append([]byte(nil), h.tail[len(h.tail)-keep:]...)
	}
	return n, err
}

func (b *devBridge) follow(ctx context.Context) {
	tick := time.NewTicker(bridgePoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if b.refresh(ctx) {
				b.notifyToolsChanged(ctx)
			}
		}
	}
}

func (b *devBridge) notifyToolsChanged(ctx context.Context) {
	select {
	case <-b.ready:
		_, _ = b.out.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}` + "\n"))
	case <-ctx.Done():
	}
}

// refresh has one caller at a time, serve and then follow, so its fields need no lock. It takes over the tool list of an app process it has not seen, and reports whether the list changed.
func (b *devBridge) refresh(ctx context.Context) bool {
	s, err := devstate.Read(b.dir)
	if err != nil || s.Phase != devstate.Running {
		return false
	}
	key := appKey{s.PID, s.AppPID, s.Build}
	if b.seen == key || !devstate.Listening(s.Addr) {
		return false
	}
	tools, err := b.listAppTools(ctx, s.Addr)
	if err != nil {
		// An app with its own /mcp off never answers; stop asking until the next process.
		if b.tries++; b.tries < bridgeListTries || ctx.Err() != nil {
			return false
		}
	}
	b.seen, b.tries = key, 0
	return b.replaceTools(tools)
}

func (b *devBridge) replaceTools(tools []appTool) bool {
	changed := false
	next := map[string]appTool{}
	for _, t := range tools {
		if t.Name == devstate.StatusTool || t.Name == devstate.OutputTool {
			continue
		}
		next[t.Name] = t
	}
	for name, old := range b.tools {
		if now, ok := next[name]; !ok || !reflect.DeepEqual(now, old) {
			b.srv.UnregisterTool(name)
			delete(b.tools, name)
			changed = true
		}
	}
	for name, t := range next {
		if _, ok := b.tools[name]; ok {
			continue
		}
		if err := b.register(t); err != nil {
			cli.Warn("gofastr dev mcp: tool %q left out: %v", name, err)
			continue
		}
		b.tools[name] = t
		changed = true
	}
	return changed
}

func (b *devBridge) register(t appTool) error {
	opts := []mcp.ToolOption{mcp.WithLaxArgs()}
	if t.OutputSchema != nil {
		opts = append(opts, mcp.WithOutputSchema(t.OutputSchema))
	}
	if t.Annotations != nil {
		opts = append(opts, mcp.WithAnnotations(*t.Annotations))
	}
	return b.srv.RegisterTool(t.Name, t.Description, t.InputSchema, b.forward(t.Name), opts...)
}

// settled waits while a build or a boot is in progress, for a build newer than after, and returns the state it ended on.
func (b *devBridge) settled(ctx context.Context, after int) (s devstate.State, known, ok bool) {
	deadline := time.Now().Add(bridgeWait)
	for {
		s, err := devstate.Read(b.dir)
		if err != nil || s.Phase == devstate.Stopped {
			return s, err == nil, false
		}
		moving := s.Phase == devstate.Building || (s.Phase == devstate.Running && !devstate.Listening(s.Addr))
		if s.Build > after && !moving {
			return s, true, s.Phase == devstate.Running
		}
		if time.Now().After(deadline) {
			return s, true, false
		}
		select {
		case <-ctx.Done():
			return s, true, false
		case <-time.After(bridgePoll):
		}
	}
}

func (b *devBridge) awaitLoop(ctx context.Context) {
	for deadline := time.Now().Add(bridgeStart); time.Now().Before(deadline); {
		if s, err := devstate.Read(b.dir); err == nil && s.Phase != devstate.Stopped {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(bridgePoll):
		}
	}
}

func (b *devBridge) status(ctx context.Context, params map[string]any) (any, error) {
	after := float64(-1)
	if err := devstate.Arg(params, "after_build", &after); err != nil {
		return nil, err
	}
	if after < 0 {
		return devstate.Status(b.dir), nil
	}
	b.awaitLoop(ctx)
	s, known, _ := b.settled(ctx, int(after))
	out := devstate.Status(b.dir)
	if known && s.Phase != devstate.Stopped && s.Build <= int(after) {
		out["note"] = fmt.Sprintf("No build newer than %d started. The save may have changed no watched file.", int(after))
	}
	return out, nil
}

func (b *devBridge) forward(name string) mcp.ToolHandler {
	return func(ctx context.Context, params map[string]any) (any, error) {
		s, _, ok := b.settled(ctx, 0)
		if !ok {
			return b.appDown(name)
		}
		if params == nil {
			params = map[string]any{}
		}
		ctx, cancel := context.WithTimeout(ctx, bridgeCallTimeout)
		defer cancel()
		var result appToolResult
		err := b.ask(ctx, s.Addr, "tools/call", map[string]any{"name": name, "arguments": params}, &result)
		if err == nil {
			return result.toolResult(), nil
		}
		var refused *mcp.RPCError
		if errors.As(err, &refused) {
			return nil, refused
		}
		// Never sent again: the call may have run before the connection broke.
		return toolError(fmt.Sprintf("%s got no answer from the app, and may or may not have run: %v. Call dev_status and dev_output to see why.", name, err)), nil
	}
}

func (b *devBridge) appDown(name string) (any, error) {
	status, err := json.MarshalIndent(devstate.Status(b.dir), "", "  ")
	if err != nil {
		return nil, err
	}
	return toolError(fmt.Sprintf("%s did not run: it needs the app, which is not up.\n%s", name, status)), nil
}

func toolError(text string) mcp.ToolResult {
	return mcp.ToolResult{IsError: true, Content: []mcp.Content{mcp.TextContent(text)}}
}

type appToolResult struct {
	Content []struct {
		mcp.Content
		Meta map[string]any `json:"_meta"`
	} `json:"content"`
	Structured any  `json:"structuredContent"`
	IsError    bool `json:"isError"`
}

func (r appToolResult) toolResult() mcp.ToolResult {
	out := mcp.ToolResult{Structured: r.Structured, IsError: r.IsError}
	for _, c := range r.Content {
		c.Content.Meta = c.Meta
		out.Content = append(out.Content, c.Content)
	}
	return out
}

func (b *devBridge) listAppTools(ctx context.Context, addr string) ([]appTool, error) {
	ctx, cancel := context.WithTimeout(ctx, bridgeListTimeout)
	defer cancel()
	var all []appTool
	cursor := ""
	for range bridgeMaxPages {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var page struct {
			Tools      []appTool `json:"tools"`
			NextCursor string    `json:"nextCursor"`
		}
		if err := b.ask(ctx, addr, "tools/list", params, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Tools...)
		if cursor = page.NextCursor; cursor == "" {
			return all, nil
		}
	}
	return nil, fmt.Errorf("tools/list went on past %d pages", bridgeMaxPages)
}

func (b *devBridge) ask(ctx context.Context, addr, method string, params, result any) error {
	// The record is a file in the checkout, so its address must not send a call off this machine.
	if !netguard.IsLoopbackAuthority(devstate.LocalAddr(addr)) {
		return fmt.Errorf("the app listens on %s; only an app on a loopback address is reachable here", addr)
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, devstate.URL(addr)+"/mcp", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, bridgeMaxAnswer+1))
	if err != nil {
		return err
	}
	if len(data) > bridgeMaxAnswer {
		return fmt.Errorf("the answer is over %d bytes", bridgeMaxAnswer)
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *mcp.RPCError   `json:"error"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&envelope); err != nil || (envelope.Result == nil && envelope.Error == nil) {
		return fmt.Errorf("/mcp answered %s, not an MCP result", resp.Status)
	}
	if envelope.Error != nil {
		return envelope.Error
	}
	dec = json.NewDecoder(bytes.NewReader(envelope.Result))
	dec.UseNumber()
	return dec.Decode(result)
}
