package devcmd

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/internal/devmode"
)

func newTestHold(t *testing.T) *devHold {
	t.Helper()
	h := must(newDevHold("127.0.0.1:0"))(t)
	t.Cleanup(h.release)
	return h
}

func holdGet(t *testing.T, addr, accept string, moreAccept ...string) (*http.Response, string) {
	t.Helper()
	return holdDo(t, http.MethodGet, addr, "/some/page", "", accept, moreAccept...)
}

func holdSend(t *testing.T, method, addr, path, host, accept string, moreAccept ...string) *http.Response {
	t.Helper()
	req := must(http.NewRequest(method, "http://"+addr+path, nil))(t)
	if host != "" {
		req.Host = host
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	for _, line := range moreAccept {
		req.Header.Add("Accept", line)
	}
	return must((&http.Client{Timeout: 5 * time.Second}).Do(req))(t)
}

func holdDo(t *testing.T, method, addr, path, host, accept string, moreAccept ...string) (*http.Response, string) {
	t.Helper()
	res := holdSend(t, method, addr, path, host, accept, moreAccept...)
	defer res.Body.Close()
	return res, string(must(io.ReadAll(io.LimitReader(res.Body, 1<<20)))(t))
}

func holdStreamStatus(t *testing.T, addr, host string) int {
	t.Helper()
	res := holdSend(t, http.MethodGet, addr, "/__livereload", host, "")
	_ = res.Body.Close()
	return res.StatusCode
}

func TestDevHoldAnswersWhileBuilding(t *testing.T) {
	h := newTestHold(t)
	res, body := holdGet(t, h.addr, "")
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") == "" ||
		!strings.HasPrefix(res.Header.Get("Content-Type"), "text/plain") || !strings.Contains(body, "building") {
		t.Fatalf("plain building response: status=%d ct=%q body=%q", res.StatusCode, res.Header.Get("Content-Type"), body)
	}
	res, body = holdGet(t, h.addr, "text/html,*/*")
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") || !strings.Contains(body, "<title>") {
		t.Fatalf("HTML building response: %q", body)
	}
}

func TestDevHoldShowsBuildError(t *testing.T) {
	h := newTestHold(t)
	h.show(holdBuildFailed, "./main.go:3:2: undefined: <nope>\n")
	if _, text := holdGet(t, h.addr, ""); !strings.Contains(text, "./main.go:3:2: undefined: <nope>") {
		t.Fatalf("plain text missing error: %q", text)
	}
	if _, page := holdGet(t, h.addr, "text/html"); !strings.Contains(page, "undefined: &lt;nope&gt;") || strings.Contains(page, "<nope>") {
		t.Fatalf("HTML page unescaped: %q", page)
	}
}

func TestDevHoldMixedCaseHTML(t *testing.T) {
	h := newTestHold(t)
	for _, tc := range []struct {
		accept string
		want   bool
	}{
		{"Text/HTML; charset=utf-8", true}, {"text/html charset=utf-8", true},
		{"text/html; charset", true}, {"", false}, {"application/json", false},
	} {
		res, _ := holdGet(t, h.addr, tc.accept)
		if strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") != tc.want {
			t.Errorf("Accept %q mismatch", tc.accept)
		}
	}
	t.Run("split", func(t *testing.T) {
		res, _ := holdGet(t, h.addr, "application/json", "Text/HTML charset=utf-8")
		if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			t.Errorf("split Accept: Content-Type = %q", res.Header.Get("Content-Type"))
		}
	})
}

func TestDevHoldReleaseFreesThePort(t *testing.T) {
	h := newTestHold(t)
	h.release()
	ln := must(net.Listen("tcp", h.addr))(t)
	_ = ln.Close()
	h.show(holdExited, "exit status 2")
	if _, body := holdGet(t, h.addr, ""); !strings.Contains(body, "exit status 2") {
		t.Fatalf("hold did not retake address: %q", body)
	}
}

