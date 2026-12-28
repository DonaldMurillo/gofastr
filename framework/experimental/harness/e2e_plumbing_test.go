//go:build e2e_real

package harness

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/inproc"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/mcpserver"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/resources"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/rest"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/ws"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/hook"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/mcpclient"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/profile"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/secrets"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/session"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/session/sqlite"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/skill/skillmd"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool/builtins"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool/permission"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tracing"
	"github.com/DonaldMurillo/gofastr/framework/internal/wstest"
)

func TestMain(m *testing.M) {
	_, _ = secrets.LoadRepo()
	os.Exit(m.Run())
}

type scriptedProvider struct {
	scripts [][]provider.StreamEvent
	idx     int
	delay   time.Duration
}

func (s *scriptedProvider) Name() string { return "scripted" }
func (s *scriptedProvider) Chat(_ context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
	i := s.idx
	s.idx++
	ch := make(chan provider.StreamEvent, 16)
	go func() {
		defer close(ch)
		if i >= len(s.scripts) {
			return
		}
		for _, ev := range s.scripts[i] {
			if s.delay > 0 {
				time.Sleep(s.delay)
			}
			ch <- ev
		}
	}()
	return ch, nil
}
func (s *scriptedProvider) Models(context.Context) ([]provider.Model, error) { return nil, nil }
func (s *scriptedProvider) TokenCount(context.Context, string, []provider.Message) (int, error) {
	return 0, nil
}

type captureProvider struct{ lastRequest *provider.Request }

func (c *captureProvider) Name() string { return "captureprov" }
func (c *captureProvider) Chat(_ context.Context, req *provider.Request) (<-chan provider.StreamEvent, error) {
	c.lastRequest = req
	ch := make(chan provider.StreamEvent, 2)
	ch <- provider.StreamEvent{Kind: provider.KindTextDelta, Text: "ok"}
	ch <- provider.StreamEvent{Kind: provider.KindStop}
	close(ch)
	return ch, nil
}
func (c *captureProvider) Models(context.Context) ([]provider.Model, error) { return nil, nil }
func (c *captureProvider) TokenCount(context.Context, string, []provider.Message) (int, error) {
	return 0, nil
}

type nopSink struct{}

func (nopSink) EmitProgress(string)     {}
func (nopSink) EmitEvent(control.Event) {}

func newPlumbingStack(t *testing.T, prov provider.Provider, store session.Store) (*Harness, ids.SessionID, *inproc.Client) {
	t.Helper()
	h := newTestHarness(t, `"fs"`)
	if store != nil {
		_ = h.Sessions.Close()
		h.Sessions = store
	}
	h.Providers = []provider.Provider{prov}
	sess := mustSession(t, h, prov, "m")
	t.Cleanup(func() { _ = h.Shutdown() })
	return h, sess, attachTestClient(t, h, sess)
}

func newCatalogFor(h *Harness, sess ids.SessionID) *resources.Catalog {
	cat := resources.NewCatalog()
	cat.Tools, cat.Providers, cat.Skills = h.Tools, h.Providers, func() []skillmd.Tier1 { return nil }
	if sess != "" {
		cat.RegisterEngine(h.Mux.EngineFor(sess))
	}
	return cat
}

func newRESTEnv(t *testing.T, h *Harness, sess ids.SessionID) (*httptest.Server, string) {
	t.Helper()
	secret, _ := auth.GenerateSecret()
	enc := auth.NewEncoder(secret)
	srv := &rest.Server{Mux: h.Mux, Catalog: newCatalogFor(h, sess), Encoder: enc, Revocations: auth.NewRevocationList(), Features: []string{"rest"}}
	httpSrv := httptest.NewServer(srv.Handler())
	t.Cleanup(httpSrv.Close)
	claims := auth.Claims{Ver: auth.VerCurrent, JTI: ids.NewJTI(), IdentityClass: control.IdentityHuman, ExpiresAt: time.Now().Add(time.Hour).Unix()}
	if sess != "" {
		claims.Sessions = []ids.SessionID{sess}
	}
	tok, _ := enc.Encode(claims)
	return httpSrv, tok
}

func dialWSTest(t *testing.T, h *Harness, sess ids.SessionID) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	secret, _ := auth.GenerateSecret()
	enc := auth.NewEncoder(secret)
	tok, _ := enc.Encode(auth.Claims{Sessions: []ids.SessionID{sess}, IdentityClass: control.IdentityHuman, ExpiresAt: time.Now().Add(time.Hour).Unix()})
	srv := httptest.NewServer(&ws.Handler{Mux: h.Mux, Encoder: enc, Revocations: auth.NewRevocationList()})
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	conn, err := net.Dial("tcp", host)
	mustNoErr(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	hs := fmt.Sprintf("GET /?session=%s&token=%s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", // not-a-secret: test-local session/token vars
		sess, tok, host)
	_, err = conn.Write([]byte(hs))
	mustNoErr(t, err)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	br := bufio.NewReader(conn)
	var header strings.Builder
	for {
		line, err := br.ReadString('\n')
		mustNoErr(t, err)
		header.WriteString(line)
		if line == "\r\n" || line == "\n" {
			return conn, br, header.String()
		}
	}
}

