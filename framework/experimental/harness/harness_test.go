package harness

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/inproc"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/profile"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/session"
)

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newTestHarness(t *testing.T, toolPacks string) *Harness {
	t.Helper()
	dir := t.TempDir()
	toml := fmt.Sprintf("schema_version = 1\nname = \"default\"\ndefault_model = \"zai:glm-5.1\"\nprompt_header = \"\"\ncontext_sources = []\ntool_packs = [%s]\npermissions = \"preset/default.toml\"\nallow_project_hooks = false\n", toolPacks)
	p, err := profile.Parse(strings.NewReader(toml))
	mustNoErr(t, err)
	h, err := New(Config{
		Profile: p, WorkingDir: dir,
		XDGConfig: filepath.Join(dir, "config"), XDGState: filepath.Join(dir, "state"), CredstorePass: "pp",
	})
	mustNoErr(t, err)
	return h
}

func mustSession(t *testing.T, h *Harness, prov provider.Provider, model string) ids.SessionID {
	t.Helper()
	sess, err := h.CreateSession(prov, model)
	mustNoErr(t, err)
	return sess
}

func attachTestClient(t *testing.T, h *Harness, sess ids.SessionID) *inproc.Client {
	t.Helper()
	c := inproc.New(ids.NewClientID(), control.IdentityHuman, h.Mux.EngineFor(sess).Bus, h.Mux)
	mustNoErr(t, h.Mux.Attach(sess, c))
	t.Cleanup(func() { _ = c.Close() })
	return c
}

type fakeProvider struct {
	scripts [][]provider.StreamEvent
	idx     int
}

func (f *fakeProvider) Name() string { return "fake" }
func (f *fakeProvider) Chat(_ context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
	i := f.idx
	f.idx++
	ch := make(chan provider.StreamEvent, 8)
	if i < len(f.scripts) {
		for _, ev := range f.scripts[i] {
			ch <- ev
		}
	}
	close(ch)
	return ch, nil
}
func (f *fakeProvider) Models(context.Context) ([]provider.Model, error) { return nil, nil }
func (f *fakeProvider) TokenCount(context.Context, string, []provider.Message) (int, error) {
	return 0, nil
}

type slowStore struct {
	session.Store
	delay   time.Duration
	fail    error
	mu      sync.Mutex
	saved   int
	closed  bool
	lateErr bool
}

func (s *slowStore) AppendEvent(ctx context.Context, _ control.EventEnvelope) error {
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		s.lateErr = true
		return errors.New("append after close")
	}
	if s.fail != nil {
		return s.fail
	}
	s.saved++
	return nil
}

func (s *slowStore) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return nil
}

type panicStore struct{ session.Store }

func (panicStore) AppendEvent(context.Context, control.EventEnvelope) error { panic("boom") }

func publishN(t *testing.T, h *Harness, n int) {
	t.Helper()
	h.sessionMu.Lock()
	bus := h.sessionRuns[0].bus
	h.sessionMu.Unlock()
	for range n {
		_, err := bus.Publish(control.TextDelta{Text: "x"}, ids.NewClientID())
		mustNoErr(t, err)
	}
}

func readAllStored(t *testing.T, h *Harness, sess ids.SessionID) []control.EventEnvelope {
	t.Helper()
	var got []control.EventEnvelope
	for since := uint64(0); ; {
		page, err := h.Sessions.EventsSince(context.Background(), sess, since, 0)
		mustNoErr(t, err)
		if len(page) == 0 {
			return got
		}
		got = append(got, page...)
		since = page[len(page)-1].ID
	}
}

func waitStored(t *testing.T, h *Harness, sess ids.SessionID, n int) []control.EventEnvelope {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if got := readAllStored(t, h, sess); len(got) >= n {
			return got
		} else if time.Now().After(deadline) {
			t.Fatalf("stored %d events, want %d", len(got), n)
		}
	}
}

func waitGoroutinesSettle(target int, d time.Duration) int {
	for deadline := time.Now().Add(d); ; time.Sleep(5 * time.Millisecond) {
		runtime.GC()
		if n := runtime.NumGoroutine(); n <= target || time.Now().After(deadline) {
			return n
		}
	}
}

func TestNewBoots(t *testing.T) {
	h := newTestHarness(t, `"fs", "search"`)
	defer h.Shutdown()
	if len(h.Providers) != 2 {
		t.Errorf("Providers = %d, want 2", len(h.Providers))
	}
	got := map[string]bool{}
	for _, tl := range h.Tools.List() {
		got[tl.Name()] = true
	}
	for _, want := range []string{"Read", "Write", "Edit", "Glob", "Ls", "Grep"} {
		if !got[want] {
			t.Errorf("missing tool %q", want)
		}
	}
	if got["Bash"] {
		t.Error("Bash should not be enabled for fs+search")
	}
}

