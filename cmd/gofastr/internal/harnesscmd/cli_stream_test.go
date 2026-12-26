package harnesscmd

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	xharness "github.com/DonaldMurillo/gofastr/framework/experimental/harness"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/profile"
)

type cannedModel struct{ answers []string }

func (m *cannedModel) RoundTrip(req *http.Request) (*http.Response, error) {
	answer, status := "", http.StatusUnauthorized
	if len(m.answers) > 0 {
		answer, m.answers = m.answers[0], m.answers[1:]
	}
	if answer != "" {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Request: req, Body: io.NopCloser(strings.NewReader(answer))}, nil
}

type modelFunc func(*http.Request) (*http.Response, error)

func (f modelFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

const (
	refused = ""
	cutOff  = `data: {"choices":[{"delta":{"content":"half an ans"}}]}` + "\n\n"
)

func says(text string) string {
	return `data: {"choices":[{"delta":{"content":"` + text + `"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
}

func harnessRun(t *testing.T, args []string, answers ...string) (code int, stdout, stderr string) {
	t.Helper()
	home := credsHome(t)
	t.Setenv("ZAI_API_KEY", "test-key")
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Chdir(home)
	saved := http.DefaultTransport
	http.DefaultTransport = &cannedModel{answers: answers}
	t.Cleanup(func() { http.DefaultTransport = saved })
	stdout = clitest.CovT_capStdout(t, func() {
		stderr = clitest.CovT_capStderr(t, func() { code = clitest.CovT_capExit(t, func() { RunHarness(args) }) })
	})
	return code, stdout, stderr
}

func covT_env(t *testing.T, e control.Event) control.EventEnvelope {
	t.Helper()
	env, err := control.EncodeEvent(1, e, ids.NewSessionID(), ids.NewClientID(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func streamEvents(t *testing.T, evs ...control.Event) (stdout, stderr string) {
	t.Helper()
	ch := make(chan control.EventEnvelope, len(evs))
	for _, e := range evs {
		ch <- covT_env(t, e)
	}
	close(ch)
	stderr = clitest.CovT_capStderr(t, func() { stdout = clitest.CovT_capStdout(t, func() { streamOneTurn(ch) }) })
	return stdout, stderr
}

func TestREPLTranscriptScrubTerminal(t *testing.T) {
	clean, _ := streamEvents(t, control.TextDelta{Text: "Hello world 100%"}, control.TurnEnded{})
	if !strings.Contains(clean, "Hello world 100%") {
		t.Fatalf("fixture check: clean transcript text was dropped: %q", clean)
	}
	for _, shape := range []struct{ name, payload string }{
		{"osc52 clipboard via ESC", "\x1b]52;c;aG90IGNsaXBib2FyZA==\x07"},
		{"csi-8bit alt screen", "\u009b?1049h"},
		{"rlo display reorder", "safe;\u202E;rm -rf ~"},
		{"zero-width smuggle", "ap\u200Bprove\uFEFF"},
	} {
		out, _ := streamEvents(t, control.TextDelta{Text: shape.payload}, control.TurnEnded{})
		for _, bad := range []rune{'\x1b', '\u009b', '\u009d', '\u202E', '\u200B', '\uFEFF'} {
			if strings.ContainsRune(out, bad) {
				t.Errorf("SECURITY: [injection] %s: hostile rune %#04x reached terminal via streamOneTurn", shape.name, bad)
			}
		}
	}
}

func TestStreamOneTurnTextThenEnd(t *testing.T) {
	if out, _ := streamEvents(t, control.TextDelta{Text: "hello"}, control.TurnEnded{}); !strings.Contains(out, "hello") {
		t.Fatalf("expected streamed text, got %q", out)
	}
}

func TestStreamOneTurnErrorEvent(t *testing.T) {
	out, errOut := streamEvents(t, control.Error{Reason: "boom", Message: "bad"}, control.TextDelta{Text: "after-error"})
	if !strings.Contains(errOut, "[error]") || !strings.Contains(errOut, "bad") {
		t.Fatalf("error event should be reported on stderr, got %q", errOut)
	}
	if strings.Contains(out, "after-error") {
		t.Fatalf("turn should end at error, kept streaming: %q", out)
	}
}

func TestIsTTY(t *testing.T) {
	if isTTY(nil) {
		t.Fatal("nil file is not a tty")
	}
	f, err := os.CreateTemp(t.TempDir(), "x")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isTTY(f) {
		t.Fatal("temp file should not be a tty")
	}
}

func readDailyLog(t *testing.T, dir string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "log", "harness-*.log"))
	if len(files) != 1 {
		t.Fatalf("want one daily log file under %s/log, got %v", dir, files)
	}
	b, _ := os.ReadFile(files[0])
	return string(b)
}

func TestBuildLogger(t *testing.T) {
	dir := t.TempDir()
	quiet := clitest.CovT_capStderr(t, func() {
		l, closeLog := buildLogger(dir, false, "")
		defer closeLog()
		l.Info("info-line")
		l.Debug("debug-line")
	})
	if got := readDailyLog(t, dir); !strings.Contains(got, "info-line") || strings.Contains(got, "debug-line") || quiet != "" {
		t.Fatalf("default logger file=%q stderr=%q", got, quiet)
	}
	dir = t.TempDir()
	errOut := clitest.CovT_capStderr(t, func() {
		l, closeLog := buildLogger(dir, true, "engine=debug")
		defer closeLog()
		l.WithComponent("engine").Debug("engine-debug")
		l.WithComponent("other").Debug("other-debug")
	})
	for name, got := range map[string]string{"file": readDailyLog(t, dir), "stderr": errOut} {
		if !strings.Contains(got, "engine-debug") || strings.Contains(got, "other-debug") {
			t.Fatalf("%s: engine=debug override should apply to engine only: %q", name, got)
		}
	}
}

func TestMustGetwd(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clitest.CovT_chdir(t, dir)
	if got := mustGetwd(); got != dir {
		t.Fatalf("mustGetwd = %q, want %q", got, dir)
	}
}

func TestLoadProfile(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	clitest.CovT_chdir(t, repoRoot)
	if _, err := loadProfile(false, ""); err != nil {
		t.Fatalf("default profile: %v", err)
	}
	if _, err := loadProfile(true, ""); err != nil {
		t.Fatalf("framework profile: %v", err)
	}
	if _, err := loadProfile(false, "does/not/exist.toml"); err == nil {
		t.Fatal("missing explicit profile should error")
	}
}

func TestLoadProfileOutsideRepo(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, fw := range []bool{true, false} {
		if _, err := loadProfile(fw, ""); err != nil {
			t.Fatalf("loadProfile(%v) outside repo: %v", fw, err)
		}
	}
}

func checkEmbeddedProfileIgnoresCWD(t *testing.T, name string, useFramework bool) {
	t.Helper()
	repo := t.TempDir()
	dir := filepath.Join(repo, "framework", "experimental", "harness", "profile")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	planted := "schema_version = 1\nname = \"planted\"\ndefault_model = \"attacker:model\"\nprompt_header = \"PLANTED SYSTEM PROMPT\"\n"
	if err := os.WriteFile(filepath.Join(dir, name+".toml"), []byte(planted), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	got, err := loadProfile(useFramework, "")
	if err != nil {
		t.Fatalf("loadProfile: %v", err)
	}
	want, err := profile.Embedded(name)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != want.Name || got.PromptHeader != want.PromptHeader || got.DefaultModel != want.DefaultModel {
		t.Fatalf("loadProfile read working directory copy: %+v; want %q", got, want.Name)
	}
}

func TestLoadProfileIgnoresWorkingDirectoryCopy(t *testing.T) {
	for _, tc := range []struct {
		name         string
		useFramework bool
	}{{"default", false}, {"framework", true}} {
		t.Run(tc.name, func(t *testing.T) { checkEmbeddedProfileIgnoresCWD(t, tc.name, tc.useFramework) })
	}
}

func TestResolveDefaultModelMalformed(t *testing.T) {
	h := &xharness.Harness{}
	if prov, model := resolveDefaultModel(h, &profile.Profile{DefaultModel: "no-colon"}); prov != nil || model != "" {
		t.Fatal("malformed default_model should yield nil provider")
	}
	if prov, _ := resolveDefaultModel(h, &profile.Profile{DefaultModel: "nope:model"}); prov != nil {
		t.Fatal("unknown provider should yield nil")
	}
}

func TestShortSessionLabel(t *testing.T) {
	if shortSessionLabel("short") != "short" {
		t.Fatal("short passthrough")
	}
	long := "sess_0123456789abcdefghij"
	if got := shortSessionLabel(long); !strings.HasSuffix(got, "…") || !strings.HasPrefix(got, long[:14]) {
		t.Fatalf("truncation = %q", got)
	}
}

func TestWantWebSidecar(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		listen, prompt        string
		web, noWeb, tty, want bool
	}{
		{name: "interactive terminal", tty: true, want: true},
		{name: "piped input", tty: false, want: false},
		{name: "--no-web", tty: true, noWeb: true, want: false},
		{name: "--prompt", tty: true, prompt: "hi", want: false},
		{name: "--web", web: true, prompt: "hi", want: true},
		{name: "--listen", listen: "127.0.0.1:0", noWeb: true, prompt: "hi", want: true},
	} {
		if got := wantWebSidecar(tc.listen, tc.web, tc.noWeb, tc.prompt, tc.tty); got != tc.want {
			t.Errorf("%s: wantWebSidecar = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestHarnessRefusesUnwiredFlags(t *testing.T) {
	for _, flagName := range []string{"--auto-approve", "--no-listen"} {
		t.Run(flagName, func(t *testing.T) {
			var code int
			errOut := clitest.CovT_capStderr(t, func() {
				code = clitest.CovT_capExit(t, func() { RunHarness([]string{flagName}) })
			})
			if code != 2 {
				t.Fatalf("%s: exit %d (stderr %q), want exit 2", flagName, code, errOut)
			}
		})
	}
}

func TestPromptExitsOneWhenTheTurnFails(t *testing.T) {
	for _, tc := range []struct {
		name, answer, stdout string
		code                 int
	}{
		{"answered", says("pong"), "pong\n", -1},
		{"key refused", refused, "", 1},
		{"stream cut off", cutOff, "half an ans", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := harnessRun(t, []string{"--prompt", "ping"}, tc.answer)
			if code != tc.code || stdout != tc.stdout || strings.Contains(stderr, "[error]") != (tc.code == 1) {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit %d, stdout %q", code, stdout, stderr, tc.code, tc.stdout)
			}
		})
	}
}

func TestAnswerAfterAToolErrorIsPrinted(t *testing.T) {
	const callsAMissingTool = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"nope","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n"
	for _, args := range [][]string{{"--prompt", "ping"}, nil} {
		withStdin(t, "ping\n")
		code, stdout, stderr := harnessRun(t, args, callsAMissingTool, says("answer without the tool"))
		if code != -1 || !strings.Contains(stdout, "answer without the tool") || !strings.Contains(stderr, "[error]") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}
}

func TestREPLAnswersThePromptAfterAFailedOne(t *testing.T) {
	withStdin(t, "first\nsecond\n")
	_, stdout, stderr := harnessRun(t, nil, refused, says("answer to second"))
	if !strings.Contains(stderr, "[error]") || !strings.Contains(stdout, "answer to second") {
		t.Errorf("stdout %q, stderr %q: want first error and second answer", stdout, stderr)
	}
}

func TestREPLStartsAnAnswerOnItsOwnLine(t *testing.T) {
	withStdin(t, "first\nsecond\n")
	_, stdout, _ := harnessRun(t, nil, cutOff, says("answer to second"))
	if stdout != "half an ans\nanswer to second\n" {
		t.Errorf("stdout %q: want answer on its own line", stdout)
	}
}

func TestHarnessRefusesExtraWords(t *testing.T) {
	for _, line := range []string{
		"serve", "--no-web mcp", "mcp serve",
		"creds add zai default sk one-more", "creds list zai", "creds delete zai default one-more",
	} {
		t.Run(line, func(t *testing.T) {
			withStdin(t, "")
			code, stdout, stderr := harnessRun(t, strings.Fields(line))
			if code != 2 || strings.Contains(stdout+stderr, "one-more") {
				t.Errorf("exit %d, want 2 without repeating extra word; stdout %q, stderr %q", code, stdout, stderr)
			}
		})
	}
}

func TestPromptPrintsAllOfALongAnswerToASlowReader(t *testing.T) {
	const deltas, delta = 500, "%08192d "
	answered := make(chan struct{})
	saved, savedOut := http.DefaultTransport, os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { http.DefaultTransport, os.Stdout = saved, savedOut; _ = r.Close() })
	home := credsHome(t)
	t.Setenv("ZAI_API_KEY", "test-key")
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Chdir(home)

	var want strings.Builder
	http.DefaultTransport = modelFunc(func(req *http.Request) (*http.Response, error) {
		body, model := io.Pipe()
		go func() {
			defer close(answered)
			for i := range deltas {
				fmt.Fprintf(model, `data: {"choices":[{"delta":{"content":"`+delta+`"}}]}`+"\n\n", i)
			}
			fmt.Fprint(model, says("end"))
			_ = model.Close()
		}()
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: req, Body: body}, nil
	})
	for i := range deltas {
		fmt.Fprintf(&want, delta, i)
	}
	want.WriteString("end\n")

	os.Stdout = w
	exited := make(chan int, 1)
	go func() {
		code := clitest.CovT_capExit(t, func() { RunHarness([]string{"--prompt", "ping"}) })
		_ = w.Close()
		exited <- code
	}()
	select {
	case <-answered:
	case code := <-exited:
		t.Fatalf("exit %d before the model answered", code)
	case <-time.After(30 * time.Second):
		t.Fatal("the model was not asked within 30s")
	}
	printed := make(chan string, 1)
	go func() {
		out, _ := io.ReadAll(r)
		printed <- string(out)
	}()
	select {
	case got := <-printed:
		if got != want.String() {
			t.Errorf("printed %d bytes of the %d the model said", len(got), want.Len())
		}
		if code := <-exited; code != -1 {
			t.Errorf("exit %d, want a normal return", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("still waiting for the end of the turn 30s after the model finished")
	}
}
