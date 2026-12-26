package devcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/framework/isolation"
	"github.com/DonaldMurillo/gofastr/internal/treetest"
)

func TestMain(m *testing.M) { clitest.Main(m) }

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func writeDevFile(t *testing.T, path, content string) {
	t.Helper()
	noErr(t, os.MkdirAll(filepath.Dir(path), 0o755))
	noErr(t, os.WriteFile(path, []byte(content), 0o644))
}

func devEnvMap(env []string) map[string]string {
	out := map[string]string{}
	for _, pair := range env {
		if k, v, ok := strings.Cut(pair, "="); ok {
			out[k] = v
		}
	}
	return out
}

func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no SIGTERM on windows: the app is killed at once there")
	}
}

func startReaped(t *testing.T, c *exec.Cmd) <-chan error {
	t.Helper()
	if err := c.Start(); err != nil {
		t.Skipf("cannot start %s: %v", c.Path, err)
	}
	waited := make(chan error, 1)
	go func() { waited <- c.Wait() }()
	return waited
}

func runBuildAndServeCap(t *testing.T, dir, pkg, addr string, rt *isolation.Runtime, noA11y bool, h *devHold) (out string, ok bool, mu *sync.Mutex, cmd **exec.Cmd) {
	t.Helper()
	var m sync.Mutex
	var c *exec.Cmd
	out = clitest.CovT_capOutput(t, func() {
		ok = buildAndServe(dir, pkg, addr, rt, &m, &c, noA11y, h, nil)
	})
	return out, ok, &m, &c
}

func TestScanModTimesAndChanged(t *testing.T) {
	dir := t.TempDir()
	empty := ScanModTimes(dir)
	writeDevFile(t, filepath.Join(dir, "a.go"), "package x\n")
	writeDevFile(t, filepath.Join(dir, ".git", "b.go"), "package x\n")
	prev := ScanModTimes(dir)
	if len(prev) != 1 || !Changed(empty, prev) || Changed(prev, ScanModTimes(dir)) {
		t.Fatalf("unexpected scan/changed: %v", prev)
	}
	writeDevFile(t, filepath.Join(dir, "c.go"), "package x\n")
	if !Changed(prev, ScanModTimes(dir)) {
		t.Fatal("adding a file should be detected")
	}
	m1 := map[string]time.Time{"x": time.Unix(1, 0)}
	if !Changed(m1, map[string]time.Time{"x": time.Unix(2, 0)}) || !Changed(m1, map[string]time.Time{"y": time.Unix(1, 0)}) {
		t.Fatal("mod time or renamed key not detected")
	}
}

func TestKillServerNilAndProcess(t *testing.T) {
	var mu sync.Mutex
	var cmd *exec.Cmd
	KillServer(&mu, &cmd)
	cmd = exec.Command("sleep", "30")
	startReaped(t, cmd)
	KillServer(&mu, &cmd)
	if cmd != nil {
		t.Fatal("KillServer should nil out cmd")
	}
}

func TestBuildAndServeBuildsAndStarts(t *testing.T) {
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\nimport (\"os\"; \"strings\")\nfunc main() { _ = os.WriteFile(\"started\", []byte(os.Getenv(\"GOFASTR_DEV\")+\" \"+os.Getenv(\"PORT\")+\" \"+strings.Join(os.Args[1:], \" \")), 0o644) }\n")
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module devtest\n\ngo 1.21\n")
	rt := must(isolation.Resolve(dir))(t)
	t.Cleanup(func() { _ = os.Remove(DevServerBinaryPath(rt)) })
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", "localhost:0", rt, false, nil)
	defer KillServer(mu, cmd)
	if !ok {
		t.Fatal("buildAndServe should succeed for valid main package")
	}
	must(os.Stat(DevServerBinaryPath(rt)))(t)
	var got []byte
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(filepath.Join(dir, "started")); err == nil && len(b) > 0 {
			got = b
			break
		}
	}
	if string(got) != "1 localhost:0 --addr localhost:0" {
		t.Fatalf("child saw %q", got)
	}
}

func TestBuildAndServeBuildFails(t *testing.T) {
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\nthis is not go\n")
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module devtest\n\ngo 1.21\n")
	rt := must(isolation.Resolve(dir))(t)
	if _, ok, _, _ := runBuildAndServeCap(t, dir, ".", "localhost:0", rt, false, nil); ok {
		t.Fatal("buildAndServe should return false on build failure")
	}
}

