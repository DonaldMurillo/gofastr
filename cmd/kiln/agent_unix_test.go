//go:build unix

package main

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"github.com/DonaldMurillo/gofastr/internal/procgroup"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
)

func startWatcherForTest(t *testing.T, store *AdapterStore) (*live.Live, *protocol.Tools) {
	t.Helper()
	l := newTestLive(t)
	tools := protocol.New(l)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		runAgentWatcher(ctx, log.New(io.Discard, "", 0), l, tools, store, ":1")
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return l, tools
}

func appendingAdapter(name, logFile string) Adapter {
	return Adapter{Name: name, BuildArgs: func(string) []string {
		return []string{"/bin/sh", "-c", "echo " + name + " >> \"" + logFile + "\""}
	}}
}

func sendUntil(t *testing.T, tools *protocol.Tools, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		_ = tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: "build"})
		time.Sleep(50 * time.Millisecond)
	}
}

func ranAdapters(logFile string) string {
	raw, _ := os.ReadFile(logFile)
	return string(raw)
}

func readPIDFile(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	return pid
}

func groupTurn(t *testing.T, bgRedirect, body string, cancelAfterStart bool) (int, time.Duration) {
	t.Helper()
	l := newEphemeralLive(t, "kiln-agent-group")
	dir := t.TempDir()
	pidFile, script := filepath.Join(dir, "bg.pid"), filepath.Join(dir, "adapter.sh")
	src := "sleep 300 " + bgRedirect + " &\necho $! > \"" + pidFile + "\"\n" + body + "\n"
	if err := os.WriteFile(script, []byte(src), 0o700); err != nil {
		t.Fatal(err)
	}
	adapter := Adapter{Name: "group", BuildArgs: func(string) []string { return []string{"/bin/sh", script} }}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		runOneAgentTurn(ctx, log.New(io.Discard, "", 0), protocol.New(l), adapter, "http://127.0.0.1:1", "hi")
		close(done)
	}()

	var pid int
	for deadline := time.Now().Add(5 * time.Second); pid == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		pid = readPIDFile(pidFile)
	}
	if pid == 0 {
		t.Fatal("adapter never started background child")
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	start := time.Now()
	if cancelAfterStart {
		cancel()
	}
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("turn never returned")
	}
	return pid, time.Since(start)
}

func gone(pid int) bool {
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
	}
	return false
}

func startServeProc(t *testing.T, script string) *serveProc {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return watchServe(cmd)
}

func stopWithin(t *testing.T, p *serveProc, grace, limit time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { p.stop(grace); close(done) }()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("stop did not return within %v", limit)
	}
}

// --- Watcher, ACP skip, and shutdown ---

func hasPrompt(mu *sync.Mutex, prompts *[]string, want string) bool {
	mu.Lock()
	defer mu.Unlock()
	for _, p := range *prompts {
		if strings.Contains(p, want) {
			return true
		}
	}
	return false
}

func TestWatcherSkipsACPMessages(t *testing.T) {
	var mu sync.Mutex
	var prompts []string
	seen := func(want string) bool { return hasPrompt(&mu, &prompts, want) }
	store := NewAdapterStore(Adapter{Name: "record", BuildArgs: func(text string) []string {
		mu.Lock()
		prompts = append(prompts, text)
		mu.Unlock()
		return []string{"/bin/true"}
	}})
	_, tools := startWatcherForTest(t, store)
	chat := func(text, session string) {
		t.Helper()
		if res := tools.Chat(context.Background(), protocol.ChatArgs{Role: "user", Text: text, ACPSession: session}); !res.OK {
			t.Fatalf("chat %q: %s", text, res.Error)
		}
	}
	waitFor := func(want string, resend func()) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !seen(want); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("watcher never ran %q", want)
			}
			if resend != nil {
				resend()
			}
		}
	}
	waitFor("panel-warm", func() { chat("panel-warm", "") })
	chat("acp-refused", "acp-session-1")
	chat("panel-after", "")
	waitFor("panel-after", nil)
	if seen("acp-refused") {
		t.Fatal("chat watcher ran an ACP session's prompt")
	}
}

func TestWatcherWaitsForTurnOnShutdown(t *testing.T) {
	l := newTestLive(t)
	tools := protocol.New(l)
	dir := t.TempDir()
	pidFile, script := filepath.Join(dir, "adapter.pid"), filepath.Join(dir, "adapter.sh")
	if err := os.WriteFile(script, []byte("echo $$ > \""+pidFile+"\"\nexec sleep 300\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	store := NewAdapterStore(Adapter{Name: "slow", BuildArgs: func(string) []string { return []string{"/bin/sh", script} }})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		runAgentWatcher(ctx, log.New(io.Discard, "", 0), l, tools, store, ":1")
		close(done)
	}()

	var pid int
	for deadline := time.Now().Add(5 * time.Second); pid == 0; {
		if time.Now().After(deadline) {
			t.Fatal("adapter never started")
		}
		_ = tools.Chat(ctx, protocol.ChatArgs{Role: "user", Text: "build"})
		time.Sleep(50 * time.Millisecond)
		pid = readPIDFile(pidFile)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	cancel()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("watcher never returned after cancel")
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("adapter %d survived watcher return: %v", pid, err)
	}
}

func TestWatcherJournalsATurnSummary(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "ran.log")
	l, tools := startWatcherForTest(t, NewAdapterStore(appendingAdapter("a", logFile)))
	summarised := func() bool {
		found := false
		l.ReadSession(func(s *journal.Session) {
			for _, e := range s.Chat {
				if e.Kind == journal.KindChatAssistant && e.Message != nil && strings.HasPrefix(e.Message.Text, "[· no tools used · ") {
					found = true
				}
			}
		})
		return found
	}
	sendUntil(t, tools, "a journaled turn summary", summarised)
}