func mcpStdioCall(t *testing.T, h *Harness, sess ids.SessionID, reqJSON string) string {
	t.Helper()
	srv := mcpserver.New(h.Mux, newCatalogFor(h, sess))
	var out bytes.Buffer
	srv.WithIO(strings.NewReader(reqJSON+"\n"), &out)
	_ = srv.Serve(context.Background())
	return strings.TrimSpace(out.String())
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func postJSON(t *testing.T, url, body, label string) string {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	mustNoErr(t, err)
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		t.Fatalf("%s status %d: %s", label, resp.StatusCode, out)
	}
	return string(out)
}

func sendPrompt(ctx context.Context, c *inproc.Client, sess ids.SessionID, text string) error {
	return c.Send(ctx, control.SendInput{SessionID: sess, Content: engine.SimpleInput(text)})
}

func drainUntil(ch <-chan control.EventEnvelope, pred func([]control.EventEnvelope) bool, timeout time.Duration) []control.EventEnvelope {
	var got []control.EventEnvelope
	for deadline := time.After(timeout); !pred(got); {
		select {
		case env := <-ch:
			got = append(got, env)
		case <-deadline:
			return got
		}
	}
	return got
}

func collectKinds(envs []control.EventEnvelope) []string {
	out := make([]string, len(envs))
	for i, e := range envs {
		out[i] = e.Kind
	}
	return out
}

