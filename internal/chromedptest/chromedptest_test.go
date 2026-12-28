//gofastr:test-reads *_test.go importers:github.com/chromedp/chromedp
//gofastr:test-reads importers:github.com/chromedp/chromedp

package chromedptest

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// TestHandBootedChromeKeepsLaunchAllowance: code that boots Chrome itself
// instead of through Context must still raise chromedp's 20s DevTools
// websocket-URL read, which a websocket start waits on. Under parallel
// package load a cold Chrome on a CI runner misses it: the test fails with
// "websocket url timeout reached" (core-ui/ownstyle, PR #482) while
// asserting nothing. It reads every .go file, not only tests: the axe gate, the eval
// runner and the PDF battery boot Chrome from library code. This
// package's own launcher is left out; its tests cover it directly.
func TestHandBootedChromeKeepsLaunchAllowance(t *testing.T) {
	root := filepath.Join("..", "..")
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return skipUnscannedDir(root, path, d.Name())
		}
		lacks, err := goFileLacksLaunchAllowance(path)
		if lacks {
			bad = append(bad, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range bad {
		t.Errorf("%s boots Chrome on chromedp's short start waits: use chromedptest.Context, or pass chromedp.WSURLReadTimeout and chromedp.StartTimeout to the allocator that starts Chrome", p)
	}
}

// TestLibraryChromeStartIsBounded: library code that boots Chrome bounds
// the start with StartWithin, or is listed in startUnderDeadline. Over the pipe transport chromedp waits for Chrome's first answer with
// no limit, so a Chrome that starts and never answers would hang the a11y
// audit or the eval runner forever.
func TestLibraryChromeStartIsBounded(t *testing.T) {
	bad, err := libraryFilesWithUnboundedStart(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range bad {
		t.Errorf("%s starts Chrome with no limit on the wait: start it with chromedptest.StartWithin", p)
	}
	for p := range startUnderDeadline {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("startUnderDeadline lists %s, which is gone: %v", p, err)
		}
	}
}

// libraryFilesWithUnboundedStart walks root for non-test Go files, outside
// startUnderDeadline, that boot Chrome without StartWithin.
func libraryFilesWithUnboundedStart(root string) ([]string, error) {
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return skipUnscannedDir(root, path, d.Name())
		}
		lacks, err := libraryFileLacksStartBound(path)
		if lacks {
			bad = append(bad, path)
		}
		return err
	})
	return bad, err
}

// libraryFileLacksStartBound reports whether path is a non-test Go file,
// not listed in startUnderDeadline, that boots Chrome without StartWithin.
func libraryFileLacksStartBound(path string) (bool, error) {
	if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
		return false, nil
	}
	if _, ok := startUnderDeadline[filepath.ToSlash(path)]; ok {
		return false, nil
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return lacksStartBound(string(src)), nil
}

// startUnderDeadline lists library files whose Chrome lives entirely
// under a context deadline, which kills Chrome with it, so a hung start
// ends there. Keys are paths from this package's directory.
var startUnderDeadline = map[string]string{
	"../../battery/print/chromepdf/chromepdf.go": "each render, start included, runs under opts.Timeout and Chrome exits with it",
}

// lacksStartBound reports whether a file boots Chrome more times than it
// starts one through StartWithin.
func lacksStartBound(src string) bool {
	return strings.Count(src, "chromedp.NewExecAllocator(") > strings.Count(src, "StartWithin(")
}

// skipUnscannedDir answers filepath.SkipDir for a directory the gate
// does not read, and nil for one it walks into.
func skipUnscannedDir(root, path, name string) error {
	// Hidden and "_" directories are tooling state and scratch
	// packages; Go skips the same ones.
	if path != root && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
		return filepath.SkipDir
	}
	switch name {
	case "node_modules", "dist", "testdata":
		return filepath.SkipDir
	}
	if path == filepath.Join(root, "internal", "chromedptest") {
		return filepath.SkipDir
	}
	return nil
}

