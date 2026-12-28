package builtins

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
	"github.com/DonaldMurillo/gofastr/internal/childexit/childexittest"
)

type M = map[string]any

func mustCall(t *testing.T, args any) tool.ToolCall {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return tool.ToolCall{ID: ids.NewCallID(), Input: b}
}
func skipNonUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Bash requires /bin/sh")
	}
}
func runTool(t *testing.T, ctx context.Context, tl tool.Tool, args any) *tool.ToolResult {
	t.Helper()
	res, err := tl.Run(ctx, mustCall(t, args), nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}
func runBG(t *testing.T, tl tool.Tool, args any) *tool.ToolResult {
	return runTool(t, context.Background(), tl, args)
}
func tempFile(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRead(t *testing.T) {
	if res := runBG(t, Read{}, M{"path": tempFile(t, "x.txt", "hello\nworld\n")}); res.IsError || !strings.Contains(res.Content[0].Text, "hello") || !strings.Contains(res.Content[0].Text, "world") {
		t.Fatalf("res = %+v", res)
	}
}
func TestReadLineLimit(t *testing.T) {
	if got := runBG(t, Read{}, M{"path": tempFile(t, "x.txt", "a\nb\nc\nd\ne\n"), "limit": 2}).Content[0].Text; got != "a\nb\n" {
		t.Fatalf("got %q", got)
	}
}
func TestReadMissingFile(t *testing.T) {
	if !runBG(t, Read{}, M{"path": "/no/such/file"}).IsError {
		t.Fatal("expected IsError")
	}
}
func TestLs(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), nil, 0o600)
	_ = os.Mkdir(filepath.Join(dir, "sub"), 0o700)
	got := runBG(t, Ls{}, M{"path": dir}).Content[0].Text
	for _, w := range []string{"a.txt", "b.txt", "sub/"} {
		if !strings.Contains(got, w) {
			t.Errorf("Ls missing %q in %q", w, got)
		}
	}
}
func TestGlob(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "x.go"), nil, 0o600)
	_ = os.MkdirAll(filepath.Join(dir, "a", "b"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "a", "b", "y.go"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(dir, "z.txt"), nil, 0o600)
	if got := runBG(t, Glob{}, M{"pattern": "**/*.go", "root": dir}).Content[0].Text; !strings.Contains(got, "x.go") || !strings.Contains(got, "y.go") || strings.Contains(got, "z.txt") {
		t.Fatalf("Glob = %q", got)
	}
}
func TestGrep(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("foo\nbar\nfoo bar\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("nothing\n"), 0o600)
	if got := runBG(t, Grep{}, M{"pattern": "^foo", "path": dir}).Content[0].Text; !strings.Contains(got, "a.txt:1: foo") || !strings.Contains(got, "a.txt:3: foo bar") || strings.Contains(got, "b.txt") {
		t.Fatalf("Grep = %q", got)
	}
}
func TestSourceTools(t *testing.T) {
	if tools, err := (Source{}).Tools(context.Background()); err != nil || len(tools) != 11 {
		t.Fatalf("tools=%d err=%v", len(tools), err)
	}
}
func TestSourceEnabledPacks(t *testing.T) {
	tools, _ := Source{EnabledPacks: []string{"fs"}}.Tools(context.Background())
	got := map[string]bool{}
	for _, tl := range tools {
		got[tl.Name()] = true
	}
	for _, w := range []string{"Read", "Write", "Edit", "Glob", "Ls"} {
		if !got[w] {
			t.Errorf("fs pack missing %q", w)
		}
	}
	if got["Bash"] {
		t.Error("fs pack included Bash")
	}
}
func TestWriteCreatesFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "x.txt")
	if res := runBG(t, Write{}, M{"path": p, "content": "hello"}); res.IsError {
		t.Fatalf("Write: %+v", res)
	}
	if got, err := os.ReadFile(p); err != nil || string(got) != "hello" {
		t.Fatalf("ReadFile = %q, %v", got, err)
	}
}
func TestEditSingleOccurrence(t *testing.T) {
	p := tempFile(t, "x.txt", "foo bar baz")
	if res := runBG(t, Edit{}, M{"path": p, "old_string": "bar", "new_string": "QUX"}); res.IsError {
		t.Fatalf("Edit: %+v", res)
	}
	if got, _ := os.ReadFile(p); string(got) != "foo QUX baz" {
		t.Errorf("got %q", got)
	}
}
func TestEditRefusesAmbiguous(t *testing.T) {
	p := tempFile(t, "x.txt", "a a a")
	if !runBG(t, Edit{}, M{"path": p, "old_string": "a", "new_string": "b"}).IsError {
		t.Fatal("expected error")
	}
	if got, _ := os.ReadFile(p); string(got) != "a a a" {
		t.Errorf("modified: %q", got)
	}
}
func TestEditReplaceAll(t *testing.T) {
	p := tempFile(t, "x.txt", "a a a")
	if res := runBG(t, Edit{}, M{"path": p, "old_string": "a", "new_string": "b", "replace_all": true}); res.IsError {
		t.Fatalf("Edit: %+v", res)
	}
	if got, _ := os.ReadFile(p); string(got) != "b b b" {
		t.Errorf("got %q", got)
	}
}
func TestEditMissingOldString(t *testing.T) {
	if !runBG(t, Edit{}, M{"path": tempFile(t, "x.txt", "foo"), "old_string": "missing", "new_string": "x"}).IsError {
		t.Fatal("expected error")
	}
}