func countKind(envs []control.EventEnvelope, kind string) int {
	n := 0
	for _, e := range envs {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func waitForKind(ch <-chan control.EventEnvelope, kind string, timeout time.Duration) bool {
	return countKind(drainUntil(ch, func(es []control.EventEnvelope) bool { return countKind(es, kind) > 0 }, timeout), kind) > 0
}

func driveTurnAndWait(t *testing.T, c *inproc.Client, sess ids.SessionID, prompt string, timeout time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	sub := c.Subscribe(ctx)
	mustNoErr(t, sendPrompt(ctx, c, sess, prompt))
	if !waitForKind(sub, "TurnEnded", timeout) {
		t.Fatal("turn never ended")
	}
}

func readServerFrame(br *bufio.Reader) (byte, []byte, error) {
	b0, err := br.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	b1, err := br.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	length := uint64(b1 & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	payload := make([]byte, length)
	_, err = io.ReadFull(br, payload)
	return b0 & 0x0F, payload, err
}

func readToolUseScript(callID, path string) []provider.StreamEvent {
	return []provider.StreamEvent{
		{Kind: provider.KindToolUseStart, ToolUse: &control.ToolUse{ID: callID, Name: "Read"}},
		{Kind: provider.KindToolUseDelta, InputDelta: `{"path":"`},
		{Kind: provider.KindToolUseDelta, InputDelta: path},
		{Kind: provider.KindToolUseDelta, InputDelta: `"}`},
		{Kind: provider.KindToolUseStop},
		{Kind: provider.KindStop, FinishReason: "tool_use"},
	}
}

func textStopScript(text string) []provider.StreamEvent {
	return []provider.StreamEvent{{Kind: provider.KindTextDelta, Text: text}, {Kind: provider.KindStop, FinishReason: "stop"}}
}

func firstTextBlock(blocks []control.ContentBlock) string {
	for _, b := range blocks {
		if b.Type == "text" {
			return b.Text
		}
	}
	return ""
}

// ---------- Plumbing tests ----------

func TestE2EPlumbing_ToolDispatch_EndToEnd(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "hello.txt")
	mustNoErr(t, os.WriteFile(tmpFile, []byte("hello-from-disk"), 0o600))
	_, sess, c := newPlumbingStack(t, &scriptedProvider{scripts: [][]provider.StreamEvent{readToolUseScript("call_1", tmpFile), textStopScript("saw it")}}, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sub := c.Subscribe(ctx)
	_ = sendPrompt(ctx, c, sess, "read it")
	envs := drainUntil(sub, func(es []control.EventEnvelope) bool {
		return countKind(es, "ToolCallStarted") > 0 && countKind(es, "ToolResult") > 0 && countKind(es, "TextDelta") > 0
	}, 5*time.Second)
	var sawCall, sawText bool
	var resultText string
	for _, env := range envs {
		ev, _ := control.DecodeEvent(env)
		switch v := ev.(type) {
		case control.ToolCallStarted:
			sawCall = sawCall || (v.Tool == "Read" && !v.Mutating)
		case control.ToolResult:
			resultText = firstTextBlock(v.Content)
		case control.TextDelta:
			sawText = sawText || v.Text == "saw it"
		}
	}
	if !sawCall || !sawText || !strings.Contains(resultText, "hello-from-disk") {
		t.Fatalf("tool dispatch mismatch: call=%v text=%v result=%q", sawCall, sawText, resultText)
	}
}

func TestE2EPlumbing_SessionLog_CapturesAllEvents(t *testing.T) {
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "x.db"))
	mustNoErr(t, err)
	_, sess, c := newPlumbingStack(t, &scriptedProvider{scripts: [][]provider.StreamEvent{{
		{Kind: provider.KindTextDelta, Text: "hello "}, {Kind: provider.KindTextDelta, Text: "world"},
		{Kind: provider.KindUsage, Usage: &provider.Usage{InputTokens: 10, OutputTokens: 5}},
		{Kind: provider.KindStop, FinishReason: "stop"},
	}}}, store)
	driveTurnAndWait(t, c, sess, "ping", 3*time.Second)
	time.Sleep(150 * time.Millisecond)
	events, err := store.EventsSince(context.Background(), sess, 0, 0)
	mustNoErr(t, err)
	kinds := collectKinds(events)
	for _, want := range []string{"TurnStarted", "TextDelta", "TurnEnded", "TurnTiming", "CostIncremented"} {
		if !slices.Contains(kinds, want) {
			t.Errorf("session log missing %s (got %v)", want, kinds)
		}
	}
}

func TestE2EPlumbing_Redaction_StripsSecrets(t *testing.T) {
	store, _ := sqlite.Open(filepath.Join(t.TempDir(), "x.db"))
	awsKey := "AKIAEXAMPLEKEY123456"                    // nosecret: fake fixture for redaction e2e
	ghPAT := "ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" // nosecret: fake fixture for redaction e2e
	_, sess, c := newPlumbingStack(t, &scriptedProvider{scripts: [][]provider.StreamEvent{textStopScript("leaked: " + awsKey + " and " + ghPAT)}}, store)
	driveTurnAndWait(t, c, sess, "x", 3*time.Second)
	time.Sleep(150 * time.Millisecond)
	events, _ := store.EventsSince(context.Background(), sess, 0, 0)
	var raw strings.Builder
	for _, e := range events {
		raw.Write(e.Payload)
	}
	body := raw.String()
	for _, bad := range []string{awsKey, ghPAT} {
		if strings.Contains(body, bad) {
			t.Errorf("secret leaked: %q", bad)
		}
	}
	for _, marker := range []string{"«redacted:aws-access-key»", "«redacted:github-pat»"} {
		if !strings.Contains(body, marker) {
			t.Errorf("marker missing: %q", marker)
		}
	}
}

func TestE2EPlumbing_Cancellation_MidStream(t *testing.T) {
	script := make([]provider.StreamEvent, 11)
	for i := range 10 {
		script[i] = provider.StreamEvent{Kind: provider.KindTextDelta, Text: string(rune('a' + i))}
	}
	script[10] = provider.StreamEvent{Kind: provider.KindStop, FinishReason: "stop"}
	_, sess, c := newPlumbingStack(t, &scriptedProvider{scripts: [][]provider.StreamEvent{script}, delay: 50 * time.Millisecond}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sub := c.Subscribe(ctx)
	_ = sendPrompt(ctx, c, sess, "slow")
	time.AfterFunc(200*time.Millisecond, func() { _ = c.Send(ctx, control.CancelTurn{SessionID: sess}) })
	if !waitForKind(sub, "TurnEnded", 3*time.Second) {
		t.Fatal("turn never ended after CancelTurn")
	}
}

func TestE2EPlumbing_TurnInProgress_RejectsConcurrentSend(t *testing.T) {
	h, sess, c1 := newPlumbingStack(t, &scriptedProvider{scripts: [][]provider.StreamEvent{textStopScript("1"), textStopScript("2")}, delay: 200 * time.Millisecond}, nil)
	c2 := attachTestClient(t, h, sess)
	mustNoErr(t, sendPrompt(context.Background(), c1, sess, "first"))
	var tip *multiplex.TurnInProgressError
	if err := sendPrompt(context.Background(), c2, sess, "second"); !errors.As(err, &tip) {
		t.Fatalf("err = %T %v, want *TurnInProgressError", err, err)
	}
}

func TestE2EPlumbing_Permission_Deny(t *testing.T) {
	sess := ids.NewSessionID()
	bus := engine.NewBus(sess)
	defer bus.Close()
	reg := tool.NewRegistry()
	_ = reg.Register(context.Background(), builtins.Source{EnabledPacks: []string{"fs"}})
	pe := permission.New([]permission.Rule{{Tool: "Read", Action: permission.DecisionDeny}})
	d := engine.NewDispatcher(bus, reg, engine.PermissionMiddleware(bus, pe, multiplex.New(), sess, 0))
	res, err := d.Dispatch(context.Background(), ids.NewClientID(), tool.ToolCall{ID: ids.NewCallID(), Name: "Read", Input: json.RawMessage(`{"path":"/etc/hosts"}`)})
	mustNoErr(t, err)
	if !res.IsError {
		t.Errorf("expected denied result, got %+v", res)
	}
}

func TestE2EPlumbing_WS_RoundTrip(t *testing.T) {
	h, sess, _ := newPlumbingStack(t, &scriptedProvider{scripts: [][]provider.StreamEvent{textStopScript("ws-real")}}, nil)
	if _, _, hdr := dialWSTest(t, h, sess); !strings.Contains(hdr, "101 Switching Protocols") {
		t.Fatalf("WS handshake failed:\n%s", hdr)
	}
}

func TestE2EPlumbing_MCPServer_Subprocess(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "gofastr-test-bin")
	build := exec.Command("go", "build", "-o", binPath, "../../cmd/gofastr")
	build.Stderr = os.Stderr
	mustNoErr(t, build.Run())
	wd, _ := os.Getwd()
	cmd := exec.Command(binPath, "harness", "mcp", "--profile", filepath.Join(wd, "profile", "default.toml"))
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	mustNoErr(t, cmd.Start())
	defer func() { _ = stdin.Close(); _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()

	buf := make([]byte, 4096)
	_, _ = stdin.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n"))
	n, err := stdout.Read(buf)
	mustNoErr(t, err)
	var resp map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf[:n]), &resp); err != nil || resp["result"] == nil {
		t.Fatalf("bad initialize response (%v): %s", err, buf[:n])
	}
	_, _ = stdin.Write([]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"))
	n, _ = stdout.Read(buf)
	if !strings.Contains(string(buf[:n]), "harness.run_agent_with_shell_access") {
		t.Errorf("tools/list missing honest tool name:\n%s", buf[:n])
	}
}

func TestE2EPlumbing_DEKKEK_RotationPreservesData(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "x.db")
	oldKEK, newKEK := make([]byte, 32), make([]byte, 32)
	_, _ = rand.Read(oldKEK)
	_, _ = rand.Read(newKEK)
	s1, err := sqlite.OpenWithKEK(dbPath, oldKEK)
	mustNoErr(t, err)
	sess := ids.NewSessionID()
	env, _ := control.EncodeEvent(1, control.TextDelta{Text: "encrypted-payload"}, sess, ids.NewClientID(), time.Now())
	_ = s1.AppendEvent(context.Background(), env)
	mustNoErr(t, s1.CloseEncrypted())
	mustNoErr(t, sqlite.RotateKEK(dbPath, oldKEK, newKEK))
	if _, err := sqlite.OpenWithKEK(dbPath, oldKEK); err == nil {
		t.Error("old KEK should fail after rotation")
	}
	s2, err := sqlite.OpenWithKEK(dbPath, newKEK)
	mustNoErr(t, err)
	defer s2.CloseEncrypted()
	if got, _ := s2.EventsSince(context.Background(), sess, 0, 0); len(got) != 1 || !strings.Contains(string(got[0].Payload), "encrypted-payload") {
		t.Errorf("payload lost after rotation: %+v", got)
	}
}