func TestDevHoldShowWaitsForTheFreedPort(t *testing.T) {
	if holdRelistenFor != 3*time.Second {
		t.Errorf("holdRelistenFor = %v, want 3s", holdRelistenFor)
	}
	h := newTestHold(t)
	h.release()
	blocker := must(net.Listen("tcp", h.addr))(t)
	go func() { time.Sleep(time.Second); _ = blocker.Close() }()
	h.show(holdExited, "exit status 3")
	if _, body := holdGet(t, h.addr, ""); !strings.Contains(body, "exit status 3") {
		t.Fatalf("hold did not retake address: %q", body)
	}
}

func TestDevHoldReleaseWaitsForRelisten(t *testing.T) {
	h := newTestHold(t)
	h.release()
	blocker := must(net.Listen("tcp", h.addr))(t)
	showDone := make(chan struct{})
	go func() { h.show(holdExited, "exit status 1"); close(showDone) }()
	for deadline := time.Now().Add(5 * time.Second); h.listenMu.TryLock(); {
		h.listenMu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("show never started relistening")
		}
		time.Sleep(5 * time.Millisecond)
	}
	released := make(chan struct{})
	go func() { h.release(); close(released) }()
	time.Sleep(150 * time.Millisecond)
	_ = blocker.Close()
	<-showDone
	<-released
	ln := must(net.Listen("tcp", h.addr))(t)
	_ = ln.Close()
}

func TestDevHoldLiveReloadOnlyOnFailure(t *testing.T) {
	h := newTestHold(t)
	res := must(http.Get("http://" + h.addr + "/__livereload"))(t)
	defer res.Body.Close()
	events := make(chan string, 4)
	go func() {
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			if id, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				events <- id
			}
		}
		_ = sc.Err()
		close(events)
	}()
	select {
	case id := <-events:
		t.Fatalf("building sent ready event %q", id)
	case <-time.After(300 * time.Millisecond):
	}
	h.show(holdBuildFailed, "boom")
	select {
	case id, ok := <-events:
		if !ok || id == "" {
			t.Fatal("stream closed without ready event")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no ready event after build failure")
	}
	h.release()
	select {
	case _, ok := <-events:
		if ok {
			t.Fatal("unexpected second event")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("release left livereload stream open")
	}
}

func TestBuildAndServeHoldShowsCompileError(t *testing.T) {
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module holdtest\n\ngo 1.21\n")
	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\n\nfunc main() { undefinedThing() }\n")
	h := newTestHold(t)
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", h.addr, nil, true, h)
	if ok {
		KillServer(mu, cmd)
		t.Fatal("broken build reported success")
	}
	if _, body := holdGet(t, h.addr, ""); !strings.Contains(body, "undefined: undefinedThing") {
		t.Fatalf("hold page lacks compiler error: %q", body)
	}
}

func TestBuildAndServeHoldShowsA11yFindings(t *testing.T) {
	root := clitest.WriteA11yTree(t, map[string]string{"app/screen.go": clitest.BadScreen})
	rt := must(isolation.Resolve(root))(t)
	h := newTestHold(t)
	runBuildAndServeCap(t, root, ".", h.addr, rt, false, h)
	if _, body := holdGet(t, h.addr, ""); !strings.Contains(body, "screen.go") || !strings.Contains(body, "Accessibility lint failed") {
		t.Fatalf("hold page lacks a11y findings: %q", body)
	}
}

func holdApp(t *testing.T, dir string, crash bool) {
	t.Helper()
	flag := "false"
	if crash {
		flag = "true"
	}
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module holdtest\n\ngo 1.21\n")
	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\nimport (\"net/http\"; \"os\")\nfunc main() {\n\tif "+flag+" { os.Exit(3) }\n\t_ = http.ListenAndServe(os.Args[len(os.Args)-1], http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(\"app is up\")) }))\n}\n")
}

func pollHold(t *testing.T, addr, want string) string {
	t.Helper()
	var body string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if res, err := (&http.Client{Timeout: time.Second}).Get("http://" + addr + "/"); err == nil {
			b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
			res.Body.Close()
			if body = string(b); strings.Contains(body, want) {
				return body
			}
		}
	}
	t.Fatalf("%s never answered %q; last %q", addr, want, body)
	return ""
}

func TestBuildAndServeHandsThePortToTheApp(t *testing.T) {
	dir := t.TempDir()
	holdApp(t, dir, false)
	h := newTestHold(t)
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", h.addr, nil, true, h)
	defer KillServer(mu, cmd)
	if !ok {
		t.Fatal("build failed")
	}
	pollHold(t, h.addr, "app is up")
}