// goFileLacksLaunchAllowance reports whether path is a .go file that
// boots Chrome more times than it raises the start wait.
func goFileLacksLaunchAllowance(path string) (bool, error) {
	if !strings.HasSuffix(path, ".go") {
		return false, nil
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return lacksLaunchAllowance(string(src)), nil
}

// lacksLaunchAllowance reports whether a file boots Chrome more times
// than it raises either start wait: the websocket-URL read, and the pipe
// transport's first-answer wait, which chromedp caps at 30s since
// v0.24.8 unless chromedp.StartTimeout raises it. Counting per call, not
// per file: a file with two allocators and one allowance still has a
// call on the default.
func lacksLaunchAllowance(src string) bool {
	boots := strings.Count(src, "chromedp.NewExecAllocator(")
	return boots > strings.Count(src, "chromedp.WSURLReadTimeout(") ||
		boots > strings.Count(src, "chromedp.StartTimeout(")
}

func TestLaunchAllowanceCountsEachAllocator(t *testing.T) {
	const boot = "chromedp.NewExecAllocator(ctx, opts...)\n"
	const ws = "chromedp.WSURLReadTimeout(90*time.Second),\n"
	const start = "chromedp.StartTimeout(90*time.Second),\n"
	const allow = ws + start
	for _, tc := range []struct {
		name string
		src  string
		want bool
	}{
		{"no browser", "package x\n", false},
		{"one boot, no allowance", boot, true},
		{"one boot, allowance", allow + boot, false},
		{"two boots, one allowance", allow + boot + boot, true},
		{"two boots, two allowances", allow + boot + allow + boot, false},
		{"one boot, websocket read only", ws + boot, true},
		{"one boot, start wait only", start + boot, true},
	} {
		if got := lacksLaunchAllowance(tc.src); got != tc.want {
			t.Errorf("%s: lacksLaunchAllowance = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// originServer serves one blank page, so every Context below navigates to
// the same origin and would see that origin's cookies and storage if they
// leaked between BrowserContexts.
func originServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><title>origin</title><p>origin</p>"))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// chromePID is the process ID of the Chrome behind ctx.
func chromePID(t *testing.T, ctx context.Context) int {
	t.Helper()
	proc := chromedp.FromContext(ctx).Browser.Process()
	if proc == nil {
		t.Fatal("no chrome process behind the context")
	}
	return proc.Pid
}

// TestContextsAreIsolated: two Context calls share one Chrome but not its
// state. A cookie and a localStorage entry written in the first window are
// absent from the second, on the same origin, while the first is still open.
func TestContextsAreIsolated(t *testing.T) {
	url := originServer(t)
	first := Context(t)
	if err := chromedp.Do(first,
		chromedp.Navigate(url),
		chromedp.Evaluate[chromedp.Void](`document.cookie = "leak=1; path=/"; localStorage.setItem("leak", "1")`),
	); err != nil {
		t.Fatal(err)
	}
	var cookie, stored string
	if err := chromedp.Do(first, EvalInto(`document.cookie + "|" + localStorage.getItem("leak")`, &cookie)); err != nil {
		t.Fatal(err)
	}
	if cookie != "leak=1|1" {
		t.Fatalf("first window did not keep its own state: %q", cookie)
	}

	second := Context(t)
	if err := chromedp.Do(second,
		chromedp.Navigate(url),
		EvalInto(`document.cookie`, &cookie),
		EvalInto(`String(localStorage.getItem("leak"))`, &stored),
	); err != nil {
		t.Fatal(err)
	}
	if cookie != "" {
		t.Errorf("second window sees the first window's cookie: %q", cookie)
	}
	if stored != "null" {
		t.Errorf("second window sees the first window's localStorage: %q", stored)
	}
}

// TestChildTabSharesTheTestsState: a tab opened from the returned context
// with chromedp.NewContext lands in the test's BrowserContext, so a test
// that opens a second tab (cross-tab storage, BroadcastChannel) still sees
// its own state there.
func TestChildTabSharesTheTestsState(t *testing.T) {
	url := originServer(t)
	ctx := Context(t)
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url),
		chromedp.Evaluate[chromedp.Void](`localStorage.setItem("shared", "1")`),
	); err != nil {
		t.Fatal(err)
	}
	tab, cancel := chromedp.NewContext(ctx)
	defer cancel()
	var stored string
	if err := chromedp.Do(tab,
		chromedp.Navigate(url),
		EvalInto(`String(localStorage.getItem("shared"))`, &stored),
	); err != nil {
		t.Fatal(err)
	}
	if stored != "1" {
		t.Errorf("child tab does not share the test's localStorage: %q", stored)
	}
}

// TestContextsShareOneChrome: calls with the same allocator options reuse
// one Chrome process; a call with different flags gets its own.
func TestContextsShareOneChrome(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	a := chromePID(t, Context(t))
	b := chromePID(t, Context(t, WindowSize(390, 844)))
	if a != b {
		t.Errorf("same options started two Chromes: pids %d and %d", a, b)
	}
	c := chromePID(t, Context(t, AllocatorOptions(chromedp.Flag("lang", "fr"))))
	if c == a {
		t.Errorf("different allocator flags reused the shared Chrome (pid %d)", a)
	}
}

// pooled returns the shared Chrome for the default options, which the
// caller's earlier Context call started.
func pooled(t *testing.T) *browser {
	t.Helper()
	key, _ := allocatorKey(nil)
	poolMu.Lock()
	defer poolMu.Unlock()
	b := pool[key]
	if b == nil {
		t.Fatal("no shared Chrome in the pool")
	}
	return b
}

// TestDeadChromeIsReplaced: when the shared Chrome dies, no later caller is
// handed it.
//
//   - "liveness check": the pool is held while Chrome dies, so the idle
//     watcher cannot drop it first, and acquire (which has no retry) must
//     see the dropped connection itself and start a fresh Chrome.
//   - "idle watcher": nobody calls acquire; the watcher alone must take
//     the dead Chrome out of the pool and disarm its reaper.
//   - "while opening": Context is called at once, before chromedp has
//     noticed, so the failed window open and its retry catch it.
func TestDeadChromeIsReplaced(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	t.Run("liveness check", deadChromeFailsTheLivenessCheck)
	t.Run("idle watcher", deadChromeLeavesThePoolIdle)
	t.Run("failed open retries on a fresh Chrome", failedOpenRetriesOnAFreshChrome)
}

func deadChromeFailsTheLivenessCheck(t *testing.T) {
	ctx := Context(t)
	key, _ := allocatorKey(nil)
	cb := chromedp.FromContext(ctx).Browser
	dead := cb.Process().Pid
	poolMu.Lock()
	if err := cb.Process().Kill(); err != nil {
		poolMu.Unlock()
		t.Fatal(err)
	}
	<-cb.LostConnection
	b, err := acquireLocked(newConfig(), key)
	poolMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	defer b.release()
	if pid := chromedp.FromContext(b.ctx).Browser.Process().Pid; pid == dead {
		t.Fatalf("acquire handed out the dead Chrome (pid %d)", dead)
	}
}

func deadChromeLeavesThePoolIdle(t *testing.T) {
	Context(t)
	b := pooled(t)
	if err := chromedp.FromContext(b.ctx).Browser.Process().Kill(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		poolMu.Lock()
		gone := b.retired && pool[b.key] != b
		poolMu.Unlock()
		if gone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a Chrome that died idle is still in the pool")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The watcher disarms before it retires, and poolMu orders the
	// two, so the reaper has exited by now.
	if b.reaper == nil || b.reaper.ProcessState == nil {
		t.Error("the dead Chrome's reaper is still armed")
	}
}

func failedOpenRetriesOnAFreshChrome(t *testing.T) {
	// The first window keeps the wedged Chrome open: retiring it must
	// take it out of the pool, not close it under this window.
	wedged := chromePID(t, Context(t))
	calls := 0
	openWindowFault = func(*browser) error {
		calls++
		if calls == 1 {
			return errors.New("wedged")
		}
		return nil
	}
	defer func() { openWindowFault = nil }()
	next := Context(t)
	if calls != 2 {
		t.Fatalf("openWindow ran %d times, want 2: a failed open retries once", calls)
	}
	if pid := chromePID(t, next); pid == wedged {
		t.Fatalf("Context retried on the Chrome whose window failed (pid %d)", wedged)
	}
	var title string
	if err := chromedp.Do(next, chromedp.Navigate(originServer(t)), Into(&title, chromedp.Title())); err != nil {
		t.Fatalf("replacement Chrome does not work: %v", err)
	}
	if title != "origin" {
		t.Errorf("replacement Chrome loaded %q, want origin", title)
	}
}

// TestFailedWindowSparesOthers: a window whose cleanup fails retires the
// shared Chrome, but a window another test still holds on it keeps
// working, and the next caller gets a fresh Chrome.
func TestFailedWindowSparesOthers(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	held := Context(t)
	heldPID := chromePID(t, held)
	t.Run("failing window", func(t *testing.T) {
		ctx := Context(t)
		// Disposing the window's BrowserContext here makes its cleanup's
		// dispose fail, the path that retires a Chrome.
		c := chromedp.FromContext(ctx)
		if _, err := cdp.Call(ctx, c.Browser, target.DisposeBrowserContext, target.DisposeBrowserContextParams{BrowserContextID: c.BrowserContextID}); err != nil {
			t.Fatal(err)
		}
	})
	var title string
	if err := chromedp.Do(held, chromedp.Navigate(url), Into(&title, chromedp.Title())); err != nil {
		t.Fatalf("the held window died with the other window's Chrome: %v", err)
	}
	if title != "origin" {
		t.Errorf("held window loaded %q, want origin", title)
	}
	if pid := chromePID(t, Context(t)); pid == heldPID {
		t.Errorf("the retired Chrome (pid %d) was handed out again", heldPID)
	}
}

// TestReferenceOptionsGetPrivateChrome: an option set holding a func or a
// writer cannot be compared by value, so it never shares a Chrome; two
// ModifyCmdFunc closures over different values would print the same.
func TestReferenceOptionsGetPrivateChrome(t *testing.T) {
	modify := func(v string) Option {
		return AllocatorOptions(chromedp.ModifyCmdFunc(func(cmd *exec.Cmd) {
			cmd.Env = append(cmd.Env, "CHROMEDPTEST_PROBE="+v)
		}))
	}
	a := chromePID(t, Context(t, modify("a")))
	b := chromePID(t, Context(t, modify("b")))
	if a == b {
		t.Errorf("two ModifyCmdFunc option sets shared one Chrome (pid %d)", a)
	}
	if _, shareable := allocatorKey([]chromedp.ExecAllocatorOption{chromedp.CombinedOutput(io.Discard)}); shareable {
		t.Error("a CombinedOutput writer was treated as shareable")
	}
	if _, shareable := allocatorKey([]chromedp.ExecAllocatorOption{chromedp.Flag("lang", "fr")}); !shareable {
		t.Error("a plain flag was treated as unshareable")
	}
}

// TestNoSharingOnWindows: Windows gets no reaper shell, so every Context
// there gets a private Chrome. Git's sh.exe is on PATH on most Windows
// hosts, but its kill cannot signal a native Windows process.
func TestNoSharingOnWindows(t *testing.T) {
	if sh := reaperShell("windows"); sh != "" {
		t.Errorf("reaperShell(windows) = %q, want none", sh)
	}
}

// TestNormalMotionBaseline: every Chrome starts with
// force-prefers-no-reduced-motion, so a host's reduced-motion setting
// never reaches a test that did not ask for it.
func TestNormalMotionBaseline(t *testing.T) {
	ctx := Context(t)
	c := chromedp.FromContext(ctx)
	cmdline, err := cdp.Call(ctx, c.Browser, cdpbrowser.GetBrowserCommandLine, cdp.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	if args := cmdline.Arguments; !slices.Contains(args, "--force-prefers-no-reduced-motion") {
		t.Errorf("Chrome started without --force-prefers-no-reduced-motion: %q", cmdline.Arguments)
	}
	var reduce bool
	if err := chromedp.Do(ctx, EvalInto(`matchMedia("(prefers-reduced-motion: reduce)").matches`, &reduce)); err != nil {
		t.Fatal(err)
	}
	if reduce {
		t.Error("the window prefers reduced motion")
	}
}

// TestLightSchemeBaseline: a window prefers light on a host set to dark,
// and still prefers dark for a test that emulates it.
func TestLightSchemeBaseline(t *testing.T) {
	ctx := Context(t)
	dark := `matchMedia("(prefers-color-scheme: dark)").matches`
	var before, asked bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(originServer(t)),
		EvalInto(dark, &before),
		Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "dark"}}}),
		EvalInto(dark, &asked),
	); err != nil {
		t.Fatal(err)
	}
	if before {
		t.Error("the window prefers dark")
	}
	if !asked {
		t.Error("the window ignores a test that emulates dark")
	}
}