func TestDesktopRunEnvConstruction(t *testing.T) {
	env := BuildDevChildEnv([]string{"GOFASTR_DEV=0", "HOME=/x"}, "")
	if len(env) != 2 || env[0] != "GOFASTR_DEV=1" || env[1] != "HOME=/x" || strings.HasPrefix(env[len(env)-1], "PORT=") {
		t.Fatalf("env = %v", env)
	}
}

func TestDevRebuildBlocksOnA11yFindings(t *testing.T) {
	root := clitest.WriteA11yTree(t, map[string]string{"app/screen.go": clitest.BadScreen})
	rt := must(isolation.Resolve(root))(t)
	var mu sync.Mutex
	var cmd *exec.Cmd
	if buildAndServe(root, ".", "localhost:0", rt, &mu, &cmd, false, nil, nil) {
		t.Fatal("buildAndServe started a server despite a11y findings")
	}
}

func TestDevA11yGateSkippedWithNoA11y(t *testing.T) {
	root := clitest.WriteA11yTree(t, map[string]string{"app/screen.go": clitest.BadScreen})
	if !devA11yGate(root, true, io.Discard) {
		t.Fatal("--no-a11y must skip gate")
	}
	if devA11yGate(root, false, io.Discard) {
		t.Fatal("gate must block without --no-a11y")
	}
}

func TestDevSandboxGateIgnoresNoA11y(t *testing.T) {
	root := clitest.WriteA11yTree(t, map[string]string{"app/screen.ui.go": "package app\n\nfunc render() { go func() {}() }\n"})
	var mu sync.Mutex
	var cmd *exec.Cmd
	out := &holdOutput{}
	var ok bool
	clitest.CovT_capOutput(t, func() { ok = buildGatesAndBinary(root, ".", nil, &mu, &cmd, true, out, nil) })
	if ok || !strings.Contains(out.String(), "screen.ui.go") {
		t.Fatalf("sandbox gate failed: ok=%v out=%s", ok, out.String())
	}
}

func TestParseDevFlagsRefusesBadAddr(t *testing.T) {
	for _, args := range [][]string{
		{"-p", "abc"}, {"-p", "99999"}, {"-p=-1"}, {"-p="}, {"--addr=localhost:"},
		{"--addr", "localhost:http"}, {"--addr", "localhost"}, {"--addr", "70000"}, {"--addr="},
	} {
		if addr, _, _, _, err := parseDevFlags(args, &devShareOptions{}); err == nil {
			t.Errorf("parseDevFlags(%q) accepted addr %q", args, addr)
		}
	}
	for _, args := range [][]string{{"-p", "0"}, {"-p", "65535"}, {"--addr", "9000"}, {"--addr", ":9000"}, {"--addr", "[::1]:9000"}, {"--addr", "127.0.0.1:9000"}} {
		if _, _, _, _, err := parseDevFlags(args, &devShareOptions{}); err != nil {
			t.Errorf("parseDevFlags(%q): %v", args, err)
		}
	}
}

func TestDevRefusesMissingDir(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	writeDevFile(t, file, "")
	for _, dir := range []string{filepath.Join(t.TempDir(), "missing"), file} {
		type res struct {
			code int
			out  string
		}
		done := make(chan res, 1)
		go func() {
			var r res
			r.out = clitest.CovT_capOutput(t, func() {
				r.code = clitest.CovT_capExit(t, func() { RunDev([]string{"--dir", dir, "-p", "0", "--no-a11y"}) })
			})
			done <- r
		}()
		select {
		case r := <-done:
			if r.code != 1 || !strings.Contains(r.out, dir) || strings.Contains(r.out, "Dev server with hot reload") || (dir == file && !strings.Contains(r.out, "is not a directory")) {
				t.Errorf("dev --dir %s: exit=%d out=%s", dir, r.code, r.out)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("dev --dir %s is still running", dir)
		}
	}
}

func TestScanModTimesPicksUpAllAssetTypes(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"main.go": "package main", "app.js": "// JS", "theme.css": "/* CSS */", "index.html": "<html></html>", "llm.md": "# doc",
	} {
		writeDevFile(t, filepath.Join(dir, name), body)
	}
	result := ScanModTimes(dir)
	if len(result) != 5 {
		t.Fatalf("scanModTimes found %d files, want 5: %+v", len(result), result)
	}
	resolved := must(filepath.EvalSymlinks(dir))(t)
	expected := map[string]bool{}
	for _, n := range []string{"main.go", "app.js", "theme.css", "index.html", "llm.md"} {
		expected[filepath.Join(resolved, n)] = true
	}
	for path := range result {
		if !expected[path] {
			t.Errorf("unexpected file in scan result: %s", path)
		}
	}
}

