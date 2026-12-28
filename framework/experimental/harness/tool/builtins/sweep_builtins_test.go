package builtins

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

func TestSourceKeepsToolSearchUnderAnyPack(t *testing.T) {
	for _, packs := range [][]string{{"web"}, {"no-such-pack"}} {
		if tools, _ := (Source{EnabledPacks: packs}).Tools(context.Background()); !slices.ContainsFunc(tools, func(tl tool.Tool) bool { return tl.Name() == "ToolSearch" }) {
			t.Errorf("packs %v dropped ToolSearch", packs)
		}
	}
}
func TestBuiltinMutatingFlags(t *testing.T) {
	tools, _ := Source{}.Tools(context.Background())
	want := map[string]bool{"Read": false, "Glob": false, "Ls": false, "Grep": false, "WebFetch": false, "ToolSearch": false, "TaskList": false, "Write": true, "Edit": true, "Bash": true, "Agent": true}
	for _, tl := range tools {
		if m, ok := want[tl.Name()]; !ok || tl.Mutating() != m {
			t.Errorf("%s Mutating() = %v, want %v", tl.Name(), tl.Mutating(), m)
		}
	}
}
func assertBashBlocked(t *testing.T, b Bash, cmds []string) {
	t.Helper()
	for _, cmd := range cmds {
		if res := runBG(t, b, M{"cmd": cmd}); !res.IsError || !strings.Contains(res.Content[0].Text, "blocked") {
			t.Errorf("Bash allowed %q: %+v", cmd, res)
		}
	}
}
func TestBashExtraBlocklistAndPrefixes(t *testing.T) {
	skipNonUnix(t)
	assertBashBlocked(t, Bash{ExtraBlocklist: []string{"gpg"}}, []string{"gpg --export-secret-keys", "sudo keyctl show", "FOO=1 env BAR=2 nohup security x", "exec secret-tool lookup a b"})
}
func TestBashBlocklistBypass(t *testing.T) {
	skipNonUnix(t)
	assertBashBlocked(t, Bash{}, []string{"/usr/bin/security dump-keychain", "true; security find-generic-password", "command secret-tool lookup x y", "echo a && keyctl list @u"})
	if runBG(t, Bash{}, M{"cmd": "echo securely"}).IsError {
		t.Error("blocked benign")
	}
}
func TestBashBlocklistShellForms(t *testing.T) {
	skipNonUnix(t)
	assertBashBlocked(t, Bash{}, []string{"echo `security find-generic-password`", "echo $(security dump-keychain)", `"security" dump-keychain`, `\security dump-keychain`})
	if runBG(t, Bash{}, M{"cmd": "echo $(echo hi)"}).IsError {
		t.Error("blocked benign")
	}
}
func TestBlocklistSeesEveryQuotedSpelling(t *testing.T) {
	for _, w := range []string{`'security'`, `"security"`, `\security`, `s\ecurity`, `se''curity`, `"se"cu'ri'ty`, `\\security`} {
		if got := segmentCommands(w + " dump-keychain"); len(got) != 1 || got[0] != "security" {
			t.Errorf("segmentCommands(%s) = %q", w, got)
		}
	}
}
func TestBashHugeTimeoutTakesTheCeiling(t *testing.T) {
	skipNonUnix(t)
	if res := runBG(t, Bash{}, M{"cmd": "sleep 0.2; echo done", "timeout_ms": int64(18446744073710)}); res.IsError {
		t.Fatalf("killed: %+v", res)
	}
}
func TestBashOutputIsCapped(t *testing.T) {
	skipNonUnix(t)
	if res := runBG(t, Bash{}, M{"cmd": "yes | head -c 3000000"}); res.IsError || len(res.Content[0].Text) > 1<<20+64 || !strings.HasSuffix(res.Content[0].Text, "[output truncated]\n") {
		t.Fatalf("len=%d err=%v", len(res.Content[0].Text), res.IsError)
	}
}
func TestBashTimeoutKillsBackgroundedChild(t *testing.T) {
	skipNonUnix(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	_, _ = (Bash{}).Run(context.Background(), mustCall(t, M{"cmd": "sleep 30 & echo $! > '" + strings.ReplaceAll(pidFile, "'", `'\''`) + "'; wait", "timeout_ms": 300}), nil)
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	proc, _ := os.FindProcess(pid)
	defer func() { _ = proc.Kill() }()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if proc.Signal(syscall.Signal(0)) != nil || isZombie(pid) {
			return
		}
	}
	t.Fatalf("child %d outlived timeout", pid)
}
func isZombie(pid int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	i := bytes.LastIndexByte(stat, ')')
	return err == nil && i >= 0 && i+2 < len(stat) && stat[i+2] == 'Z'
}
func TestCappedWriterNotesTruncationAtAnExactBoundary(t *testing.T) {
	var out strings.Builder
	w := &cappedWriter{w: &out, max: 4}
	for _, s := range []string{"abcd", "e", "f"} {
		_, _ = w.Write([]byte(s))
	}
	if out.String() != "abcd\n[output truncated]\n" {
		t.Fatalf("got %q", out.String())
	}
}
func TestWebFetchStripsCredentialHeaders(t *testing.T) {
	got := make(chan http.Header, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got <- r.Header.Clone() }))
	defer srv.Close()
	if res := runBG(t, WebFetch{HTTPClient: srv.Client(), AllowPrivateHosts: true}, M{"url": srv.URL, "headers": map[string]string{"AUTHORIZATION": "Bearer x", "cookie": "s=1", "X-Harness-Token": "t", "X-Ok": "1"}}); res.IsError {
		t.Fatalf("failed: %+v", res)
	}
	if h := <-got; h.Get("Authorization") != "" || h.Get("Cookie") != "" || h.Get("X-Harness-Token") != "" || h.Get("X-Ok") != "1" {
		t.Errorf("headers = %v", h)
	}
}
func TestWebFetchCapsWhatTheModelSees(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(strings.Repeat("a", 100<<10))) }))
	defer srv.Close()
	res := runBG(t, WebFetch{HTTPClient: srv.Client(), AllowPrivateHosts: true}, M{"url": srv.URL})
	if n := strings.Count(res.Content[0].Text, "a"); res.IsError || n > webFetchModelMaxBody+200 || !strings.Contains(res.Content[0].Text, "truncated") {
		t.Fatalf("n=%d err=%v", n, res.IsError)
	}
}
func TestWebFetchRefusesSchemeBeforeAnyRequest(t *testing.T) {
	for _, raw := range []string{"file:///etc/passwd", "gopher://example.com/", "ftp://example.com/x"} {
		if res := runBG(t, WebFetch{AllowPrivateHosts: true}, M{"url": raw}); !res.IsError || !strings.Contains(res.Content[0].Text, "not allowed") {
			t.Errorf("%q = %+v", raw, res)
		}
	}
}
func TestAssertPublicHostRefusesInternal(t *testing.T) {
	for _, h := range []string{"127.0.0.1:8080", "[::1]:443", "169.254.169.254", "10.1.2.3", "100.64.0.1", "localhost", ""} {
		if assertPublicHost(h) == nil {
			t.Errorf("passed internal %q", h)
		}
	}
	if err := assertPublicHost("93.184.216.34:443"); err != nil {
		t.Errorf("refused public: %v", err)
	}
}
func secretServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("SECRET-INTERNAL-BODY")) }))
	t.Cleanup(srv.Close)
	return srv
}
func TestWebFetchSSRFGuard(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1/", "http://169.254.169.254/latest/meta-data/", "http://[::1]/", "http://10.0.0.5/"} {
		if !runBG(t, WebFetch{}, M{"url": raw}).IsError {
			t.Errorf("reached %q", raw)
		}
	}
	internal := secretServer(t)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, internal.URL, http.StatusFound) }))
	defer redir.Close()
	if res := runBG(t, WebFetch{HTTPClient: redir.Client(), AllowPrivateHosts: true}, M{"url": redir.URL}); !res.IsError && strings.Contains(res.Content[0].Text, "SECRET-INTERNAL-BODY") {
		t.Errorf("redirect reached internal: %+v", res)
	}
}
func TestInternalIPRanges(t *testing.T) {
	for _, s := range []string{"100.64.0.1", "100.127.255.255", "::ffff:169.254.169.254", "::ffff:10.0.0.5", "::ffff:127.0.0.1"} {
		if !isInternalIP(net.ParseIP(s)) {
			t.Errorf("isInternalIP(%s) = false", s)
		}
	}
	if isInternalIP(net.ParseIP("93.184.216.34")) {
		t.Error("flagged public IP")
	}
}
func TestWebFetchRebindDialReject(t *testing.T) {
	if res := runBG(t, WebFetch{AllowPrivateHosts: true}, M{"url": secretServer(t).URL}); !res.IsError && strings.Contains(res.Content[0].Text, "SECRET-INTERNAL-BODY") {
		t.Errorf("dialed internal: %+v", res)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestWebFetchGuardsHostTransport(t *testing.T) {
	internal := secretServer(t)
	host := &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	c, err := fetchClient(host, false)
	if err != nil || c.Transport == host.Transport {
		t.Fatalf("fetchClient = %v, %v", c, err)
	}
	if resp, err := c.Get(internal.URL); err == nil {
		resp.Body.Close()
		t.Fatal("dialed loopback")
	}
	if _, err := fetchClient(&http.Client{Transport: roundTripFunc(http.DefaultTransport.RoundTrip)}, false); err == nil {
		t.Fatal("accepted unguardable RoundTripper")
	}
}
func TestWebFetchIgnoresEnvProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.example:3128")
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
	if webFetchTransport().Proxy != nil {
		t.Fatal("uses env proxy")
	}
}

type cancelAfterCtx struct {
	context.Context
	calls int
}

func (c *cancelAfterCtx) Err() error {
	if c.calls++; c.calls > 1 {
		return context.Canceled
	}
	return nil
}
func TestGrepStopsOnCancel(t *testing.T) {
	p := tempFile(t, "a.txt", "needle\n")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res := runTool(t, ctx, Grep{}, M{"pattern": "needle", "path": filepath.Dir(p)}); !res.IsError || !strings.Contains(res.Content[0].Text, "cancelled") || strings.Contains(res.Content[0].Text, "a.txt:1:") {
		t.Fatalf("got %+v", res)
	}
}
func TestGrepStopsMidFile(t *testing.T) {
	p := tempFile(t, "big.txt", strings.Repeat("needle\n", 5000))
	if res := runTool(t, &cancelAfterCtx{Context: context.Background()}, Grep{}, M{"pattern": "needle", "path": p}); !res.IsError || !strings.Contains(res.Content[0].Text, "cancelled") || strings.Contains(res.Content[0].Text, "big.txt:2:") {
		t.Fatalf("got %.200s", res.Content[0].Text)
	}
}
func TestGrepCapsBytesPerFile(t *testing.T) {
	p := tempFile(t, "big.txt", strings.Repeat("xxxxxxx\n", maxGrepFileBytes/8)+"needle\n")
	if got := runBG(t, Grep{}, M{"pattern": "needle|truncated", "path": p}).Content[0].Text; strings.Contains(got, ": needle") || !strings.Contains(got, "truncated") {
		t.Fatalf("got %.200s", got)
	}
}
func TestGrepStopsAtTheMatchCap(t *testing.T) {
	p := tempFile(t, "a.txt", strings.Repeat("needle\n", maxGrepMatches+50))
	if n := strings.Count(runBG(t, Grep{}, M{"pattern": "needle", "path": filepath.Dir(p)}).Content[0].Text, ": needle"); n != maxGrepMatches {
		t.Fatalf("got %d, want %d", n, maxGrepMatches)
	}
}
func TestGrepSaysWhenItStoppedAtTheMatchCap(t *testing.T) {
	dir := t.TempDir()
	mustOK(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte(strings.Repeat("needle\n", 1500)), 0o600))
	mustOK(t, os.WriteFile(filepath.Join(dir, "b.txt"), []byte("needle in second\n"), 0o600))
	if got := strings.ReplaceAll(runBG(t, Grep{}, M{"pattern": "needle", "path": dir}).Content[0].Text, dir, ""); strings.Count(got, "needle") < 1501 && !strings.Contains(got, "truncated") {
		t.Fatalf("stopped silently at %d matches", strings.Count(got, "needle"))
	}
}
func TestGrepSearchesASymlinkedDirectory(t *testing.T) {
	base := t.TempDir()
	real, link := filepath.Join(base, "real"), filepath.Join(base, "link")
	mustOK(t, os.Mkdir(real, 0o700))
	mustOK(t, os.WriteFile(filepath.Join(real, "a.txt"), []byte("needle\n"), 0o600))
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	if !strings.Contains(runBG(t, Grep{}, M{"pattern": "needle", "path": real}).Content[0].Text, "a.txt:1: needle") {
		t.Fatal("real dir missed match")
	}
	if res := runBG(t, Grep{}, M{"pattern": "needle", "path": link}); !strings.Contains(res.Content[0].Text, "a.txt:1: needle") && !res.IsError {
		t.Fatalf("symlink dir: %q", res.Content[0].Text)
	}
}
func TestGrepCRLFFileSaysItWasTruncated(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.log")
	for _, eol := range []string{"\n", "\r\n"} {
		line := []byte(strings.Repeat("x", 78) + eol)
		var buf bytes.Buffer
		for buf.Len() < maxGrepFileBytes+(1<<20) {
			buf.Write(line)
		}
		buf.WriteString("needle" + eol)
		mustOK(t, os.WriteFile(p, buf.Bytes(), 0o600))
		if got := runBG(t, Grep{}, M{"pattern": "needle", "path": p}).Content[0].Text; !strings.Contains(got, "truncated") {
			t.Fatalf("eol=%q: %q", eol, got)
		}
	}
}
func validationFixture(t *testing.T) (dir, file, sub, empty, missing, blocked string) {
	t.Helper()
	dir = t.TempDir()
	file, sub, empty = filepath.Join(dir, "x.txt"), filepath.Join(dir, "sub"), filepath.Join(dir, "empty")
	mustOK(t, os.WriteFile(file, []byte("hello\nworld\n"), 0o600))
	mustOK(t, os.MkdirAll(filepath.Join(sub, "deep"), 0o700))
	mustOK(t, os.Mkdir(empty, 0o700))
	return dir, file, sub, empty, filepath.Join(dir, "missing"), filepath.Join(file, "child.txt")
}
func TestBuiltinToolsRefuseBadArgumentsAndUnusablePaths(t *testing.T) {
	dir, file, _, _, missing, blocked := validationFixture(t)
	for _, tc := range []struct {
		name          string
		tool          tool.Tool
		args          M
		goErr, refuse string
	}{
		{"Glob no pattern", Glob{}, M{}, "Glob: pattern is required", ""}, {"Glob bad pattern", Glob{}, M{"pattern": 5}, "Glob: invalid arguments", ""},
		{"Read no path", Read{}, M{}, "Read: path is required", ""}, {"Read bad path", Read{}, M{"path": 5}, "Read: invalid arguments", ""},
		{"Read dir", Read{}, M{"path": dir}, "", "not a regular file"}, {"Edit no old", Edit{}, M{"path": file}, "Edit: path and old_string are required", ""},
		{"Edit identical", Edit{}, M{"path": file, "old_string": "a", "new_string": "a"}, "", "identical"}, {"Edit dir", Edit{}, M{"path": dir, "old_string": "a", "new_string": "b"}, "", "Edit: read:"},
		{"Write no path", Write{}, M{"content": "x"}, "Write: path is required", ""}, {"Write bad path", Write{}, M{"path": 5, "content": "x"}, "Write: invalid arguments", ""},
		{"Write under file", Write{}, M{"path": blocked, "content": "x"}, "", "Write: mkdir parent"}, {"Ls bad path", Ls{}, M{"path": 5}, "Ls: invalid arguments", ""},
		{"Ls missing", Ls{}, M{"path": missing}, "", "Ls:"}, {"Grep no pattern", Grep{}, M{}, "Grep: pattern is required", ""},
		{"Grep bad regexp", Grep{}, M{"pattern": "("}, "", "Grep: invalid regexp"}, {"Grep missing", Grep{}, M{"pattern": "x", "path": missing}, "", "Grep: stat"},
		{"ToolSearch blank", ToolSearch{}, M{"query": "  "}, "", "ToolSearch: query is required"}, {"Agent no prompt", Agent{}, M{"prompt": ""}, "", "Agent: prompt is required"},
	} {
		res, err := tc.tool.Run(context.Background(), mustCall(t, tc.args), nil)
		if tc.goErr != "" && (err == nil || !strings.Contains(err.Error(), tc.goErr)) {
			t.Errorf("%s: err=%v want %q", tc.name, err, tc.goErr)
		}
		if tc.refuse != "" && (res == nil || !res.IsError || !strings.Contains(res.Content[0].Text, tc.refuse)) {
			t.Errorf("%s: res=%+v err=%v want %q", tc.name, res, err, tc.refuse)
		}
	}
	if got, _ := os.ReadFile(file); string(got) != "hello\nworld\n" {
		t.Errorf("modified: %q", got)
	}
	if _, err := os.Stat(blocked); !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("blocked stat = %v", err)
	}
}
func TestBuiltinToolsAnswerPlainRequests(t *testing.T) {
	_, file, sub, empty, _, _ := validationFixture(t)
	for _, tc := range []struct {
		name string
		tool tool.Tool
		args M
		text string
	}{
		{"Read offset", Read{}, M{"path": file, "offset": 6}, "world\n"},
		{"Ls empty", Ls{}, M{"path": empty}, "(empty directory)"},
		{"Glob **", Glob{}, M{"pattern": "sub/**", "root": filepath.Dir(sub)}, sub + "\n" + filepath.Join(sub, "deep")},
	} {
		if res := runBG(t, tc.tool, tc.args); res.IsError || res.Content[0].Text != tc.text {
			t.Errorf("%s: %+v want %q", tc.name, res, tc.text)
		}
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