// TestWindowSizeIsTheViewport: the size a test asks for is the size its
// page lays out at, whatever room the Chrome build's window gives the page.
func TestWindowSizeIsTheViewport(t *testing.T) {
	url := originServer(t)
	for _, size := range [][2]int{{390, 800}, {1024, 768}} {
		ctx := Context(t, WindowSize(size[0], size[1]))
		var got [2]int
		if err := chromedp.Do(ctx,
			chromedp.Navigate(url),
			EvalInto(`[innerWidth, innerHeight]`, &got),
		); err != nil {
			t.Fatalf("chromedp: %v", err)
		}
		if got != size {
			t.Errorf("WindowSize(%d, %d) lays the page out at %dx%d", size[0], size[1], got[0], got[1])
		}
	}
}

// A remove that fails while a Chrome helper still holds a profile file is
// retried until it succeeds, on every OS, not only where Windows refuses.
func TestRemoveProfileRetriesAFailedRemove(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	if err := os.MkdirAll(filepath.Join(profile, "Default"), 0o700); err != nil {
		t.Fatal(err)
	}
	calls := 0
	flaky := func(dir string) error {
		calls++
		if calls <= 3 {
			return errors.New("file in use")
		}
		return os.RemoveAll(dir)
	}
	if err := RemoveProfile(profile, 5*time.Second, flaky); err != nil {
		t.Fatalf("RemoveProfile: %v", err)
	}
	if calls != 4 {
		t.Fatalf("remove called %d times, want 4", calls)
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("profile still there after RemoveProfile: %v", err)
	}
}