func TestDevNamesANonMainPackage(t *testing.T) {
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module devlib\n\ngo 1.21\n")
	writeDevFile(t, filepath.Join(dir, "lib.go"), "package devlib\n\nfunc X() int { return 1 }\n")
	rt := must(isolation.Resolve(dir))(t)
	t.Cleanup(func() { _ = os.Remove(DevServerBinaryPath(rt)) })
	out, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", "localhost:0", rt, true, nil)
	KillServer(mu, cmd)
	if ok || !strings.Contains(out, "package devlib, not a main package") || !strings.Contains(out, "--pkg") {
		t.Fatalf("non-main package output mismatch (ok=%v):\n%s", ok, out)
	}
}

func TestDevGoCommandsRunNoGit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("git recorder is a shell script")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	treetest.Write(t, root, map[string]string{"go.mod": "module example.com/vcs\n\ngo 1.22\n", "main.go": "package main\n\nfunc main() {}\n"})
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "x"}} {
		cmd := exec.Command(realGit, args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	noErr(t, os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho \"$@\" >> \"$GIT_RECORDER_CALLS\"\nexec \"$GIT_RECORDER_REAL\" \"$@\"\n"), 0o755))
	for k, v := range map[string]string{"PATH": bin + string(os.PathListSeparator) + os.Getenv("PATH"), "GIT_RECORDER_CALLS": calls, "GIT_RECORDER_REAL": realGit, "GOFLAGS": "", "TMPDIR": t.TempDir()} {
		t.Setenv(k, v)
	}
	noGit := func(step string) {
		t.Helper()
		if got, err := os.ReadFile(calls); err == nil {
			t.Errorf("%s ran git:\n%s", step, got)
			_ = os.Remove(calls)
		}
	}
	must(listDeps(context.Background(), root, ".", nil))(t)
	noGit("listDeps")
	if name := must(project.PackageName(context.Background(), root, ".", 0))(t); name != "main" {
		t.Fatalf("PackageName = %q", name)
	}
	noGit("PackageName")
	var cmd *exec.Cmd
	if !buildGatesAndBinary(root, ".", nil, &sync.Mutex{}, &cmd, true, io.Discard, nil) {
		t.Fatal("dev build failed")
	}
	noGit("dev go build")
}

func devPkgModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module devtest\n\ngo 1.21\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "internal", "greet", "greet.go"), "package greet\n\nfunc Msg() string { return \"hi\" }\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "cmd", "app", "main.go"),
		"package main\n\nimport (\n\t\"os\"\n\t\"time\"\n\n\t\"devtest/internal/greet\"\n)\n\nfunc main() {\n\t_ = os.WriteFile(\"ran-here.txt\", []byte(greet.Msg()), 0o644)\n\ttime.Sleep(time.Hour)\n}\n")
	return dir
}

func TestBuildAndServeWithPkgKeepsProjectRootAsCwd(t *testing.T) {
	dir := devPkgModule(t)
	rt := must(isolation.Resolve(dir))(t)
	t.Cleanup(func() { _ = os.Remove(DevServerBinaryPath(rt)) })
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, "./cmd/app", "localhost:0", rt, false, nil)
	defer KillServer(mu, cmd)
	if !ok {
		t.Fatal("buildAndServe(--pkg ./cmd/app) failed")
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "ran-here.txt")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "cmd", "app", "ran-here.txt")); err == nil {
				t.Fatal("server ran with cwd=cmd/app")
			}
			return
		}
	}
	t.Fatal("timed out waiting for ran-here.txt")
}