func TestCreateSessionAttachable(t *testing.T) {
	h := newTestHarness(t, `"fs"`)
	defer h.Shutdown()
	if h.Mux.EngineFor(mustSession(t, h, h.Providers[0], "openrouter:test")) == nil {
		t.Fatal("engine not registered with mux")
	}
}

func TestToolSchemasPopulated(t *testing.T) {
	h := newTestHarness(t, `"fs", "search", "git", "web"`)
	defer h.Shutdown()
	schemas := h.toolSchemas()
	names := map[string]bool{}
	for _, s := range schemas {
		names[s.Name] = true
		if s.Description == "" || len(s.InputSchema) == 0 {
			t.Errorf("tool %q missing description or schema", s.Name)
		}
	}
	for _, want := range []string{"Read", "Write", "Bash", "Grep", "Glob", "Ls", "WebFetch"} {
		if !names[want] {
			t.Errorf("missing %q in tool schemas", want)
		}
	}
}

func TestCreateSessionGivesEngineTheToolCatalog(t *testing.T) {
	h := newTestHarness(t, `"fs"`)
	defer h.Shutdown()
	e := h.Mux.EngineFor(mustSession(t, h, nil, "m"))
	if e == nil || len(e.Tools) == 0 || len(e.Tools) != len(h.toolSchemas()) {
		t.Fatal("engine missing registered tool schemas")
	}
}

func TestCreateSessionAfterShutdownRefused(t *testing.T) {
	h := newTestHarness(t, `"fs"`)
	mustNoErr(t, h.Shutdown())
	if _, err := h.CreateSession(h.Providers[0], "openrouter:test"); !errors.Is(err, ErrShutdown) {
		t.Errorf("CreateSession after Shutdown = %v, want ErrShutdown", err)
	}
	h.sessionMu.Lock()
	defer h.sessionMu.Unlock()
	if n := len(h.sessionRuns); n != 0 {
		t.Fatalf("%d session(s) registered after Shutdown", n)
	}
}

func TestCreateRacingShutdownLeavesNone(t *testing.T) {
	for range 20 {
		h := newTestHarness(t, `"fs"`)
		var wg sync.WaitGroup
		var mu sync.Mutex
		var bad error
		start := make(chan struct{})
		for range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, err := h.CreateSession(h.Providers[0], "openrouter:test"); err != nil && !errors.Is(err, ErrShutdown) {
					mu.Lock()
					bad = err
					mu.Unlock()
				}
			}()
		}
		close(start)
		_ = h.Shutdown()
		wg.Wait()
		mustNoErr(t, bad)
		h.sessionMu.Lock()
		n := len(h.sessionRuns)
		h.sessionMu.Unlock()
		if n != 0 {
			t.Fatalf("%d session(s) left after Shutdown", n)
		}
	}
}

func runFakeTurn(t *testing.T, events []provider.StreamEvent, prompt string) (*Harness, ids.SessionID, string) {
	t.Helper()
	h := newTestHarness(t, `"fs"`)
	t.Cleanup(func() { _ = h.Shutdown() })
	prov := &fakeProvider{scripts: [][]provider.StreamEvent{events}}
	h.Providers = []provider.Provider{prov}
	sess := mustSession(t, h, prov, "m")
	c := attachTestClient(t, h, sess)
	sub := c.Subscribe(t.Context())
	mustNoErr(t, c.Send(context.Background(), control.SendInput{SessionID: sess, Content: engine.SimpleInput(prompt)}))
	var out strings.Builder
	for deadline := time.After(3 * time.Second); ; {
		select {
		case env := <-sub:
			ev, _ := control.DecodeEvent(env)
			switch v := ev.(type) {
			case control.TextDelta:
				out.WriteString(v.Text)
			case control.TurnEnded:
				return h, sess, out.String()
			}
		case <-deadline:
			t.Fatal("timeout")
		}
	}
}

func TestE2E_TextOnlyTurn(t *testing.T) {
	_, _, text := runFakeTurn(t, []provider.StreamEvent{
		{Kind: provider.KindTextDelta, Text: "Hello, "},
		{Kind: provider.KindTextDelta, Text: "world."},
		{Kind: provider.KindStop, FinishReason: "stop"},
	}, "hi")
	if text != "Hello, world." {
		t.Errorf("text = %q, want %q", text, "Hello, world.")
	}
}