// RemoveProfile gives up and reports the error once its wait runs out.
func TestRemoveProfileGivesUpAfterItsWait(t *testing.T) {
	stuck := errors.New("file in use")
	start := time.Now()
	err := RemoveProfile(t.TempDir(), 200*time.Millisecond, func(string) error { return stuck })
	if !errors.Is(err, stuck) {
		t.Fatalf("RemoveProfile = %v, want %v", err, stuck)
	}
	if d := time.Since(start); d < 200*time.Millisecond || d > 3*time.Second {
		t.Fatalf("RemoveProfile gave up after %v, want about 200ms", d)
	}
}

// On Windows, a profile file still open when Chrome closes delays the
// profile's removal instead of leaking it.
func TestRemoveProfileWaitsForAHeldFile(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	if err := os.MkdirAll(filepath.Join(profile, "Default"), 0o700); err != nil {
		t.Fatal(err)
	}
	held, err := os.Create(filepath.Join(profile, "Default", "LOG"))
	if err != nil {
		t.Fatal(err)
	}
	released := time.AfterFunc(300*time.Millisecond, func() { _ = held.Close() })
	defer released.Stop()
	defer held.Close()

	if err := RemoveProfile(profile, 5*time.Second, os.RemoveAll); err != nil {
		t.Fatalf("RemoveProfile: %v", err)
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("profile still there after RemoveProfile: %v", err)
	}
}

