package mcpclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

func spawnStub(t *testing.T, timeout time.Duration, cfg SpawnConfig, args ...string) (context.Context, *Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	t.Cleanup(cancel)
	c, err := SpawnWithConfig(ctx, writeMCPStub(t), args, "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return ctx, c
}

func assertBoundedClose(t *testing.T, c *Client) {
	t.Helper()
	closed := make(chan error, 1)
	go func() { closed <- c.Close() }()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Error("SECURITY: Close() did not return promptly")
	}
}

func readDump(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read env dump %s: %v", p, err)
	}
	return string(data)
}

func TestSpawnAndListTools(t *testing.T) {
	ctx, c := spawnStub(t, 5*time.Second, SpawnConfig{})
	if tools, err := c.ListTools(ctx); err != nil || len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("ListTools = (%+v, %v)", tools, err)
	}
}

func TestCallTool(t *testing.T) {
	ctx, c := spawnStub(t, 5*time.Second, SpawnConfig{})
	if out, err := c.CallTool(ctx, "echo", json.RawMessage(`{}`)); err != nil || !strings.Contains(string(out), "hello from stub") {
		t.Fatalf("CallTool = (%s, %v)", out, err)
	}
}

func TestSHA256Mismatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Spawn(ctx, writeMCPStub(t), nil, strings.Repeat("0", 64)); func() bool { _, ok := err.(*SHA256MismatchError); return !ok }() {
		t.Fatalf("err = %T (%v), want *SHA256MismatchError", err, err)
	}
}

func TestSourceWraps(t *testing.T) {
	ctx, c := spawnStub(t, 5*time.Second, SpawnConfig{})
	if tools, err := NewSource("stub", "eager", c).Tools(ctx); err != nil || len(tools) != 1 || tools[0].Name() != "stub.echo" {
		t.Fatalf("Tools = (%v, %v)", tools, err)
	}
}

func TestSpawn_ScrubsInheritedEnv(t *testing.T) {
	t.Setenv("MCPCLIENT_CANARY_SECRET", "super-secret-value")
	dump := filepath.Join(t.TempDir(), "env.txt")
	spawnStub(t, 5*time.Second, SpawnConfig{}, "env", dump)
	if got := readDump(t, dump); strings.Contains(got, "MCPCLIENT_CANARY_SECRET") || !strings.Contains(got, "PATH=") {
		t.Errorf("unexpected child env:\n%s", got)
	}
}

func TestSpawnWithConfig_AllowlistAndExtras(t *testing.T) {
	t.Setenv("MCPCLIENT_CANARY_SECRET", "super-secret-value")
	t.Setenv("MCPCLIENT_INHERITED_HOST", "hostval")
	t.Setenv("MCPCLIENT_NOT_INHERITED", "should-vanish")
	dump := filepath.Join(t.TempDir(), "env.txt")
	spawnStub(t, 5*time.Second, SpawnConfig{Env: []string{"MCPCLIENT_TEST_EXTRA=present"}, InheritEnv: []string{"MCPCLIENT_INHERITED_HOST"}}, "env", dump)
	got := readDump(t, dump)
	for _, want := range []string{"MCPCLIENT_TEST_EXTRA=present", "MCPCLIENT_INHERITED_HOST=hostval", "PATH="} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	for _, banned := range []string{"MCPCLIENT_CANARY_SECRET", "MCPCLIENT_NOT_INHERITED"} {
		if strings.Contains(got, banned) {
			t.Errorf("leaked %q in:\n%s", banned, got)
		}
	}
}

func TestExplicitEnvWinsOverAllowlist(t *testing.T) {
	t.Setenv("HOME", "/host-home")
	dump := filepath.Join(t.TempDir(), "env.txt")
	spawnStub(t, 10*time.Second, SpawnConfig{Env: []string{"HOME=/explicit-home"}}, "env", dump)
	if got := readDump(t, dump); !strings.Contains(got, "HOME=/explicit-home") || strings.Contains(got, "/host-home") {
		t.Fatalf("explicit HOME did not win:\n%s", got)
	}
}