func TestBuildAndServeKillIsNotAnExit(t *testing.T) {
	dir := t.TempDir()
	holdApp(t, dir, false)
	h := newTestHold(t)
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", h.addr, nil, true, h)
	if !ok {
		KillServer(mu, cmd)
		t.Fatal("build failed")
	}
	pollHold(t, h.addr, "app is up")
	KillServer(mu, cmd)
	time.Sleep(500 * time.Millisecond)
	if phase, _, _, _ := h.state(); phase != holdBuilding {
		t.Fatalf("hold phase after kill = %q, want %q", phase, holdBuilding)
	}
}

func TestBuildAndServeHoldShowsAppExit(t *testing.T) {
	dir := t.TempDir()
	holdApp(t, dir, true)
	h := newTestHold(t)
	_, _, mu, cmd := runBuildAndServeCap(t, dir, ".", h.addr, nil, true, h)
	defer KillServer(mu, cmd)
	pollHold(t, h.addr, "exit status 3")
}

func TestHoldDevAddrRejectsABusyPort(t *testing.T) {
	ln := must(net.Listen("tcp", "127.0.0.1:0"))(t)
	defer ln.Close()
	if _, err := holdDevAddr(ln.Addr().String()); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("busy port err = %v", err)
	}
	if h, err := holdDevAddr("127.0.0.1:0"); h != nil || err != nil {
		t.Fatalf("port 0 got %v, %v", h, err)
	}
}

func exposedHold(t *testing.T) (*devHold, string) {
	t.Helper()
	h, err := newDevHold("0.0.0.0:0")
	if err != nil {
		t.Skipf("cannot bind every interface: %v", err)
	}
	t.Cleanup(h.release)
	_, port, err := net.SplitHostPort(h.addr)
	noErr(t, err)
	return h, net.JoinHostPort("127.0.0.1", port)
}

func TestExposedHoldHidesBuildOutput(t *testing.T) {
	h, addr := exposedHold(t)
	h.show(holdBuildFailed, "/home/dev/secret/main.go:3:2: undefined: x\n")
	for _, accept := range []string{"", "text/html"} {
		res, body := holdGet(t, addr, accept)
		if res.StatusCode != http.StatusServiceUnavailable || strings.Contains(body, "secret/main.go") || !strings.Contains(body, "terminal") {
			t.Fatalf("exposed hold (Accept %q): status=%d body=%q", accept, res.StatusCode, body)
		}
	}
}

func TestLoopbackHoldWithholdsBuildOutputFromAForeignHost(t *testing.T) {
	h := newTestHold(t)
	h.show(holdBuildFailed, "/home/dev/secret/main.go:3:2: undefined: x\n")
	_, port, err := net.SplitHostPort(h.addr)
	noErr(t, err)
	for _, accept := range []string{"", "text/html"} {
		for _, host := range []string{"evil.example:" + port, "evil.example", "127.0.0.1.evil.example:" + port} {
			res, body := holdDo(t, http.MethodGet, h.addr, "/", host, accept)
			if res.StatusCode != http.StatusServiceUnavailable || strings.Contains(body, "secret/main.go") || !strings.Contains(body, "terminal") {
				t.Errorf("foreign host %q (Accept %q): %d %q", host, accept, res.StatusCode, body)
			}
		}
		for _, host := range []string{"127.0.0.1:" + port, "localhost:" + port, "LOCALHOST:" + port} {
			res, body := holdDo(t, http.MethodGet, h.addr, "/", host, accept)
			if res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "secret/main.go") {
				t.Errorf("loopback host %q (Accept %q) lost output: %d %q", host, accept, res.StatusCode, body)
			}
		}
	}
}

func TestExposedHoldDropsLiveReload(t *testing.T) {
	t.Setenv(dev.LiveReloadExposeEnv, "")
	_, addr := exposedHold(t)
	if code := holdStreamStatus(t, addr, ""); code != http.StatusNotFound {
		t.Fatalf("exposed /__livereload answered %d, want 404", code)
	}
	t.Setenv(dev.LiveReloadExposeEnv, "1")
	_, addr = exposedHold(t)
	if code := holdStreamStatus(t, addr, ""); code != http.StatusOK {
		t.Fatalf("opt-in /__livereload answered %d, want 200", code)
	}
}