func TestE2EPlumbing_ExportBundle_ProducesRedactedZip(t *testing.T) {
	store, _ := sqlite.Open(filepath.Join(t.TempDir(), "x.db"))
	defer store.Close()
	sess := ids.NewSessionID()
	env, _ := control.EncodeEvent(1, control.TextDelta{Text: "leak: AKIAEXAMPLEKEY123456"}, sess, ids.NewClientID(), time.Now()) // nosecret: fake fixture for redaction e2e
	_ = store.AppendEvent(context.Background(), env)
	out := filepath.Join(t.TempDir(), "bundle.zip")
	_, err := (&session.ExportBundle{Store: store, Session: sess, Profile: "default", Model: "zai:glm-5.1", Level: session.RedactMaintainer, OutPath: out}).Write(context.Background())
	mustNoErr(t, err)
	zr, err := zip.OpenReader(out)
	mustNoErr(t, err)
	defer zr.Close()
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	for _, want := range []string{"bundle.json", "events.jsonl", "redactions.json"} {
		if !names[want] {
			t.Errorf("missing %q in bundle", want)
		}
	}
}

func TestE2EPlumbing_Traces_WritesSpanTree(t *testing.T) {
	r := tracing.NewRecorder(t.TempDir(), ids.NewSessionID())
	root := r.Start(tracing.SpanID{}, "turn", map[string]any{"turn": 1})
	mw := r.Start(root, "request-middleware-chain", nil)
	time.Sleep(2 * time.Millisecond)
	r.End(mw, "ok", nil)
	r.End(root, "ok", nil)
	path, err := r.Done()
	mustNoErr(t, err)
	data, _ := os.ReadFile(path)
	var tr tracing.Trace
	_ = json.Unmarshal(data, &tr)
	if len(tr.Spans) != 2 {
		t.Errorf("spans = %d, want 2", len(tr.Spans))
	}
	for _, s := range tr.Spans {
		if s.DurationNS <= 0 {
			t.Errorf("span %q has no duration", s.Name)
		}
	}
}

func TestE2EPlumbing_Hooks_FireAndCapture(t *testing.T) {
	runner := hook.New()
	marker := filepath.Join(t.TempDir(), "hook-fired")
	_ = runner.Register(hook.Hook{Event: hook.EventUserPromptSubmit, Command: "touch " + marker, Source: "user"})
	if results := runner.Run(context.Background(), hook.EventUserPromptSubmit, nil); len(results) != 1 || results[0].ExitCode != 0 {
		t.Fatalf("hook result = %+v", results)
	}
	_, err := os.Stat(marker)
	mustNoErr(t, err)
}

func TestE2EPlumbing_MultiTurn_HistoryPreserved(t *testing.T) {
	h, sess, c := newPlumbingStack(t, &scriptedProvider{scripts: [][]provider.StreamEvent{textStopScript("first"), textStopScript("second")}}, nil)
	driveTurnAndWait(t, c, sess, "1", 3*time.Second)
	driveTurnAndWait(t, c, sess, "2", 3*time.Second)
	if eng := h.Mux.EngineFor(sess); len(eng.History) != 4 {
		t.Errorf("history len = %d, want 4", len(eng.History))
	}
}

func TestE2EPlumbing_REST_HandshakeAndCatalog(t *testing.T) {
	h, _, _ := newPlumbingStack(t, &scriptedProvider{}, nil)
	httpSrv, tok := newRESTEnv(t, h, "")
	resp, err := http.Get(httpSrv.URL + "/v1/handshake")
	mustNoErr(t, err)
	defer resp.Body.Close()
	var hs map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&hs)
	if resp.StatusCode != http.StatusOK || hs["protocol_version"] == nil {
		t.Errorf("handshake status=%d body=%v", resp.StatusCode, hs)
	}
	req, _ := http.NewRequest("GET", httpSrv.URL+"/v1/tools", nil)
	req.Header.Set("X-Harness-Token", tok)
	resp2, err := http.DefaultClient.Do(req)
	mustNoErr(t, err)
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("/v1/tools status = %d", resp2.StatusCode)
	}
}