func TestScanModTimesWatchesInternalForCmdLayout(t *testing.T) {
	dir := devPkgModule(t)
	prev := ScanModTimes(dir)
	internal := must(filepath.EvalSymlinks(filepath.Join(dir, "internal", "greet", "greet.go")))(t)
	if _, tracked := prev[internal]; !tracked {
		t.Fatalf("internal/ missing from scan: %d files", len(prev))
	}
	time.Sleep(10 * time.Millisecond)
	clitest.WriteFileAll(t, internal, "package greet\n\nfunc Msg() string { return \"edited\" }\n")
	if !Changed(prev, ScanModTimes(dir)) {
		t.Fatal("editing internal/ did not trigger rebuild")
	}
}

func TestBuildAndServePkgDefaultsToDir(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module devtest\n\ngo 1.21\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "main.go"), "package main\n\nimport \"time\"\n\nfunc main() { time.Sleep(time.Hour) }\n")
	rt := must(isolation.Resolve(dir))(t)
	t.Cleanup(func() { _ = os.Remove(DevServerBinaryPath(rt)) })
	_, ok, mu, cmd := runBuildAndServeCap(t, dir, ".", "localhost:0", rt, false, nil)
	defer KillServer(mu, cmd)
	if !ok {
		t.Fatal("root-layout module failed with pkg=\".\"")
	}
}

func TestBuildHeartbeatSaysStillBuilding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sleep")
	}
	saved := heartbeatEvery
	heartbeatEvery = 20 * time.Millisecond
	t.Cleanup(func() { heartbeatEvery = saved })
	var err error
	out := clitest.CovT_capStdout(t, func() { err = RunBuildWithHeartbeat(exec.Command("sleep", "0.2"), "./cmd/app", nil) })
	if err != nil || !strings.Contains(out, "Building ./cmd/app") {
		t.Errorf("err=%v out=%q", err, out)
	}
}

func TestDevTimingDefaults(t *testing.T) {
	if killGrace != 5*time.Second || heartbeatEvery != 10*time.Second {
		t.Errorf("timing defaults killGrace=%v heartbeatEvery=%v", killGrace, heartbeatEvery)
	}
}

func TestDevServerBinDirIsPrivate(t *testing.T) {
	dir := DevServerBinDir()
	info := must(os.Stat(dir))(t)
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("%s mode %v, want 0700", dir, info.Mode().Perm())
	}
	suffix, ok := strings.CutPrefix(filepath.Base(dir), "gofastr-dev-server-")
	if _, err := strconv.ParseUint(suffix, 10, 64); !ok || err != nil || filepath.Dir(dir) != filepath.Clean(os.TempDir()) {
		t.Errorf("%s is not a random temp dir", dir)
	}
}

func TestIsolatedBinaryPathsDiffer(t *testing.T) {
	for _, key := range []string{"GOFASTR_ISOLATION", "GOFASTR_ISOLATION_APPLIED", "GOFASTR_ISOLATION_ID"} {
		t.Setenv(key, "")
	}
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, ".git"), "gitdir: "+filepath.Join(t.TempDir(), ".git", "worktrees", "feature")+"\n")
	writeDevFile(t, filepath.Join(dir, "gofastr.settings.yml"), "isolation:\n  enabled: true\n")
	rt, _, err := resolveDevIsolation(dir, "localhost:8080")
	if err != nil || !rt.Active() {
		t.Fatalf("isolation %v, %v", rt.Active(), err)
	}
	plain, isolated := DevServerBinaryPath(nil), DevServerBinaryPath(rt)
	if filepath.Dir(plain) != DevServerBinDir() || filepath.Dir(isolated) != DevServerBinDir() || plain == isolated || !strings.Contains(isolated, rt.ID()) {
		t.Errorf("binary paths %q and %q", plain, isolated)
	}
}

func TestDevServerBinaryPathUnguessable(t *testing.T) {
	rt := must(isolation.Resolve(t.TempDir()))(t)
	p, p2 := DevServerBinaryPath(rt), DevServerBinaryPath(rt)
	dir, base := filepath.Dir(p), filepath.Base(p)
	predicted := fmt.Sprintf("gofastr-dev-server-%d", os.Getpid())
	if rt.Active() {
		predicted += "-" + rt.ID()
	}
	if runtime.GOOS == "windows" {
		predicted += ".exe"
	}
	privateDir := false
	if dir != filepath.Clean(os.TempDir()) {
		if info, err := os.Stat(dir); err == nil && info.IsDir() && info.Mode().Perm() == 0o700 {
			privateDir = true
		}
	}
	if base == predicted && p == p2 && !privateDir {
		t.Errorf("devServerBinaryPath returned predictable %q", p)
	}
}