func TestLoopbackHoldRefusesLiveReloadToAForeignHost(t *testing.T) {
	h := newTestHold(t)
	h.show(holdBuildFailed, "x")
	_, port, err := net.SplitHostPort(h.addr)
	noErr(t, err)
	for _, host := range []string{"evil.example:" + port, "evil.example", "127.0.0.1.evil.example:" + port} {
		if code := holdStreamStatus(t, h.addr, host); code != http.StatusForbidden {
			t.Errorf("Host %q answered %d, want 403", host, code)
		}
	}
	for _, host := range []string{"127.0.0.1:" + port, "localhost:" + port} {
		if code := holdStreamStatus(t, h.addr, host); code != http.StatusOK {
			t.Errorf("Host %q answered %d, want 200", host, code)
		}
	}
}

func TestHoldDetailLosesWholeEscapes(t *testing.T) {
	h := &devHold{changed: make(chan struct{}), srv: &http.Server{}}
	h.show("building", "\x1b]0;pwned\x07\x1b[\x1b[31m31mred \x9b1mok\x1b[0m")
	if _, detail, _, _ := h.state(); strings.ContainsAny(detail, "\x1b\u009b") || strings.Contains(detail, "pwned") {
		t.Errorf("hold detail kept escape: %q", detail)
	}
}

func TestDevHoldHeadersNameThePhase(t *testing.T) {
	h := newTestHold(t)
	h.show(holdBuildFailed, "boom")
	res, _ := holdGet(t, h.addr, "")
	if res.Header.Get("X-Gofastr-Dev") != holdBuildFailed || res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("headers = %v", res.Header)
	}
	head, body := holdDo(t, http.MethodHead, h.addr, "/", "", "")
	if head.StatusCode != http.StatusServiceUnavailable || len(body) != 0 {
		t.Errorf("HEAD: status %d len %d", head.StatusCode, len(body))
	}
}

func TestDevHoldServesItsReloadScript(t *testing.T) {
	h := newTestHold(t)
	res, body := holdDo(t, http.MethodGet, h.addr, holdScriptURL, "", "")
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/javascript") ||
		res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("X-Gofastr-Dev") == "" {
		t.Fatalf("%s headers/status mismatch: %d %v", holdScriptURL, res.StatusCode, res.Header)
	}
	if !strings.Contains(body, "if (e.data !== id) location.reload()") || !strings.Contains(body, devmode.FollowJS) || strings.Count(body, "new EventSource(") != 1 {
		t.Errorf("reload script mismatch:\n%s", body)
	}
	if _, page := holdGet(t, h.addr, "text/html"); !strings.Contains(page, `<script src="`+holdScriptURL+`" data-hold-id="`) {
		t.Errorf("hold page missing reload script:\n%s", page)
	}
}

func TestDevHoldKeepsTheTailOfLongOutput(t *testing.T) {
	long := strings.Repeat("x", holdDetailLimit) + "the last error"
	if got := tailString(long, holdDetailLimit); len(got) > holdDetailLimit+len("…") || !strings.HasSuffix(got, "the last error") || !strings.HasPrefix(got, "…") {
		t.Errorf("tailString mismatch: len=%d", len(got))
	}
	var o holdOutput
	for _, c := range "xyz" {
		_, _ = o.Write([]byte(strings.Repeat(string(c), holdDetailLimit)))
	}
	_, _ = o.Write([]byte("tail"))
	if s := o.String(); len(s) > 2*holdDetailLimit || !strings.HasSuffix(s, "tail") || strings.Contains(s, "x") {
		t.Errorf("holdOutput mismatch: len=%d", len(s))
	}
}

func TestDevHoldStripsEscapesFromTheOutput(t *testing.T) {
	h := newTestHold(t)
	h.show(holdBuildFailed, "\x1b[31m./main.go:3: undefined: x\x1b[0m")
	if _, body := holdGet(t, h.addr, ""); strings.Contains(body, "\x1b") || !strings.Contains(body, "undefined: x") {
		t.Errorf("escape kept or error lost: %q", body)
	}
}