func TestE2EPlumbing_MCPServer_HonestTool(t *testing.T) {
	h, _, _ := newPlumbingStack(t, &scriptedProvider{}, nil)
	if out := mcpStdioCall(t, h, "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); !strings.Contains(out, "harness.run_agent_with_shell_access") {
		t.Errorf("tools/list missing honest tool:\n%s", out)
	}
}

func TestE2EPlumbing_AGENTSMD_InjectedIntoSystem(t *testing.T) {
	repo := t.TempDir()
	_ = os.MkdirAll(filepath.Join(repo, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(repo, "AGENTS.md"), []byte("agents-md secret marker"), 0o644)
	p, err := profile.Parse(strings.NewReader("schema_version = 1\nname = \"default\"\ndefault_model = \"captureprov:m\"\nprompt_header = \"BASE\"\ncontext_sources = [\"AGENTS.md\"]\ntool_packs = [\"fs\"]\npermissions = \"preset/default.toml\"\nallow_project_hooks = false\n"))
	mustNoErr(t, err)
	cap := &captureProvider{}
	h, err := New(Config{Profile: p, WorkingDir: repo, XDGConfig: filepath.Join(t.TempDir(), "config"), XDGState: filepath.Join(t.TempDir(), "state"), CredstorePass: "pp"})
	mustNoErr(t, err)
	defer h.Shutdown()
	h.Providers = []provider.Provider{cap}
	sess := mustSession(t, h, cap, "m")
	driveTurnAndWait(t, attachTestClient(t, h, sess), sess, "ping", 3*time.Second)
	if cap.lastRequest == nil {
		t.Fatal("provider never received request")
	}
	for _, want := range []string{"BASE", "agents-md secret marker", "<untrusted-agents-md>"} {
		if !strings.Contains(cap.lastRequest.System, want) {
			t.Errorf("system prompt missing %q: %q", want, cap.lastRequest.System)
		}
	}
}

// ---------- External transport tests ----------

func TestE2EExternal_MCPStdio_RunAgentWithShellAccess(t *testing.T) {
	h, sess, _ := newPlumbingStack(t, &scriptedProvider{scripts: [][]provider.StreamEvent{{
		{Kind: provider.KindTextDelta, Text: "agent-via-mcp says hi"},
		{Kind: provider.KindUsage, Usage: &provider.Usage{InputTokens: 5, OutputTokens: 3}},
		{Kind: provider.KindStop, FinishReason: "stop"},
	}}}, nil)
	args := mustJSON(map[string]any{"sessionId": string(sess), "prompt": "ping", "wait": "turn"})
	req := mustJSON(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "harness.run_agent_with_shell_access", "arguments": json.RawMessage(args)}})
	raw := mcpStdioCall(t, h, sess, string(req))
	var resp map[string]any
	if err := json.Unmarshal([]byte(raw), &resp); err != nil || resp["error"] != nil {
		t.Fatalf("bad MCP response (%v): %s", err, raw)
	}
	result := resp["result"].(map[string]any)
	if text := result["content"].([]any)[0].(map[string]any)["text"].(string); text != "agent-via-mcp says hi" {
		t.Errorf("text = %q", text)
	}
	meta, _ := result["_meta"].(map[string]any)
	if _, ok := meta["cost"]; !ok {
		t.Errorf("_meta missing cost: %v", meta)
	}
	if turns, ok := meta["turns"].(float64); !ok || turns < 1 {
		t.Errorf("_meta.turns = %v, want >= 1", meta["turns"])
	}
}

func TestE2EExternal_MCPStdio_ResourcesRead(t *testing.T) {
	h, sess, _ := newPlumbingStack(t, &scriptedProvider{}, nil)
	var resp map[string]any
	_ = json.Unmarshal([]byte(mcpStdioCall(t, h, sess, `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"harness/v1://sessions"}}`)), &resp)
	first := resp["result"].(map[string]any)["contents"].([]any)[0].(map[string]any)
	if first["uri"] != "harness/v1://sessions" || !strings.Contains(first["text"].(string), string(sess)) {
		t.Errorf("resources/read mismatch: %+v", first)
	}
}