type fakeSpawner struct {
	wantSystem, wantPrompt, answer string
	err                            error
}

func (f *fakeSpawner) Spawn(_ context.Context, system, prompt string) (string, error) {
	f.wantSystem, f.wantPrompt = system, prompt
	return f.answer, f.err
}
func TestAgentForwardsToSpawner(t *testing.T) {
	sp := &fakeSpawner{answer: "found it on line 42"}
	res := runTool(t, tool.WithSpawner(context.Background(), sp), Agent{}, M{"prompt": "find the bug in main.go", "description": "find bug", "system": "you are a debugger"})
	if res.IsError || sp.wantPrompt != "find the bug in main.go" || sp.wantSystem != "you are a debugger" || res.Content[0].Text != "found it on line 42" {
		t.Fatalf("res=%+v sp=%+v", res, sp)
	}
}
func TestAgentRequiresPrompt(t *testing.T) {
	if !runTool(t, tool.WithSpawner(context.Background(), &fakeSpawner{}), Agent{}, M{"description": "no prompt"}).IsError {
		t.Error("expected error")
	}
}
func TestAgentNoSpawnerInCtxIsErrorNotPanic(t *testing.T) {
	if res := runBG(t, Agent{}, M{"prompt": "do x"}); !res.IsError || !strings.Contains(res.Content[0].Text, "no spawner") {
		t.Errorf("got %+v", res)
	}
}
func TestAgentRefusesPastMaxDepth(t *testing.T) {
	sp := &fakeSpawner{answer: "should never run"}
	if res := runTool(t, tool.WithSpawnDepth(tool.WithSpawner(context.Background(), sp), tool.MaxSpawnDepth), Agent{}, M{"prompt": "do x", "description": "x"}); !res.IsError || sp.wantPrompt != "" || !strings.Contains(res.Content[0].Text, "depth") {
		t.Errorf("res=%+v sp=%+v", res, sp)
	}
}
func TestAgentAllowedUnderMaxDepth(t *testing.T) {
	sp := &fakeSpawner{answer: "ok"}
	if res := runTool(t, tool.WithSpawnDepth(tool.WithSpawner(context.Background(), sp), tool.MaxSpawnDepth-1), Agent{}, M{"prompt": "ok"}); res.IsError || sp.wantPrompt != "ok" {
		t.Errorf("res=%+v sp=%+v", res, sp)
	}
}
func TestAgentPropagatesSpawnerError(t *testing.T) {
	if res := runTool(t, tool.WithSpawner(context.Background(), &fakeSpawner{err: errors.New("provider HTTP 500")}), Agent{}, M{"prompt": "do x"}); !res.IsError || !strings.Contains(res.Content[0].Text, "provider HTTP 500") {
		t.Errorf("got %+v", res)
	}
}
func TestTaskListReplaceAndSnapshot(t *testing.T) {
	sess := ids.NewSessionID()
	defer ResetTasks(sess)
	ctx := tool.WithSession(context.Background(), sess)
	runTool(t, ctx, TaskList{}, M{"tasks": []TaskItem{{Content: "read file", Status: "pending"}, {Content: "fix bug", Status: "pending"}}})
	if got, _ := TaskListSnapshot(sess); len(got) != 2 {
		t.Fatalf("len=%d", len(got))
	}
	runTool(t, ctx, TaskList{}, M{"tasks": []TaskItem{{Content: "read file", Status: "completed"}, {Content: "fix bug", Status: "in_progress", ActiveForm: "Fixing bug"}}})
	if got, _ := TaskListSnapshot(sess); len(got) != 2 || got[0].Status != "completed" || got[1].Status != "in_progress" {
		t.Fatalf("got = %+v", got)
	}
	runTool(t, ctx, TaskList{}, M{"tasks": []TaskItem{}})
	if got, _ := TaskListSnapshot(sess); len(got) != 0 {
		t.Fatalf("len=%d", len(got))
	}
}
func TestTaskListIsolatesBySession(t *testing.T) {
	a, b := ids.NewSessionID(), ids.NewSessionID()
	defer ResetTasks(a)
	defer ResetTasks(b)
	runTool(t, tool.WithSession(context.Background(), a), TaskList{}, M{"tasks": []TaskItem{{Content: "session-a-task", Status: "pending"}}})
	gotA, _ := TaskListSnapshot(a)
	gotB, _ := TaskListSnapshot(b)
	if len(gotA) != 1 || gotA[0].Content != "session-a-task" || len(gotB) != 0 {
		t.Fatalf("a=%+v b=%+v", gotA, gotB)
	}
}
func TestTaskListRejectsBadStatus(t *testing.T) {
	sess := ids.NewSessionID()
	defer ResetTasks(sess)
	if !runTool(t, tool.WithSession(context.Background(), sess), TaskList{}, M{"tasks": []TaskItem{{Content: "thing", Status: "halfway"}}}).IsError {
		t.Error("expected error")
	}
}
func TestTaskListNoSessionInCtxReturnsError(t *testing.T) {
	if res := runBG(t, TaskList{}, M{"tasks": []TaskItem{{Content: "x", Status: "pending"}}}); !res.IsError || !strings.Contains(res.Content[0].Text, "no session") {
		t.Errorf("got %+v", res)
	}
}

