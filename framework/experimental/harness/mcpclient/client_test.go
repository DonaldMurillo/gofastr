package mcpclient

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