func TestWatcherReadsTheAdapterPerMessage(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "ran.log")
	store := NewAdapterStore(appendingAdapter("a", logFile))
	_, tools := startWatcherForTest(t, store)
	sendUntil(t, tools, "first adapter", func() bool { return strings.Contains(ranAdapters(logFile), "a") })
	store.Set(appendingAdapter("b", logFile))
	sendUntil(t, tools, "switched adapter", func() bool { return strings.Contains(ranAdapters(logFile), "b") })
}

// --- Process groups & serveProc ---

func TestAgentTurnCancelKillsGroup(t *testing.T) {
	if pid, _ := groupTurn(t, ">/dev/null 2>&1", "exec sleep 300", true); !gone(pid) {
		t.Fatalf("background child %d survived cancelled turn", pid)
	}
}

func TestAgentTurnCancelIsPrompt(t *testing.T) {
	old := agentTurnWaitDelay
	agentTurnWaitDelay = 10 * time.Second
	t.Cleanup(func() { agentTurnWaitDelay = old })
	if _, took := groupTurn(t, "", "exec sleep 300", true); took > 3*time.Second {
		t.Fatalf("cancelled turn took %v, want well under %v", took, agentTurnWaitDelay)
	}
}

func TestAgentTurnEndKillsGroup(t *testing.T) {
	if pid, _ := groupTurn(t, ">/dev/null 2>&1", "exit 0", false); !gone(pid) {
		t.Fatalf("background child %d outlived turn", pid)
	}
}

func TestAgentTurnUsesHeldGroup(t *testing.T) {
	idsFile := filepath.Join(t.TempDir(), "group.ids")
	pid, _ := groupTurn(t, ">/dev/null 2>&1", "ps -o pgid= -p $$ > '"+idsFile+"'; echo $$ >> '"+idsFile+"'; exit 0", false)
	if !gone(pid) {
		t.Fatalf("background child %d outlived turn", pid)
	}
	raw, err := os.ReadFile(idsFile)
	if err != nil {
		t.Fatal(err)
	}
	ids := strings.Fields(string(raw))
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatalf("unexpected group/child IDs %q", raw)
	}
	pgid, err := strconv.Atoi(ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("group holder %d survived cleanup: %v", pgid, err)
	}
}

func TestAgentTurnDirReportsCreateFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing-parent", "adapter")
	got, err := agentTurnDir(dir)
	var pathErr *os.PathError
	if got != "" || !errors.As(err, &pathErr) || pathErr.Op != "mkdir" || pathErr.Path != dir {
		t.Fatalf("agentTurnDir = %q, %v; want mkdir PathError", got, err)
	}
	if _, err := os.Stat(filepath.Dir(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed creation changed missing parent: %v", err)
	}
}

func TestAgentTurnWithAProgramLeftRunningIsNoError(t *testing.T) {
	l := newEphemeralLive(t, "kiln-agent-left-running")
	for exit, want := range map[string]string{"0": "", "3": "(agent error: exit status 3)"} {
		adapter := Adapter{
			Name:      "left-running",
			BuildArgs: func(string) []string { return []string{"/bin/sh", "-c", "sleep 60 & exit " + exit} },
		}
		var before int
		l.ReadSession(func(sess *journal.Session) { before = len(sess.Chat) })
		runOneAgentTurn(context.Background(), log.New(io.Discard, "", 0), protocol.New(l), adapter, "http://127.0.0.1:1", "hi")
		if got := sessionChatText(l, before); got != want {
			t.Errorf("exit %s said %q, want %q", exit, got, want)
		}
	}
}

func TestAgentTurnGroupFailureReportsError(t *testing.T) {
	prev := newAgentProcGroup
	newAgentProcGroup = func() (*procgroup.Group, error) { return nil, errors.New("fork limit reached") }
	t.Cleanup(func() { newAgentProcGroup = prev })

	l := newEphemeralLive(t, "kiln-agent-group-fail")
	marker := filepath.Join(t.TempDir(), "ran")
	adapter := Adapter{
		Name:      "group-fail",
		BuildArgs: func(string) []string { return []string{"/bin/sh", "-c", "touch '" + marker + "'"} },
	}
	runOneAgentTurn(context.Background(), log.New(io.Discard, "", 0), protocol.New(l), adapter, "http://127.0.0.1:1", "hi")
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("adapter started despite process-group failure: %v", err)
	}
	if !strings.Contains(sessionChatText(l, 0), "(agent error: process group: fork limit reached)") {
		t.Fatal("process-group failure was not journaled")
	}
}

func TestServeExitBeforeReadyStops(t *testing.T) {
	p := startServeProc(t, "exit 1")
	select {
	case <-p.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("exited never closed")
	}
	stopWithin(t, p, 50*time.Millisecond, 5*time.Second)
}

func TestServeStopTerminates(t *testing.T) {
	stopWithin(t, startServeProc(t, "exec sleep 30"), 5*time.Second, 4*time.Second)
}

func TestServeStopKillsAfterGrace(t *testing.T) {
	p := startServeProc(t, "trap '' TERM; while :; do sleep 0.05; done")
	time.Sleep(100 * time.Millisecond)
	stopWithin(t, p, 100*time.Millisecond, 5*time.Second)
	select {
	case <-p.exited:
	default:
		t.Fatal("stop returned with child still running")
	}
}