func TestDevShutsDownOnHangup(t *testing.T) {
	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if !slices.Contains(ShutdownSignals, sig) {
			t.Errorf("gofastr dev does not shut down cleanly on %v", sig)
		}
	}
}

func TestKillServerLetsAppDrain(t *testing.T) {
	skipOnWindows(t)
	c := exec.Command("sh", "-c", `trap 'sleep 0.3; exit 0' TERM; while :; do sleep 0.05; done`)
	waited := startReaped(t, c)
	time.Sleep(100 * time.Millisecond)
	var mu sync.Mutex
	KillServer(&mu, &c)
	noErr(t, <-waited)
}

func TestKillServerReturnsOnExit(t *testing.T) {
	skipOnWindows(t)
	c := exec.Command("sleep", "30")
	waited := startReaped(t, c)
	var mu sync.Mutex
	start := time.Now()
	KillServer(&mu, &c)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("KillServer took %v", took)
	}
	<-waited
}

func TestKillServerKillsAfterGrace(t *testing.T) {
	skipOnWindows(t)
	prev := killGrace
	killGrace = 400 * time.Millisecond
	t.Cleanup(func() { killGrace = prev })
	c := exec.Command("sh", "-c", `trap '' TERM; while :; do sleep 0.05; done`)
	waited := startReaped(t, c)
	time.Sleep(100 * time.Millisecond)
	var mu sync.Mutex
	start := time.Now()
	KillServer(&mu, &c)
	select {
	case err := <-waited:
		if err == nil || time.Since(start) < killGrace {
			t.Fatalf("unexpected kill result: err=%v took=%v", err, time.Since(start))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("app outlived grace")
	}
}

func TestShutdownInterruptsBuild(t *testing.T) {
	skipOnWindows(t)
	interrupt := make(chan struct{})
	time.AfterFunc(100*time.Millisecond, func() { close(interrupt) })
	start := time.Now()
	if err := RunBuildWithHeartbeat(exec.Command("sleep", "30"), "test", interrupt); !errors.Is(err, ErrBuildInterrupted) || time.Since(start) > 3*time.Second {
		t.Fatalf("err=%v took=%v", err, time.Since(start))
	}
}

func TestWatcherSkipsHiddenAndOutput(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".proj")
	for _, f := range []string{"main.go", "internal/app/app.go", ".claude/worktrees/agent-1/main.go", ".gofastr/state.md", "dist/bundle.js", "gen/models.go", "node_modules/x/index.js"} {
		writeDevFile(t, filepath.Join(root, filepath.FromSlash(f)), "x")
	}
	if got := watched(root, &Watch{dir: root}); !slices.Equal(got, []string{"internal/app/app.go", "main.go"}) {
		t.Fatalf("watched %v", got)
	}
}

func TestBuildAfterSignalIsInterrupted(t *testing.T) {
	skipOnWindows(t)
	interrupt := make(chan struct{})
	close(interrupt)
	for range 20 {
		build := exec.Command("true")
		if err := RunBuildWithHeartbeat(build, "test", interrupt); !errors.Is(err, ErrBuildInterrupted) || build.Process != nil {
			t.Fatalf("build after signal: err=%v proc=%v", err, build.Process)
		}
	}
}

func TestFirstSnapshotKeepsPreBuildTimes(t *testing.T) {
	old, since, saved := time.Unix(1_000, 0), time.Unix(1_500, 0), time.Unix(2_000, 0)
	before := map[string]time.Time{"screens.go": old, "gone.go": old}
	after := map[string]time.Time{"screens.go": saved, "build/x.cgo1.go": saved}
	if !Changed(FirstSnapshot(before, after, since), after) {
		t.Fatal("save/removal during build missed")
	}
	kept := map[string]time.Time{"screens.go": old, "gone.go": old, "gen/api.go": old}
	if Changed(FirstSnapshot(before, kept, since), kept) {
		t.Fatal("untouched gen/ file marked changed")
	}
	kept["gen/api.go"] = saved
	if !Changed(FirstSnapshot(before, kept, since), kept) {
		t.Fatal("gen/ file saved during build missed")
	}
}