func TestResponseRedRefusesAmbiguousEnvelope(t *testing.T) {
	for _, leg := range []struct{ name, mode string }{{"exact duplicate id keys", "dup"}, {"case-folded ID/id keys", "fold"}} {
		t.Run(leg.name, func(t *testing.T) {
			ctx, c := spawnStub(t, 8*time.Second, SpawnConfig{}, leg.mode)
			callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			res, err := c.Call(callCtx, "tools/call", map[string]any{"name": "echo", "arguments": nil})
			cancel()
			if err == nil {
				t.Errorf("SECURITY: Call resolved ambiguous envelope (res=%.80s)", res)
			}
			assertBoundedClose(t, c)
		})
	}
	ctx, c := spawnStub(t, 8*time.Second, SpawnConfig{})
	if res, err := c.Call(ctx, "tools/call", map[string]any{"name": "echo", "arguments": nil}); err != nil || !strings.Contains(string(res), "hello from stub") {
		t.Fatalf("clean response failed: (%s, %v)", res, err)
	}
}

func TestNestedAmbiguityNeverResolvesAResult(t *testing.T) {
	ctx, c := spawnStub(t, 8*time.Second, SpawnConfig{}, "deep")
	lCtx, cancelL := context.WithTimeout(ctx, 2*time.Second)
	defer cancelL()
	if tools, err := c.ListTools(lCtx); err == nil {
		t.Errorf("ListTools resolved duplicate keys: %+v", tools)
	}
	cCtx, cancelC := context.WithTimeout(ctx, 2*time.Second)
	defer cancelC()
	if res, err := c.CallTool(cCtx, "echo", nil); err == nil {
		t.Errorf("CallTool resolved case-folded keys: %s", res)
	}
}

func TestReadLoopRedDupResponseWedge(t *testing.T) {
	ctx, c := spawnStub(t, 8*time.Second, SpawnConfig{}, "flood")
	for i := 1; i <= 10; i++ {
		callCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := c.Call(callCtx, "tools/call", map[string]any{"name": "echo", "arguments": nil})
		cancel()
		if err != nil {
			t.Errorf("SECURITY: read loop parked on round %d: %v", i, err)
			break
		}
	}
	assertBoundedClose(t, c)
}

func TestUnreadableLineFailsPendingCalls(t *testing.T) {
	ctx, c := spawnStub(t, 20*time.Second, SpawnConfig{}, "huge")
	if _, err := c.CallTool(ctx, "x", nil); err == nil || !strings.Contains(err.Error(), "read:") {
		t.Fatalf("Call err = %v, want read loop error", err)
	}
}

func TestMCPToolsAreMutating(t *testing.T) {
	if !(&mcpTool{}).Mutating() {
		t.Fatal("MCP tool must report Mutating true")
	}
}

func pipeClient(t *testing.T, answer func(method string, params json.RawMessage) string) (*Client, io.Closer) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &Client{stdin: inW, stdout: outR, pending: map[uint64]chan response{}}
	go c.readLoop()
	go func() {
		defer outW.Close()
		for sc := bufio.NewScanner(inR); sc.Scan(); {
			var req struct {
				ID     uint64
				Method string
				Params json.RawMessage
			}
			if json.Unmarshal(sc.Bytes(), &req) != nil || req.ID == 0 {
				continue
			}
			if body := answer(req.Method, req.Params); body != "" {
				fmt.Fprintf(outW, "{\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n{\"jsonrpc\":\"2.0\",\"id\":%d,%s}\n", req.ID, body)
			}
		}
	}()
	t.Cleanup(func() { _ = inW.Close() })
	return c, inW
}