// The reaper kills its process and deletes the profile once its stdin closes, as when the test binary exits.
func TestReaperKillsAndCleansWhenStdinCloses(t *testing.T) {
	sh := reaperShell(runtime.GOOS)
	if sh == "" {
		t.Skip("no POSIX reaper shell on " + runtime.GOOS)
	}
	victim := exec.Command("sleep", "60")
	if err := victim.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = victim.Wait(); close(exited) }()
	t.Cleanup(func() { _ = victim.Process.Kill() })
	profile := filepath.Join(t.TempDir(), "profile")
	if err := os.Mkdir(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	reaper := exec.Command(sh, "-c", reaperScript, "chromedptest-reaper", strconv.Itoa(victim.Process.Pid), profile)
	in, err := reaper.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := reaper.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
		t.Fatal("the reaper killed its process before stdin closed")
	case <-time.After(300 * time.Millisecond):
	}
	in.Close()
	if err := reaper.Wait(); err != nil {
		t.Fatalf("reaper: %v", err)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the reaper left its process running")
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("the reaper left the profile behind: %v", err)
	}
}

// close stops the reaper before it cancels Chrome, so the reaper never
// fires on a process ID the system has handed to another process.
func TestCloseDisarmsTheReaperBeforeCancellingChrome(t *testing.T) {
	sh := reaperShell(runtime.GOOS)
	if sh == "" {
		t.Skip("no POSIX reaper shell on " + runtime.GOOS)
	}
	reaper := exec.Command(sh, "-c", "sleep 60")
	if err := reaper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reaper.Process.Kill() })
	var reaperDoneAtCancel, reaperDoneAtAllocCancel bool
	b := &browser{
		reaper:      reaper,
		dataDir:     t.TempDir(),
		cancel:      func() { reaperDoneAtCancel = reaper.ProcessState != nil },
		allocCancel: func() { reaperDoneAtAllocCancel = reaper.ProcessState != nil },
	}
	b.close()
	if !reaperDoneAtCancel || !reaperDoneAtAllocCancel {
		t.Fatalf("Chrome was cancelled while its reaper still ran (at cancel %v, at allocator cancel %v)", reaperDoneAtCancel, reaperDoneAtAllocCancel)
	}
}

func slotIDs(ctx context.Context) (cdp.BrowserContextID, target.ID) {
	c := chromedp.FromContext(ctx)
	return c.BrowserContextID, c.Target.TargetID
}

// TestReusableReusesSameWindowSlot: two sequential Reusable tests on the
// same shared Chrome check out the same BrowserContext and window target.
func TestReusableReusesSameWindowSlot(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	var firstBC, secondBC cdp.BrowserContextID
	var firstTarget, secondTarget target.ID
	var firstPID, secondPID int
	t.Run("first", func(t *testing.T) {
		ctx := Context(t, Reusable())
		firstPID = chromePID(t, ctx)
		firstBC, firstTarget = slotIDs(ctx)
	})
	t.Run("second", func(t *testing.T) {
		ctx := Context(t, Reusable())
		secondPID = chromePID(t, ctx)
		secondBC, secondTarget = slotIDs(ctx)
	})
	if firstPID != secondPID {
		t.Fatalf("sequential Reusable calls used different Chromes: %d vs %d", firstPID, secondPID)
	}
	if firstBC != secondBC || firstTarget != secondTarget {
		t.Fatalf("second Reusable call did not reuse slot: (%s,%s) vs (%s,%s)", firstBC, firstTarget, secondBC, secondTarget)
	}
}

// TestReusableIsolatesStorageCookiesAndCacheOnSameOrigin: a reused slot
// wipes cookies, localStorage, sessionStorage and CacheStorage even when
// the next test navigates to the exact same origin.
func TestReusableIsolatesStorageCookiesAndCacheOnSameOrigin(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	var firstTarget, secondTarget target.ID
	t.Run("writer", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, firstTarget = slotIDs(ctx)
		MustDo(t, ctx,
			chromedp.Navigate(url),
			chromedp.Evaluate[chromedp.Void](`
				document.cookie = "leak=1; path=/";
				localStorage.setItem("leak", "1");
				sessionStorage.setItem("leak", "1");
			`),
			chromedp.Evaluate[chromedp.Void](`(async () => {
				if (window.caches) {
					const c = await caches.open("leak-cache");
					await c.put("/k", new Response("v"));
				}
			})()`, chromedp.EvalAwaitPromise),
		)
	})
	t.Run("reader", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, secondTarget = slotIDs(ctx)
		var cookie, ls, ss string
		var cacheCount int
		MustDo(t, ctx,
			chromedp.Navigate(url),
			EvalInto(`document.cookie`, &cookie),
			EvalInto(`String(localStorage.getItem("leak"))`, &ls),
			EvalInto(`String(sessionStorage.getItem("leak"))`, &ss),
		)
		var err error
		cacheCount, err = chromedp.Run(ctx, chromedp.Evaluate[int](`(async () => window.caches ? (await caches.keys()).length : 0)()`, chromedp.EvalAwaitPromise))
		if err != nil {
			t.Fatal(err)
		}
		if cookie != "" || ls != "null" || ss != "null" || cacheCount != 0 {
			t.Fatalf("leaked state on reused slot: cookie=%q localStorage=%q sessionStorage=%q caches=%d", cookie, ls, ss, cacheCount)
		}
	})
	if firstTarget != secondTarget {
		t.Fatalf("reader did not reuse writer's slot (%s vs %s), so isolation was not proved", firstTarget, secondTarget)
	}
}