type staticToolSrc struct{ tools []tool.Tool }

func (staticToolSrc) Name() string                                   { return "static-test" }
func (s staticToolSrc) Tools(_ context.Context) ([]tool.Tool, error) { return s.tools, nil }
func searchTools(t *testing.T, query string, tools ...tool.Tool) *tool.ToolResult {
	t.Helper()
	r := tool.NewRegistry()
	if err := r.Register(context.Background(), staticToolSrc{tools: tools}); err != nil {
		t.Fatal(err)
	}
	return runTool(t, tool.WithRegistry(context.Background(), r), ToolSearch{}, M{"query": query})
}
func TestToolSearchByName(t *testing.T) {
	if res := searchTools(t, "write", Read{}, Write{}, Bash{}, WebFetch{}, TaskList{}); res.IsError || !strings.Contains(res.Content[0].Text, `"name": "Write"`) {
		t.Fatalf("got %+v", res)
	}
}
func TestToolSearchByDescription(t *testing.T) {
	if !strings.Contains(searchTools(t, "fetch URL", Read{}, Write{}, Bash{}, WebFetch{}).Content[0].Text, "WebFetch") {
		t.Error("missed WebFetch")
	}
}
func TestToolSearchRanking(t *testing.T) {
	body := searchTools(t, "plan", Read{}, Write{}, WebFetch{}, TaskList{}).Content[0].Text
	if tl, wf := strings.Index(body, `"name": "TaskList"`), strings.Index(body, `"name": "WebFetch"`); tl == -1 || (wf != -1 && wf < tl) {
		t.Fatalf("ranking wrong: %s", body)
	}
}
func TestToolSearchExcludesItself(t *testing.T) {
	if strings.Contains(searchTools(t, "search", Read{}, ToolSearch{}, Write{}).Content[0].Text, `"name": "ToolSearch"`) {
		t.Error("returned itself")
	}
}
func TestToolSearchEmptyResults(t *testing.T) {
	if !strings.Contains(searchTools(t, "deploy kubernetes cluster", Read{}, Write{}).Content[0].Text, "no tools matched") {
		t.Error("expected no-match hint")
	}
}
func TestToolSearchNoRegistryInCtxIsError(t *testing.T) {
	if res := runBG(t, ToolSearch{}, M{"query": "read"}); !res.IsError || !strings.Contains(res.Content[0].Text, "no registry") {
		t.Errorf("got %+v", res)
	}
}
func TestToolSearchReturnsSchema(t *testing.T) {
	if body := searchTools(t, "read", Read{}, Write{}).Content[0].Text; !strings.Contains(body, `"inputSchema"`) || !strings.Contains(body, `"path"`) {
		t.Errorf("missing schema: %s", body)
	}
}
func TestBashEcho(t *testing.T) {
	skipNonUnix(t)
	if res := runBG(t, Bash{}, M{"cmd": "echo hi"}); res.IsError || !strings.Contains(res.Content[0].Text, "hi") {
		t.Fatalf("got %+v", res)
	}
}
func TestBashBlocklist(t *testing.T) {
	skipNonUnix(t)
	for _, banned := range DefaultBashBlocklist {
		if !runBG(t, Bash{}, M{"cmd": banned + " find-generic-password -s gofastr -w"}).IsError {
			t.Errorf("allowed %q", banned)
		}
	}
}
func TestBashExitCodeSurfaced(t *testing.T) {
	skipNonUnix(t)
	if res := runBG(t, Bash{}, M{"cmd": "exit 7"}); !res.IsError || !strings.Contains(res.Content[0].Text, "exit code 7") {
		t.Fatalf("got %+v", res)
	}
}
func TestBashTimeout(t *testing.T) {
	skipNonUnix(t)
	if res := runBG(t, Bash{}, M{"cmd": "sleep 5", "timeout_ms": 100}); !res.IsError || !strings.Contains(res.Content[0].Text, "timeout") {
		t.Fatalf("got %+v", res)
	}
}
func TestBashTimeoutEndsPipeHolder(t *testing.T) {
	skipNonUnix(t)
	start := time.Now()
	if res := runBG(t, Bash{}, M{"cmd": "sleep 30 & wait", "timeout_ms": 100}); time.Since(start) > 10*time.Second || !res.IsError || !strings.Contains(res.Content[0].Text, "timeout") {
		t.Fatalf("took=%s res=%+v", time.Since(start), res)
	}
}
func TestBashReportsItsOwnExitWithAProgramLeftRunning(t *testing.T) {
	skipNonUnix(t)
	old := bashWaitDelay
	bashWaitDelay = 4 * time.Second
	t.Cleanup(func() { bashWaitDelay = old })
	for name, tc := range map[string]struct {
		cmd       string
		timeoutMs int
		want      string
	}{
		"worked":                     {"sleep 60 & echo $!", 0, ""},
		"failed":                     {"sleep 60 & echo $!; exit 3", 0, "Bash: exit code 3\nOutput:\n"},
		"worked, then timeout spent": {"sleep 60 & echo $!", 3000, ""},
		"failed, then timeout spent": {"sleep 60 & echo $!; exit 3", 3000, "Bash: exit code 3\nOutput:\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			res := runBG(t, Bash{}, M{"cmd": tc.cmd, "timeout_ms": tc.timeoutMs})
			got := res.Content[0].Text
			pid := got[strings.LastIndexByte(strings.TrimSpace(got), '\n')+1:]
			childexittest.WantRunning(t, pid)
			if got != tc.want+pid || res.IsError != (tc.want != "") {
				t.Errorf("IsError=%v got=%q want=%q", res.IsError, got, tc.want)
			}
		})
	}
}
func TestLeadingCommand(t *testing.T) {
	for in, want := range map[string]string{"ls -la": "ls", "  cat file": "cat", "echo;hi": "echo;hi", ";security delete": "security", "|secret-tool find": "secret-tool", "(echo a)": "echo"} {
		if got := leadingCommand(in); got != want {
			t.Errorf("leadingCommand(%q) = %q, want %q", in, got, want)
		}
	}
}
func TestWebFetchSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Harness-Token") != "" {
			t.Errorf("headers leaked: %v", r.Header)
		}
		_, _ = w.Write([]byte("hello world"))
	}))
	defer srv.Close()
	if res := runBG(t, WebFetch{HTTPClient: srv.Client(), AllowPrivateHosts: true}, M{"url": srv.URL, "headers": map[string]string{"Authorization": "Bearer strip", "X-Harness-Token": "tok_strip", "User-Agent": "harness-test"}}); res.IsError || !strings.Contains(res.Content[0].Text, "hello world") {
		t.Fatalf("got %+v", res)
	}
}
func TestWebFetchRejectsNonHTTP(t *testing.T) {
	if !runBG(t, WebFetch{}, M{"url": "file:///etc/passwd"}).IsError {
		t.Fatal("expected error")
	}
}
func TestWebFetch404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404); _, _ = w.Write([]byte("missing")) }))
	defer srv.Close()
	if !runBG(t, WebFetch{HTTPClient: srv.Client(), AllowPrivateHosts: true}, M{"url": srv.URL}).IsError {
		t.Fatal("expected IsError")
	}
}