func TestE2E_PersistsToSessionLog(t *testing.T) {
	h, sess, _ := runFakeTurn(t, []provider.StreamEvent{
		{Kind: provider.KindTextDelta, Text: "persisted"},
		{Kind: provider.KindStop, FinishReason: "stop"},
	}, "write something")
	for deadline := time.After(5 * time.Second); ; {
		if hasEventKind(readAllStored(t, h, sess), "TextDelta") {
			return
		}
		select {
		case <-deadline:
			t.Fatal("TextDelta not persisted within 5s")
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func hasEventKind(events []control.EventEnvelope, kind string) bool {
	for _, e := range events {
		if e.Kind == kind {
			return true
		}
	}
	return false
}

func TestFrameworkRootDoesNotImportHarness(t *testing.T) {
	const root = "github.com/DonaldMurillo/gofastr/framework"
	const prefix = "github.com/DonaldMurillo/gofastr/framework/experimental/harness"
	out, err := exec.Command("go", "list", "-deps", root).CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps %s: %v\n%s", root, err, out)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if pkg := strings.TrimSpace(line); strings.HasPrefix(pkg, prefix) {
			t.Errorf("framework root depends on experimental harness package %q", pkg)
		}
	}
}

func withSlowStore(t *testing.T, store *slowStore, n int) *Harness {
	t.Helper()
	h := newTestHarness(t, `"fs"`)
	_ = h.Sessions.Close()
	h.Sessions = store
	mustSession(t, h, h.Providers[0], "openrouter:test")
	publishN(t, h, n)
	return h
}

func TestShutdownPersistsQueuedEvents(t *testing.T) {
	store := &slowStore{delay: 5 * time.Millisecond}
	mustNoErr(t, withSlowStore(t, store, 20).Shutdown())
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.saved != 20 || store.lateErr {
		t.Fatalf("saved %d of 20 (lateErr=%v)", store.saved, store.lateErr)
	}
}

func TestShutdownReturnsStoreErrors(t *testing.T) {
	boom := errors.New("disk full")
	if err := withSlowStore(t, &slowStore{fail: boom}, 3).Shutdown(); !errors.Is(err, boom) {
		t.Fatalf("Shutdown error = %v, want %v", err, boom)
	}
}

func TestShutdownDrainIsBounded(t *testing.T) {
	prev := shutdownDrainTimeout
	shutdownDrainTimeout = 100 * time.Millisecond
	t.Cleanup(func() { shutdownDrainTimeout = prev })
	h := withSlowStore(t, &slowStore{delay: time.Hour}, 2)
	start := time.Now()
	if err := h.Shutdown(); time.Since(start) > 2*time.Second || err == nil {
		t.Fatalf("Shutdown took %s, err=%v", time.Since(start), err)
	}
}

func TestShutdownReleasesSessions(t *testing.T) {
	h := newTestHarness(t, `"fs"`)
	baseline := waitGoroutinesSettle(0, time.Second)
	for range 8 {
		mustSession(t, h, h.Providers[0], "openrouter:test")
	}
	if got := runtime.NumGoroutine(); got <= baseline {
		t.Fatalf("goroutines did not rise: baseline=%d got=%d", baseline, got)
	}
	mustNoErr(t, h.Shutdown())
	if settled := waitGoroutinesSettle(baseline+2, 2*time.Second); settled > baseline+2 {
		t.Errorf("goroutine leak after Shutdown: baseline=%d settled=%d", baseline, settled)
	}
}

func TestShutdownUnregistersEngines(t *testing.T) {
	h := newTestHarness(t, `"fs"`)
	sess := mustSession(t, h, h.Providers[0], "openrouter:test")
	if h.Mux.EngineFor(sess) == nil {
		t.Fatal("engine not registered")
	}
	mustNoErr(t, h.Shutdown())
	if h.Mux.EngineFor(sess) != nil {
		t.Error("engine still registered after Shutdown")
	}
}

func TestSubAgentEventsPersisted(t *testing.T) {
	h := newTestHarness(t, `"fs"`)
	defer func() { _ = h.Shutdown() }()
	sess := mustSession(t, h, h.Providers[0], "openrouter:test")
	sub := engine.NewSubBus(h.Mux.EngineFor(sess).Bus, "client_sub")
	defer sub.Close()
	_, err := sub.Publish(control.ToolCallStarted{Tool: "Bash"}, "")
	mustNoErr(t, err)
	if got := waitStored(t, h, sess, 1); got[0].Kind != "ToolCallStarted" || got[0].SubAgent != "client_sub" {
		t.Fatalf("stored %+v, want tagged sub-agent call", got[0])
	}
}

func TestSessionBusReplaysFromLog(t *testing.T) {
	h := newTestHarness(t, `"fs"`)
	defer func() { _ = h.Shutdown() }()
	sess := mustSession(t, h, h.Providers[0], "openrouter:test")
	bus := h.Mux.EngineFor(sess).Bus
	const n = 1100
	for range n {
		_, err := bus.Publish(control.TextDelta{Text: "x"}, "")
		mustNoErr(t, err)
	}
	waitStored(t, h, sess, n)
	if backlog := bus.Backlog(context.Background(), 0, 0); len(backlog) != n || backlog[0].ID != 1 {
		t.Fatalf("backlog has %d events starting %d, want %d from id 1", len(backlog), backlog[0].ID, n)
	}
}

func TestAppendEventPanicBecomesError(t *testing.T) {
	h := &Harness{Sessions: panicStore{}}
	if err := h.appendEventGuarded(context.Background(), control.EventEnvelope{}); err == nil {
		t.Fatal("panicking AppendEvent returned nil")
	}
}