func TestKillAtOnceWaitsForExit(t *testing.T) {
	prev := noSIGTERM
	noSIGTERM = true
	t.Cleanup(func() { noSIGTERM = prev })
	for range 5 {
		c := exec.Command("sleep", "30")
		waited := startReaped(t, c)
		p := c.Process
		var mu sync.Mutex
		KillServer(&mu, &c)
		if !processExited(p) {
			t.Fatal("KillServer returned before app exited")
		}
		<-waited
	}
}

func TestResolveDevIsolationRemapsAddrAndChildEnv(t *testing.T) {
	for _, key := range []string{"GOFASTR_ISOLATION", "GOFASTR_ISOLATION_APPLIED", "GOFASTR_ISOLATION_ID", "GOFASTR_ISOLATION_PORT_8080"} {
		t.Setenv(key, "")
	}
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, ".git"), "gitdir: "+filepath.Join(t.TempDir(), ".git", "worktrees", "feature")+"\n")
	writeDevFile(t, filepath.Join(dir, "gofastr.settings.yml"), "isolation:\n  enabled: true\n  port:\n    offset: 1000\n    range: 1\n    scan: 0\n")
	rt, addr, err := resolveDevIsolation(dir, "localhost:8080")
	noErr(t, err)
	if !rt.Active() || addr != "localhost:9080" {
		t.Fatalf("active=%v addr=%q", rt.Active(), addr)
	}
	env := devEnvMap(rt.Env([]string{"PORT=localhost:8080"}))
	if env["PORT"] != "localhost:9080" || env["GOFASTR_ISOLATION_APPLIED"] != "1" || env["GOFASTR_ISOLATION_PORT_8080"] != "9080" {
		t.Fatalf("child env = %#v", env)
	}
}

func TestParseDevFlagsAcceptsEqualsAndSpaceForms(t *testing.T) {
	for _, tc := range []struct {
		name           string
		args           []string
		addr, dir, pkg string
		noA11y         bool
	}{
		{"addr equals", []string{"--addr=localhost:9090"}, "localhost:9090", ".", ".", false},
		{"addr space", []string{"--addr", "localhost:9090"}, "localhost:9090", ".", ".", false},
		{"p equals", []string{"-p=9090"}, "localhost:9090", ".", ".", false},
		{"p space", []string{"-p", "9090"}, "localhost:9090", ".", ".", false},
		{"dir equals", []string{"--dir=./app"}, "localhost:8080", "./app", ".", false},
		{"dir space", []string{"--dir", "./app"}, "localhost:8080", "./app", ".", false},
		{"pkg equals", []string{"--pkg=./cmd/srv"}, "localhost:8080", ".", "./cmd/srv", false},
		{"pkg space", []string{"--pkg", "./cmd/srv"}, "localhost:8080", ".", "./cmd/srv", false},
		{"no-a11y", []string{"--no-a11y"}, "localhost:8080", ".", ".", true},
		{"combined", []string{"--addr=:9000", "--dir=app", "--pkg=./cmd/srv", "--no-a11y"}, ":9000", "app", "./cmd/srv", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr, dir, pkg, noA11y, err := parseDevFlags(tc.args, &devShareOptions{})
			if err != nil || addr != tc.addr || dir != tc.dir || pkg != tc.pkg || noA11y != tc.noA11y {
				t.Fatalf("parseDevFlags(%v) = (%q,%q,%q,%v,%v)", tc.args, addr, dir, pkg, noA11y, err)
			}
		})
	}
}

func TestParseDevFlagsRefusesTypos(t *testing.T) {
	for _, args := range [][]string{{"--addr", "--no-a11y"}, {"--dir", "-p", "9000"}, {"--adr=:9000"}, {"--no-a11y=false"}, {"--addr=:9000", "-p", "9001"}} {
		if _, _, _, _, err := parseDevFlags(args, &devShareOptions{}); err == nil {
			t.Errorf("parseDevFlags(%q) accepted", args)
		}
	}
}

func countEnvPrefix(env []string, prefix string) (first string, count int) {
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			if count == 0 {
				first = strings.TrimPrefix(kv, prefix)
			}
			count++
		}
	}
	return first, count
}