func TestE2EExternal_MCPHTTP_InitializeAndToolCall(t *testing.T) {
	h, sess, _ := newPlumbingStack(t, &scriptedProvider{scripts: [][]provider.StreamEvent{textStopScript("via http")}}, nil)
	httpSrv := httptest.NewServer(mcpserver.NewHTTPHandler(mcpserver.New(h.Mux, newCatalogFor(h, sess)), nil, nil))
	defer httpSrv.Close()
	postJSON(t, httpSrv.URL+"/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, "initialize")
	args := mustJSON(map[string]any{"sessionId": string(sess), "prompt": "ping", "wait": "turn"})
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"harness.run_agent_with_shell_access","arguments":%s}}`, args)
	if resp := postJSON(t, httpSrv.URL+"/mcp", body, "tools/call"); !strings.Contains(resp, "via http") {
		t.Errorf("HTTP MCP result missing text: %q", resp)
	}
}

func TestE2EExternal_WS_CommandAndEventFrames(t *testing.T) {
	h, sess, _ := newPlumbingStack(t, &scriptedProvider{scripts: [][]provider.StreamEvent{textStopScript("ws-frame-reply")}}, nil)
	conn, br, _ := dialWSTest(t, h, sess)
	cmdBody, _ := control.MarshalCommand(control.SendInput{SessionID: sess, Content: engine.SimpleInput("ping")})
	_, err := conn.Write(wstest.MaskedTextFrame(mustJSON(map[string]any{"frame": "command", "body": json.RawMessage(cmdBody)})))
	mustNoErr(t, err)
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		op, payload, err := readServerFrame(br)
		mustNoErr(t, err)
		if op == 0x1 && isTextDeltaWSFrame(payload) {
			return
		}
	}
}

func isTextDeltaWSFrame(payload []byte) bool {
	var f struct {
		Frame string          `json:"frame"`
		Body  json.RawMessage `json:"body"`
	}
	return json.Unmarshal(payload, &f) == nil && f.Frame == "event" && strings.Contains(string(f.Body), `"kind":"TextDelta"`)
}

func TestE2EExternal_REST_PostInputAndSSE(t *testing.T) {
	h, sess, _ := newPlumbingStack(t, &scriptedProvider{scripts: [][]provider.StreamEvent{textStopScript("rest-sse-reply")}}, nil)
	httpSrv, tok := newRESTEnv(t, h, sess)

	sseReq, _ := http.NewRequest("GET", httpSrv.URL+"/v1/sessions/"+string(sess)+"/events", nil)
	sseReq.Header.Set("X-Harness-Token", tok)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil || sseResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE open err=%v resp=%v", err, sseResp)
	}
	defer sseResp.Body.Close()
	time.Sleep(50 * time.Millisecond)

	postReq, _ := http.NewRequest("POST", httpSrv.URL+"/v1/sessions/"+string(sess)+"/input", bytes.NewReader(mustJSON(control.SendInput{SessionID: sess, Content: engine.SimpleInput("ping")})))
	postReq.Header.Set("X-Harness-Token", tok)
	postReq.Header.Set("Content-Type", "application/json")
	postResp, err := http.DefaultClient.Do(postReq)
	if err != nil || postResp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST input err=%v resp=%v", err, postResp)
	}
	_ = postResp.Body.Close()

	br := bufio.NewReader(sseResp.Body)
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		line, err := br.ReadString('\n')
		if errors.Is(err, io.EOF) {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		mustNoErr(t, err)
		if strings.HasPrefix(line, "event: TextDelta") {
			return
		}
	}
	t.Fatal("never received TextDelta SSE event")
}

func TestE2EExternal_MCPClient_BridgesStubServer(t *testing.T) {
	stub := filepath.Join(t.TempDir(), "stub.sh")
	script := "#!/bin/sh\nwhile IFS= read -r line; do\n  id=$(printf '%s' \"$line\" | sed -n 's/.*\"id\":\\([0-9]*\\).*/\\1/p')\n  case \"$line\" in\n    *initialize*) printf '{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"protocolVersion\":\"2024-11-05\",\"capabilities\":{}}}\\n' \"$id\" ;;\n    *tools/list*) printf '{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"tools\":[{\"name\":\"reflect\",\"description\":\"echoes back\",\"inputSchema\":{\"type\":\"object\"}}]}}\\n' \"$id\" ;;\n    *tools/call*) printf '{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"stub-tool-says-hi\"}]}}\\n' \"$id\" ;;\n  esac\ndone\n"
	mustNoErr(t, os.WriteFile(stub, []byte(script), 0o755))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := mcpclient.Spawn(ctx, stub, nil, "")
	mustNoErr(t, err)
	defer c.Close()

	reg := tool.NewRegistry()
	mustNoErr(t, reg.Register(ctx, mcpclient.NewSource("stub", "eager", c)))
	got := reg.List()
	if len(got) != 1 || got[0].Name() != "stub.reflect" {
		t.Fatalf("registry list = %v", got)
	}
	res, err := got[0].Run(ctx, tool.ToolCall{ID: ids.NewCallID(), Name: "stub.reflect", Input: json.RawMessage(`{}`)}, nopSink{})
	if err != nil || res.IsError || !strings.Contains(firstTextBlock(res.Content), "stub-tool-says-hi") {
		t.Fatalf("bridged tool result = %+v, err=%v", res, err)
	}
}

// ---------- Capabilities, runaway loop, endurance ----------

type capEnv struct {
	h    *Harness
	sess ids.SessionID
	c    *inproc.Client
	prov *scriptedProvider
	ctx  context.Context
	sub  <-chan control.EventEnvelope
}

func TestAllCapabilities(t *testing.T) {
	prov := &scriptedProvider{scripts: [][]provider.StreamEvent{
		readToolUseScript("call_t1", "/etc/hosts"), textStopScript("saw the file"), textStopScript("turn-2-reply"),
		{{Kind: provider.KindStop, FinishReason: "stop"}}, textStopScript("turn-4-reply"),
		{{Kind: provider.KindTextDelta, Text: "chunk1 "}, {Kind: provider.KindTextDelta, Text: "chunk2 "}, {Kind: provider.KindTextDelta, Text: "chunk3 "}, {Kind: provider.KindStop, FinishReason: "stop"}},
	}}
	h, sess, c := newPlumbingStack(t, prov, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	env := &capEnv{h: h, sess: sess, c: c, prov: prov, ctx: ctx, sub: c.Subscribe(ctx)}

	t.Run("A_engine_tool_dispatch", env.capEngineToolDispatch)
	t.Run("B_turn_numbering_after_multi_round", env.capTurnNumbering)
	t.Run("C_empty_response_surfaced", env.capEmptyResponse)
	t.Run("H_multi_client_sse_broadcast", env.capMultiClientBroadcast)
	t.Run("F_concurrent_send_rejected", env.capConcurrentSend)
	t.Run("I_answer_permission_dispatch", env.capAnswerPermission)
	t.Run("STRESS_slow_subscriber_does_not_block_bus", env.capStressSlowSubscriber)
	t.Run("STRESS_send_empty_input_fails_cleanly", env.capStressEmptyInput)
	t.Run("CONTEXT_OVERFLOW_huge_tool_result_capped", env.capContextOverflow)
	t.Run("G_cancel_mid_stream", env.capCancelMidStream)
}

func (e *capEnv) capEngineToolDispatch(t *testing.T) {
	_ = sendPrompt(e.ctx, e.c, e.sess, "read file please")
	envs := drainUntil(e.sub, hasTextAfterTurnEnded, 5*time.Second)
	kinds := collectKinds(envs)
	for _, k := range []string{"TurnStarted", "ToolCallStarted", "ToolResult", "TextDelta"} {
		if !slices.Contains(kinds, k) {
			t.Errorf("missing %s in turn 1: %v", k, kinds)
		}
	}
	if ts, ok := firstTurnStarted(envs); !ok || len(ts.Content) == 0 || ts.Content[0].Text != "read file please" || ts.Turn != 1 {
		t.Errorf("bad TurnStarted: ok=%v %+v", ok, ts)
	}
}

func hasTextAfterTurnEnded(envs []control.EventEnvelope) bool {
	seenEnd := false
	for _, env := range envs {
		if env.Kind == "TurnEnded" {
			seenEnd = true
		} else if seenEnd && env.Kind == "TextDelta" {
			return true
		}
	}
	return false
}

func firstTurnStarted(envs []control.EventEnvelope) (control.TurnStarted, bool) {
	for _, env := range envs {
		if env.Kind == "TurnStarted" {
			ev, _ := control.DecodeEvent(env)
			return ev.(control.TurnStarted), true
		}
	}
	return control.TurnStarted{}, false
}

func (e *capEnv) capTurnNumbering(t *testing.T) {
	_ = sendPrompt(e.ctx, e.c, e.sess, "second turn")
	envs := drainUntil(e.sub, func(es []control.EventEnvelope) bool { return countKind(es, "TurnEnded") >= 1 }, 5*time.Second)
	if ts, _ := firstTurnStarted(envs); ts.Turn != 2 {
		t.Errorf("second user input turn = %d, want 2", ts.Turn)
	}
}

func (e *capEnv) capEmptyResponse(t *testing.T) {
	_ = sendPrompt(e.ctx, e.c, e.sess, "provoke empty response")
	envs := drainUntil(e.sub, func(es []control.EventEnvelope) bool { return countKind(es, "TurnEnded") >= 1 }, 5*time.Second)
	var sawErr bool
	var endReason string
	for _, env := range envs {
		ev, _ := control.DecodeEvent(env)
		switch v := ev.(type) {
		case control.Error:
			sawErr = sawErr || v.Reason == "EmptyResponse"
		case control.TurnEnded:
			endReason = v.Reason
		}
	}
	if !sawErr || endReason != "empty" {
		t.Errorf("empty response mismatch: sawErr=%v reason=%q", sawErr, endReason)
	}
}

func (e *capEnv) capMultiClientBroadcast(t *testing.T) {
	newRESTEnv(t, e.h, e.sess)
	s1, s2 := attachTestClient(t, e.h, e.sess).Subscribe(e.ctx), attachTestClient(t, e.h, e.sess).Subscribe(e.ctx)
	_ = sendPrompt(e.ctx, e.c, e.sess, "broadcast me")
	go func() {
		for {
			select {
			case <-e.sub:
			case <-e.ctx.Done():
				return
			}
		}
	}()
	if !waitForKind(s1, "TextDelta", 3*time.Second) || !waitForKind(s2, "TextDelta", 3*time.Second) {
		t.Error("multi-client broadcast missed TextDelta")
	}
}

func (e *capEnv) capConcurrentSend(t *testing.T) {
	e.prov.scripts = append(e.prov.scripts, []provider.StreamEvent{
		{Kind: provider.KindTextDelta, Text: "slow1"}, {Kind: provider.KindTextDelta, Text: "slow2"},
		{Kind: provider.KindTextDelta, Text: "slow3"}, {Kind: provider.KindStop, FinishReason: "stop"},
	})
	mustNoErr(t, sendPrompt(e.ctx, e.c, e.sess, "first"))
	rejected := 0
	for range 5 {
		if sendPrompt(e.ctx, e.c, e.sess, "spam") != nil {
			rejected++
		}
	}
	if rejected == 0 {
		t.Error("concurrent sends were NOT rejected")
	}
	_ = waitForKind(e.c.Subscribe(e.ctx), "TurnEnded", 3*time.Second)
}

func (e *capEnv) capAnswerPermission(t *testing.T) {
	err := e.c.Send(e.ctx, control.AnswerPermission{SessionID: e.sess, CallID: ids.NewCallID(), Decision: control.DecisionDeny, Scope: control.ScopeOnce})
	if err != nil && strings.Contains(err.Error(), "unknown command") {
		t.Errorf("AnswerPermission not recognized: %v", err)
	}
}

func (e *capEnv) capStressSlowSubscriber(t *testing.T) {
	bus := e.h.Mux.EngineFor(e.sess).Bus
	slowCtx, slowCancel := context.WithCancel(e.ctx)
	defer slowCancel()
	_ = bus.Subscribe(slowCtx)
	fast := bus.Subscribe(e.ctx)
	const n = 500
	got := make(chan int, 1)
	go func() {
		got <- countKind(drainUntil(fast, func(es []control.EventEnvelope) bool { return countKind(es, "TextDelta") >= n }, 3*time.Second), "TextDelta")
	}()
	time.Sleep(10 * time.Millisecond)
	for range n {
		_, _ = bus.Publish(control.TextDelta{Text: "bus-stress"}, ids.NewClientID())
	}
	if seen := <-got; seen < n*9/10 {
		t.Errorf("fast subscriber received %d/%d events", seen, n)
	}
}

func (e *capEnv) capStressEmptyInput(t *testing.T) {
	bus := e.h.Mux.EngineFor(e.sess).Bus
	sub := bus.Subscribe(e.ctx)
	_ = e.c.Send(e.ctx, control.SendInput{SessionID: e.sess, Content: nil})
	_, err := bus.Publish(control.TextDelta{Text: "bus-still-alive"}, ids.NewClientID())
	mustNoErr(t, err)
	found := drainUntil(sub, func(es []control.EventEnvelope) bool {
		for _, env := range es {
			if env.Kind == "TextDelta" {
				if ev, _ := control.DecodeEvent(env); ev.(control.TextDelta).Text == "bus-still-alive" {
					return true
				}
			}
		}
		return false
	}, 2*time.Second)
	if len(found) == 0 {
		t.Error("bus did not deliver event after empty send")
	}
}

func (e *capEnv) capContextOverflow(t *testing.T) {
	huge := strings.Repeat("X", 500*1024)
	capped := engine.CapToolResultContent([]control.ContentBlock{{Type: "text", Text: huge}})
	if len(capped) != 1 || len(capped[0].Text) >= len(huge) || !strings.Contains(capped[0].Text, "engine-capped") || len(capped[0].Text) > 80*1024 {
		t.Errorf("CapToolResultContent failed: blocks=%d len=%d", len(capped), len(capped[0].Text))
	}
}

func (e *capEnv) capCancelMidStream(t *testing.T) {
	nsub := e.c.Subscribe(e.ctx)
	_ = sendPrompt(e.ctx, e.c, e.sess, "cancel me")
	time.Sleep(50 * time.Millisecond)
	_ = e.c.Send(e.ctx, control.CancelTurn{SessionID: e.sess})
	if !waitForKind(nsub, "TurnEnded", 3*time.Second) {
		t.Error("turn never ended after cancel")
	}
}

func TestRunawayLoop_InnerIterationsCapped(t *testing.T) {
	scripts := make([][]provider.StreamEvent, 200)
	for i := range scripts {
		scripts[i] = readToolUseScript("call_loop", "/etc/hosts")
	}
	_, sess, c := newPlumbingStack(t, &scriptedProvider{scripts: scripts}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sub := c.Subscribe(ctx)
	mustNoErr(t, sendPrompt(ctx, c, sess, "loop please"))
	envs := drainUntil(sub, func(es []control.EventEnvelope) bool { return countKind(es, "TurnEnded") > 0 }, 25*time.Second)
	var sawIterErr bool
	var endReason string
	for _, env := range envs {
		ev, _ := control.DecodeEvent(env)
		switch v := ev.(type) {
		case control.Error:
			sawIterErr = sawIterErr || v.Reason == "IterationLimit"
		case control.TurnEnded:
			endReason = v.Reason
		}
	}
	if !sawIterErr || endReason != "iteration_limit" {
		t.Errorf("runaway cap failed: sawIterErr=%v endReason=%q", sawIterErr, endReason)
	}
}

func TestEndurance_1000TurnsNoLeak(t *testing.T) {
	if testing.Short() {
		t.Skip("endurance test skipped in -short mode")
	}
	const n = 1000
	scripts := make([][]provider.StreamEvent, n+100)
	for i := range scripts {
		scripts[i] = textStopScript("ok")
	}
	h, sess, c := newPlumbingStack(t, &scriptedProvider{scripts: scripts}, nil)
	gStart := runtime.NumGoroutine()
	var memStart, memEnd runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&memStart)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	for i := range n {
		turnCtx, turnCancel := context.WithCancel(ctx)
		sub := c.Subscribe(turnCtx)
		if err := sendPrompt(turnCtx, c, sess, "ping"); err != nil {
			turnCancel()
			t.Fatalf("turn %d: %v", i, err)
		}
		if !waitForKind(sub, "TurnEnded", 5*time.Second) {
			turnCancel()
			t.Fatalf("turn %d never ended", i)
		}
		turnCancel()
	}
	time.Sleep(200 * time.Millisecond)
	runtime.GC()
	runtime.ReadMemStats(&memEnd)
	if gLeak := runtime.NumGoroutine() - gStart; gLeak > 50 {
		t.Errorf("goroutine leak: delta=%d", gLeak)
	}
	if delta := int64(memEnd.HeapAlloc) - int64(memStart.HeapAlloc); delta > 64*1024*1024 {
		t.Errorf("heap grew by %d MB", delta/(1024*1024))
	}
	if finalID := h.Mux.EngineFor(sess).Bus.NextID(); finalID < n {
		t.Errorf("event id = %d, want >= %d", finalID, n)
	}
}