// TestReusableResetsEmulationOverrides: media features, script execution,
// touch/focus emulation, timezone, and viewport overrides do not leak
// across tests sharing a pooled window.
func TestReusableResetsEmulationOverrides(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	var firstTarget, secondTarget target.ID
	t.Run("override", func(t *testing.T) {
		ctx := Context(t, Reusable(), WindowSize(390, 844))
		_, firstTarget = slotIDs(ctx)
		MustDo(t, ctx,
			Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
				Features: []*emulation.MediaFeature{
					{Name: "prefers-reduced-motion", Value: "reduce"},
					{Name: "prefers-color-scheme", Value: "dark"},
				},
			}),
			Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}),
			Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}),
			Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: "Asia/Tokyo"}),
			Send(emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: true}),
			chromedp.Navigate(url),
		)
	})
	t.Run("baseline", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, secondTarget = slotIDs(ctx)
		var reduced, dark bool
		var sum int
		var size [2]int
		MustDo(t, ctx,
			chromedp.Navigate(url),
			EvalInto(`matchMedia("(prefers-reduced-motion: reduce)").matches`, &reduced),
			EvalInto(`matchMedia("(prefers-color-scheme: dark)").matches`, &dark),
			EvalInto(`1 + 1`, &sum),
			EvalInto(`[innerWidth, innerHeight]`, &size),
		)
		if reduced || dark || sum != 2 || size != [2]int{defaultWindowW, defaultWindowH} {
			t.Fatalf("emulation leaked: reduced=%v dark=%v sum=%d size=%v", reduced, dark, sum, size)
		}
	})
	if firstTarget != secondTarget {
		t.Fatalf("baseline did not reuse override's slot (%s vs %s)", firstTarget, secondTarget)
	}
}

// TestReusableDetachesListenersBetweenTests: a chromedp.Listen callback
// registered in one Reusable test stops receiving events before the next
// test reuses the same target.
func TestReusableDetachesListenersBetweenTests(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	var firstEvents atomic.Int32
	var firstTarget, secondTarget target.ID
	t.Run("first", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, firstTarget = slotIDs(ctx)
		if err := chromedp.Listen(ctx, func(ev any) {
			if _, ok := ev.(*network.EventRequestWillBeSent); ok {
				firstEvents.Add(1)
			}
		}); err != nil {
			t.Fatal(err)
		}
		MustDo(t, ctx, Send(network.Enable, network.EnableParams{}), chromedp.Navigate(url))
	})
	afterFirst := firstEvents.Load()
	if afterFirst == 0 {
		t.Fatal("first listener saw zero network events")
	}
	t.Run("second", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, secondTarget = slotIDs(ctx)
		MustDo(t, ctx, Send(network.Enable, network.EnableParams{}), chromedp.Navigate(url))
	})
	if firstTarget != secondTarget {
		t.Fatalf("second did not reuse first's slot (%s vs %s)", firstTarget, secondTarget)
	}
	if got := firstEvents.Load(); got != afterFirst {
		t.Fatalf("first test's listener received %d events from the second test", got-afterFirst)
	}
}

// TestReusableDiscardsMultiOriginSlot: a test that visits more than one
// origin disposes its BrowserContext on cleanup so earlier origins cannot
// retain sessionStorage in the tab.
func TestReusableDiscardsMultiOriginSlot(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	urlA := originServer(t)
	urlB := originServer(t)
	var firstBC, secondBC cdp.BrowserContextID
	t.Run("multi-origin", func(t *testing.T) {
		ctx := Context(t, Reusable())
		firstBC, _ = slotIDs(ctx)
		MustDo(t, ctx,
			chromedp.Navigate(urlA),
			chromedp.Evaluate[chromedp.Void](`sessionStorage.setItem("originA", "1")`),
			chromedp.Navigate(urlB),
		)
	})
	t.Run("next", func(t *testing.T) {
		ctx := Context(t, Reusable())
		secondBC, _ = slotIDs(ctx)
		var ss string
		MustDo(t, ctx, chromedp.Navigate(urlA), EvalInto(`String(sessionStorage.getItem("originA"))`, &ss))
		if ss != "null" {
			t.Fatalf("originA sessionStorage leaked: %q", ss)
		}
	})
	if firstBC == secondBC {
		t.Fatalf("multi-origin BrowserContext %s was recycled instead of disposed", firstBC)
	}
}