func TestBuildDevChildEnvOverridesParentDisable(t *testing.T) {
	out := BuildDevChildEnv([]string{"PATH=/usr/bin", "GOFASTR_DEV=0", "HOME=/tmp"}, "localhost:8080")
	first, count := countEnvPrefix(out, "GOFASTR_DEV=")
	got := devEnvMap(out)
	if first != "1" || count != 1 || got["PATH"] != "/usr/bin" || got["HOME"] != "/tmp" {
		t.Fatalf("env = %v", out)
	}
}

func TestBuildDevChildEnvInjectsResolvedPort(t *testing.T) {
	out := BuildDevChildEnv([]string{"PATH=/usr/bin", "PORT=localhost:8080", "HOME=/tmp"}, "localhost:9000")
	_, count := countEnvPrefix(out, "PORT=")
	got := devEnvMap(out)
	if got["PORT"] != "localhost:9000" || count != 1 || got["GOFASTR_DEV"] != "1" || got["PATH"] != "/usr/bin" || got["HOME"] != "/tmp" {
		t.Fatalf("env = %v", out)
	}
}

func TestBuildDevChildEnvNoAddrLeavesPortUntouched(t *testing.T) {
	if got := devEnvMap(BuildDevChildEnv([]string{"PORT=localhost:8080", "HOME=/tmp"}, "")); got["PORT"] != "localhost:8080" {
		t.Fatalf("PORT = %q", got["PORT"])
	}
}

func TestScanModTimesPicksUpWatchedExtensions(t *testing.T) {
	for _, ext := range []string{".go", ".js", ".css", ".html", ".md"} {
		t.Run(ext, func(t *testing.T) {
			dir := t.TempDir()
			writeDevFile(t, filepath.Join(dir, "file"+ext), "watched")
			if len(ScanModTimes(dir)) != 1 {
				t.Fatalf("%s not watched", ext)
			}
		})
	}
}

func TestScanModTimesIgnoresVendorGitNodeModules(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{"main.go", "vendor/v.go", ".git/g.go", "node_modules/n.go"} {
		writeDevFile(t, filepath.Join(dir, filepath.FromSlash(rel)), "package x")
	}
	if got := ScanModTimes(dir); len(got) != 1 {
		t.Fatalf("got %d files: %+v", len(got), got)
	}
}

func TestChangedDetectsModifiedFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "main.go")
	writeDevFile(t, p, "package main")
	prev := ScanModTimes(dir)
	writeDevFile(t, p, "package main // modified")
	future := time.Now().Add(time.Second)
	_ = os.Chtimes(p, future, future)
	if !Changed(prev, ScanModTimes(dir)) {
		t.Fatal("modified file not detected")
	}
}

func TestChangedDetectsDeletedFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "main.go")
	writeDevFile(t, p, "package main")
	prev := ScanModTimes(dir)
	_ = os.Remove(p)
	if !Changed(prev, ScanModTimes(dir)) {
		t.Fatal("deleted file not detected")
	}
}

type devExample struct {
	dir, path  string
	wantStatus int
}

var (
	devExamples     = []devExample{{"meridian", "/", http.StatusOK}, {"site", "/examples", http.StatusOK}}
	bannerAddr      = regexp.MustCompile(`Server at (http://[^\s]+)`)
	devFatalMarkers = []string{"Initial build failed", "Server exited"}
)

const (
	devWaitStall = 45 * time.Second
	devWaitCap   = 5 * time.Minute
)

//gofastr:test-reads examples/
func TestE2E_DevLoop_Examples(t *testing.T) {
	if testing.Short() {
		t.Skip("dev-loop e2e: builds and serves every example")
	}
	repoRoot := must(filepath.Abs(filepath.Join("..", "..", "..", "..")))(t)
	bin := clitest.BuildGofastrBinary(t)
	for _, ex := range devExamples {
		t.Run(ex.dir, func(t *testing.T) { runDevLoopExample(t, bin, filepath.Join(repoRoot, "examples", ex.dir), ex) })
	}
}