func TestSourceToolsRunAgainstTheServerUnderTheirPrefixedNames(t *testing.T) {
	var called []string
	c, _ := pipeClient(t, func(method string, params json.RawMessage) string {
		if method == "tools/list" {
			return `"result":{"tools":[{"name":"echo","description":"echoes","inputSchema":{"type":"object"}},{"name":"srv.fail"},{"name":"odd"}]}`
		}
		var p struct{ Name string }
		_ = json.Unmarshal(params, &p)
		called = append(called, p.Name)
		switch p.Name {
		case "echo":
			return `"result":{"content":[{"type":"text","text":"pong"}],"isError":true}`
		case "fail":
			return `"error":{"code":-32000,"message":"boom"}`
		}
		return `"result":"not an object"`
	})
	src := NewSource("srv", "lazy", c)
	tools, err := src.Tools(t.Context())
	if err != nil || len(tools) != 3 || src.Name() != "mcp:srv" {
		t.Fatalf("Tools = %v, %v under %q", tools, err, src.Name())
	}
	if tools[0].Name() != "srv.echo" || tools[0].Description() != "echoes" || string(tools[0].InputSchema()) != `{"type":"object"}` || tools[1].Name() != "srv.fail" {
		t.Errorf("tools = %q (%q, %s) and %q", tools[0].Name(), tools[0].Description(), tools[0].InputSchema(), tools[1].Name())
	}
	for i, want := range []string{"pong", "mcpclient: tools/call: boom", "mcp result parse error"} {
		res, err := tools[i].Run(t.Context(), tool.ToolCall{Name: tools[i].Name(), Input: json.RawMessage(`{}`)}, nil)
		if err != nil || !res.IsError || len(res.Content) != 1 || !strings.HasPrefix(res.Content[0].Text, want) {
			t.Errorf("%s Run = %+v, %v; want an error result starting %q", tools[i].Name(), res, err, want)
		}
	}
	if got := strings.Join(called, ","); got != "echo,fail,odd" {
		t.Errorf("server saw tools %q, want the unprefixed names", got)
	}
}

func TestCallsFailWithTheCauseWhenTheServerOrTransportRefuses(t *testing.T) {
	c, stdin := pipeClient(t, func(method string, _ json.RawMessage) string {
		switch method {
		case "initialize":
			return `"error":{"message":"unsupported version"}`
		case "tools/list":
			return `"result":"not an object"`
		}
		return ""
	})
	if err := c.initialize(t.Context()); err == nil || err.Error() != "mcpclient: initialize: mcpclient: initialize: unsupported version" {
		t.Errorf("initialize = %v", err)
	}
	if _, err := c.ListTools(t.Context()); err == nil || !strings.Contains(err.Error(), "cannot unmarshal string") {
		t.Errorf("ListTools on a non-object result = %v", err)
	}
	if tools, err := NewSource("srv", "eager", c).Tools(t.Context()); err == nil || tools != nil {
		t.Errorf("Tools on a non-object result = %v, %v", tools, err)
	}
	if _, err := c.Call(t.Context(), "tools/call", make(chan int)); err == nil || !strings.Contains(err.Error(), "unsupported type") {
		t.Errorf("Call with unencodable params = %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Call(cancelled, "never/answered", nil); !errors.Is(err, context.Canceled) || len(c.pending) != 0 {
		t.Errorf("Call under a cancelled context = %v with %d pending", err, len(c.pending))
	}
	_ = stdin.Close()
	if _, err := c.ListTools(t.Context()); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("ListTools on a closed stdin = %v", err)
	}
	c.closed.Store(true)
	if _, err := c.Call(t.Context(), "tools/list", nil); !errors.Is(err, ErrClosed) {
		t.Errorf("Call after close = %v, want ErrClosed", err)
	}
}

func TestSpawnRefusesABinaryItCannotHashOrStart(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-server")
	if _, err := Spawn(t.Context(), missing, nil, strings.Repeat("0", 64)); err == nil || !strings.HasPrefix(err.Error(), "mcpclient: hash "+missing) || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Spawn of a missing pinned binary = %v", err)
	}
	if _, err := Spawn(t.Context(), filepath.Dir(missing), nil, strings.Repeat("0", 64)); err == nil || !strings.HasPrefix(err.Error(), "mcpclient: hash ") {
		t.Errorf("Spawn of a directory = %v", err)
	}
	if c, err := Spawn(t.Context(), missing, nil, ""); err == nil || c != nil || strings.Contains(err.Error(), "hash") {
		t.Errorf("Spawn of a missing unpinned binary = %v, %v", c, err)
	}
	stub := writeMCPStub(t)
	sum, err := sha256OfBinary(stub)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Spawn(t.Context(), stub, nil, strings.Repeat("0", 64))
	if want := "mcpclient: sha256 mismatch on " + stub + ": expected " + strings.Repeat("0", 64) + ", got " + sum; err == nil || err.Error() != want {
		t.Errorf("mismatch = %v, want %q", err, want)
	}
	c, err := Spawn(t.Context(), stub, nil, sum)
	if err != nil {
		t.Fatalf("Spawn with the matching hash: %v", err)
	}
	assertBoundedClose(t, c)
}