// TestReusableDiscardsReplacedOriginSlot: a test that replaces its history
// entry via location.replace to a second origin disposes its BrowserContext so
// the earlier origin's localStorage cannot leak into a later checkout.
func TestReusableDiscardsReplacedOriginSlot(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	urlA := originServer(t)
	urlB := originServer(t)
	var firstBC, secondBC cdp.BrowserContextID
	t.Run("replace-origin", func(t *testing.T) {
		ctx := Context(t, Reusable())
		firstBC, _ = slotIDs(ctx)
		MustDo(t, ctx,
			chromedp.Navigate(urlA),
			chromedp.Evaluate[chromedp.Void](`localStorage.setItem("originA", "1")`),
			chromedp.Evaluate[chromedp.Void](`location.replace(`+"`"+urlB+"`"+`)`),
		)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var cur string
			if err := chromedp.Do(ctx, Into(&cur, chromedp.Location())); err == nil && httpOrigin(cur) == httpOrigin(urlB) {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
	})
	t.Run("next", func(t *testing.T) {
		ctx := Context(t, Reusable())
		secondBC, _ = slotIDs(ctx)
		var ls string
		MustDo(t, ctx, chromedp.Navigate(urlA), EvalInto(`String(localStorage.getItem("originA"))`, &ls))
		if ls != "null" {
			t.Fatalf("originA localStorage leaked across location.replace: %q", ls)
		}
	})
	if firstBC == secondBC {
		t.Fatalf("replaced-origin BrowserContext %s was recycled instead of disposed", firstBC)
	}
}

// TestReusableBlocksPagehideStorageLeak: a departing page's pagehide handler
// cannot re-populate sessionStorage during reset navigation to about:blank.
func TestReusableBlocksPagehideStorageLeak(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	var firstTarget, secondTarget target.ID
	t.Run("pagehide-writer", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, firstTarget = slotIDs(ctx)
		MustDo(t, ctx,
			chromedp.Navigate(url),
			chromedp.Evaluate[chromedp.Void](`window.addEventListener("pagehide", () => sessionStorage.setItem("pagehide_leak", "1"))`),
		)
	})
	t.Run("reader", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, secondTarget = slotIDs(ctx)
		var ss string
		MustDo(t, ctx, chromedp.Navigate(url), EvalInto(`String(sessionStorage.getItem("pagehide_leak"))`, &ss))
		if ss != "null" {
			t.Fatalf("pagehide sessionStorage write leaked into next test: %q", ss)
		}
	})
	if firstTarget != secondTarget {
		t.Fatalf("reader did not reuse writer's slot (%s vs %s)", firstTarget, secondTarget)
	}
}

// TestReusableDiscardsSlotWithOpenChildTab: if a test leaves an extra tab
// open inside its BrowserContext, cleanup disposes the BrowserContext
// instead of returning it to the pool.
func TestReusableDiscardsSlotWithOpenChildTab(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	var firstBC, secondBC cdp.BrowserContextID
	t.Run("leaks-child", func(t *testing.T) {
		ctx := Context(t, Reusable())
		firstBC, _ = slotIDs(ctx)
		child, _ := chromedp.NewContext(context.WithoutCancel(ctx))
		MustDo(t, child, chromedp.Navigate(url))
	})
	t.Run("next", func(t *testing.T) {
		ctx := Context(t, Reusable())
		secondBC, _ = slotIDs(ctx)
	})
	if firstBC == secondBC {
		t.Fatalf("BrowserContext %s with open child tab was recycled instead of disposed", firstBC)
	}
}

// TestReusableDiscardsFocusedWindow: BringToFront (or a real pointer click)
// gives the headless window OS-level focus that survives navigation and
// SetFocusEmulationEnabled(false). Cleanup must dispose the focused slot so
// the next test gets an unfocused window matching the Focus: false baseline.
func TestReusableDiscardsFocusedWindow(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	var firstBC, secondBC cdp.BrowserContextID
	t.Run("focuses-window", func(t *testing.T) {
		ctx := Context(t, Reusable())
		firstBC, _ = slotIDs(ctx)
		MustDo(t, ctx, chromedp.Navigate(url), Send(page.BringToFront, cdp.Empty{}))
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`document.hasFocus()`, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second))); err != nil {
			t.Fatalf("BringToFront did not focus the window: %v", err)
		}
	})
	t.Run("next", func(t *testing.T) {
		ctx := Context(t, Reusable())
		secondBC, _ = slotIDs(ctx)
		var focused bool
		MustDo(t, ctx, chromedp.Navigate(url), EvalInto(`document.hasFocus()`, &focused))
		if focused {
			t.Fatal("next test inherited a focused window")
		}
	})
	if firstBC == secondBC {
		t.Fatalf("focused BrowserContext %s was recycled instead of disposed", firstBC)
	}
}

// TestReusableFailedResetRetiresChrome: when a reusable slot's reset fails
// (for example, its BrowserContext was disposed early), the shared Chrome
// is retired while other open windows on it keep working.
func TestReusableFailedResetRetiresChrome(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	held := Context(t)
	heldPID := chromePID(t, held)
	t.Run("broken-reusable", func(t *testing.T) {
		ctx := Context(t, Reusable())
		c := chromedp.FromContext(ctx)
		if _, err := cdp.Call(ctx, c.Browser, target.DisposeBrowserContext, target.DisposeBrowserContextParams{BrowserContextID: c.BrowserContextID}); err != nil {
			t.Fatal(err)
		}
	})
	var title string
	MustDo(t, held, chromedp.Navigate(url), Into(&title, chromedp.Title()))
	if title != "origin" {
		t.Fatalf("held window loaded %q, want origin", title)
	}
	if pid := chromePID(t, Context(t, Reusable())); pid == heldPID {
		t.Fatalf("retired Chrome (pid %d) was handed out again after reusable reset failure", heldPID)
	}
}