func runDevLoopExample(t *testing.T, bin, dir string, ex devExample) {
	t.Helper()
	port := clitest.NextE2EPort(t)
	env := append(append(os.Environ(), clitest.DevTempEnv(t)...),
		"GOFASTR_ISOLATION=off",
		"ADMIN_SEED_PASSWORD=dev-loop-examples-admin-seed-2026", // not-a-secret: test fixture
		"GOFASTR_SERVICE_DATA_DIR="+shortStateDir(t),
	)
	prewarmExampleBuild(t, dir, env)
	ctx, cancel := context.WithCancel(context.Background())
	dev := exec.CommandContext(ctx, bin, "dev", "-p", port, "--dir", dir, "--no-a11y")
	dev.Env = env
	var out clitest.SyncBuffer
	dev.Stdout, dev.Stderr = &out, &out
	clitest.ConfigureTestProcessGroup(dev)
	noErr(t, dev.Start())
	devDone := make(chan error, 1)
	go func() { devDone <- dev.Wait() }()
	t.Cleanup(func() {
		_ = clitest.KillTestProcessTree(dev)
		cancel()
		select {
		case <-devDone:
		default:
		}
	})
	base := waitForBanner(t, &out, devDone, 30*time.Second)
	if want := "http://localhost:" + port; base != want {
		t.Fatalf("banner %s, want %s:\n%s", base, want, clitest.Clip(out.String()))
	}
	if status := waitForDevServe(t, base+ex.path, &out, devDone); status != ex.wantStatus {
		t.Fatalf("GET %s status %d, want %d:\n%s", base+ex.path, status, ex.wantStatus, clitest.Clip(out.String()))
	}
}

func shortStateDir(t *testing.T) string {
	t.Helper()
	base := ""
	if runtime.GOOS != "windows" {
		base = "/tmp"
	}
	dir := must(os.MkdirTemp(base, "svc"))(t)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func prewarmExampleBuild(t *testing.T, dir string, env []string) {
	t.Helper()
	build := BuildCommand(filepath.Join(t.TempDir(), "prewarm"), ".")
	build.Dir, build.Env = dir, env
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("prewarm go build in %s: %v\n%s", dir, err, clitest.Clip(string(out)))
	}
}

func waitForBanner(t *testing.T, devOut *clitest.SyncBuffer, devDone <-chan error, timeout time.Duration) string {
	t.Helper()
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if m := bannerAddr.FindStringSubmatch(devOut.String()); m != nil {
			return m[1]
		}
		select {
		case err := <-devDone:
			t.Fatalf("gofastr dev exited (%v) before banner:\n%s", err, clitest.Clip(devOut.String()))
		default:
		}
	}
	t.Fatalf("no banner within %s:\n%s", timeout, clitest.Clip(devOut.String()))
	return ""
}

func probeDevURL(t *testing.T, client *http.Client, url string, devOut *clitest.SyncBuffer) (int, string, bool) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		return 0, err.Error(), false
	}
	hold := resp.Header.Get("X-Gofastr-Dev")
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if hold == "" {
		return resp.StatusCode, "", true
	}
	if hold == holdBuilding {
		return 0, "gofastr dev still building", false
	}
	t.Fatalf("gofastr dev answered %s with %s page:\n%s\ndev output:\n%s", url, hold, body, clitest.Clip(devOut.String()))
	return 0, "", false
}

func waitForDevServe(t *testing.T, url string, devOut *clitest.SyncBuffer, devDone <-chan error) int {
	t.Helper()
	capEnd, fresh, seen := time.Now().Add(devWaitCap), time.Now(), len(devOut.String())
	client := &http.Client{Timeout: 5 * time.Second}
	for {
		if status, lastErr, ok := probeDevURL(t, client, url, devOut); ok {
			return status
		} else {
			out := devOut.String()
			checkDevServeHealth(t, url, out, lastErr, devDone)
			if len(out) != seen {
				seen, fresh = len(out), time.Now()
			}
			if time.Since(fresh) >= devWaitStall || time.Now().After(capEnd) {
				t.Fatalf("gofastr dev stalled/timed out for %s (last error: %s):\n%s", url, lastErr, clitest.Clip(out))
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
}

func checkDevServeHealth(t *testing.T, url, out, lastErr string, devDone <-chan error) {
	t.Helper()
	select {
	case err := <-devDone:
		t.Fatalf("gofastr dev exited (%v) before answering %s (last: %s):\n%s", err, url, lastErr, clitest.Clip(out))
	default:
	}
	for _, marker := range devFatalMarkers {
		if strings.Contains(out, marker) {
			t.Fatalf("%s, so %s will never answer:\n%s", marker, url, clitest.Clip(out))
		}
	}
}