// TestParseParallelLimit pins parseParallelLimit's default cap and env overrides.
func TestParseParallelLimit(t *testing.T) {
	cases := []struct {
		raw   string
		procs int
		want  int
	}{
		{"", 1, 1},
		{"", 2, 2},
		{"", 16, defaultMaxParallel},
		{"6", 2, 6},
		{"0", 8, defaultMaxParallel},
		{"-2", 8, defaultMaxParallel},
		{"bad", 3, 3},
	}
	for _, tc := range cases {
		if got := parseParallelLimit(tc.raw, tc.procs); got != tc.want {
			t.Errorf("parseParallelLimit(%q, %d) = %d, want %d", tc.raw, tc.procs, got, tc.want)
		}
	}
}

// TestParallelAfterTestingParallel proves Parallel tolerates a top-level test
// that already called t.Parallel() and still acquires the concurrency gate
// without panicking.
func TestParallelAfterTestingParallel(t *testing.T) {
	t.Parallel()
	Parallel(t)
	Parallel(t)
}

// TestAcquireGateBoundsConcurrency proves acquireGate caps concurrent
// goroutines to the gate's capacity and releases on cleanup.
func TestAcquireGateBoundsConcurrency(t *testing.T) {
	const capLimit = 2
	gate := make(chan struct{}, capLimit)
	var active, peak atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runUnderGate(t, gate, &active, &peak)
		}()
	}
	wg.Wait()
	if got := peak.Load(); got > capLimit || got < 1 {
		t.Fatalf("peak concurrency = %d, want in [1, %d]", got, capLimit)
	}
}

func runUnderGate(tb testing.TB, gate chan struct{}, active, peak *atomic.Int32) {
	var cleanups []func()
	fake := &cleanupTB{TB: tb, onCleanup: func(fn func()) { cleanups = append(cleanups, fn) }}
	acquireGate(fake, gate)
	recordPeak(peak, active.Add(1))
	time.Sleep(15 * time.Millisecond)
	active.Add(-1)
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
}

func recordPeak(peak *atomic.Int32, cur int32) {
	for {
		prev := peak.Load()
		if cur <= prev || peak.CompareAndSwap(prev, cur) {
			return
		}
	}
}

type cleanupTB struct {
	testing.TB
	onCleanup func(func())
}

func (c *cleanupTB) Cleanup(fn func()) { c.onCleanup(fn) }

// TestSlowStartWithinStartTimeout: a Chrome that answers late still
// starts inside the StartTimeout, past both of chromedp's own start
// waits: the old 10s dial, which once failed core-ui-runtime-hosts on main
// with "could not dial …: context deadline exceeded" inside a 90s
// StartTimeout, and the 30s first-answer cap the pipe transport has had
// since chromedp v0.24.8, which killed slow CI Chromes with "the browser
// did not answer in time after it started". A wrapper that waits 31s
// before it hands the inherited pipes to the real Chrome must start.
func TestSlowStartWithinStartTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("holds the start for 31s")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the slow Chrome is a shell script")
	}
	real := BrowserPath(t)
	slow := filepath.Join(t.TempDir(), "chrome")
	script := fmt.Sprintf("#!/bin/sh\nsleep 31\nexec %q \"$@\"\n", real)
	if err := os.WriteFile(slow, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	cfg := newConfig(StartTimeout(60*time.Second), AllocatorOptions(chromedp.ExecPath(slow)))
	start := time.Now()
	b, err := launch(cfg, "slow-start-test", false)
	if err != nil {
		t.Fatalf("launch gave up after %v: %v; the start must wait out the 60s start allowance", time.Since(start).Round(time.Second), err)
	}
	b.close()
}

// TestStartWithinGivesUpOnSilentChrome: a Chrome that completes the
// websocket handshake and then never answers a CDP command must not hang
// its caller. The URL read deadline is behind it by then, and callers such
// as the a11y audit and the eval runner start Chrome on a context with no
// deadline, so only StartWithin's watchdog ends the wait. The fake
// Chrome's listener upgrades every connection and then stays silent.
func TestStartWithinGivesUpOnSilentChrome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake Chrome is a shell script")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go upgradeAndHold(c)
		}
	}()
	fake := filepath.Join(t.TempDir(), "chrome")
	script := fmt.Sprintf("#!/bin/sh\necho 'DevTools listening on ws://%s/devtools/browser/fake' >&2\nexec sleep 60\n", ln.Addr())
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	alloc, allocCancel := chromedp.NewExecAllocator(context.Background(), chromedp.ExecPath(fake), chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second))
	defer allocCancel()
	browser, browserCancel := chromedp.NewContext(alloc)
	defer browserCancel()

	done := make(chan error, 1)
	go func() { done <- StartWithin(browser, 2*time.Second) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "no answer within") {
			t.Fatalf("StartWithin = %v, want the watchdog's no-answer error", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("StartWithin still waiting on a silent Chrome after 30s")
	}
}

// upgradeAndHold answers c's websocket upgrade request and then reads and
// drops whatever arrives, so every CDP command goes unanswered.
func upgradeAndHold(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	sum := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	fmt.Fprintf(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
		base64.StdEncoding.EncodeToString(sum[:]))
	_, _ = br.WriteTo(io.Discard)
}
