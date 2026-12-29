//go:build darwin || linux

package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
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

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/procalive"
)

type fakeDaemon struct {
	pid    int
	kill   func()
	killed atomic.Bool
}

const killGap = 300 * time.Millisecond

func startSleepChild(t *testing.T) *exec.Cmd {
	t.Helper()
	child := exec.Command("sleep", "60")
	noErr(t, child.Start())
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	return child
}

func startFakeDaemon(t *testing.T, b *Battery, obeyStop bool) *fakeDaemon {
	t.Helper()
	inst, child := mustEnsureLayout(t, b, false), startSleepChild(t)
	ln := must(listenControl(inst.socketPath()))(t)
	d := &fakeDaemon{pid: child.Process.Pid}
	var once sync.Once
	d.kill = func() {
		once.Do(func() {
			ln.Close()
			time.Sleep(killGap)
			d.killed.Store(true)
			_ = child.Process.Kill()
			_ = child.Wait()
		})
	}
	s := &controlServer{ln: ln, log: slog.New(slog.DiscardHandler), handle: func(op string) controlResponse {
		if op == "stop" && obeyStop {
			go d.kill()
		}
		return controlResponse{OK: true, PID: d.pid}
	}}
	go s.serve()
	t.Cleanup(func() { d.kill(); s.wg.Wait() })
	return d
}

func shortStopWait(t *testing.T) {
	t.Helper()
	prev := stopWait
	stopWait = 500 * time.Millisecond
	t.Cleanup(func() { stopWait = prev })
}

func noStartingGrace(t *testing.T) {
	t.Helper()
	prev := startingWait
	startingWait = 0
	t.Cleanup(func() { startingWait = prev })
}

func silentDaemon(t *testing.T, b *Battery) func() {
	t.Helper()
	ln := must(listenControl(mustEnsureLayout(t, b, false).socketPath()))(t)
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	var once sync.Once
	end := func() {
		once.Do(func() {
			ln.Close()
			mu.Lock()
			for _, c := range held {
				c.Close()
			}
			mu.Unlock()
		})
	}
	t.Cleanup(end)
	return end
}

func serveLayoutControl(t *testing.T, b *Battery, dev bool, h func(string) controlResponse) net.Listener {
	t.Helper()
	ln := must(listenControl(mustEnsureLayout(t, b, dev).socketPath()))(t)
	s := &controlServer{ln: ln, log: slog.New(slog.DiscardHandler), handle: h}
	t.Cleanup(s.Close)
	go s.serve()
	return ln
}

func makeBinDir(t *testing.T, b *Battery) string {
	t.Helper()
	bin := must(b.binDir())(t)
	noErr(t, os.MkdirAll(bin, 0o700))
	return bin
}

func TestStopUsesDaemonReportedStart(t *testing.T) {
	b, ft, _ := testBattery(t, "windows", Config{})
	shortStopWait(t)
	now := procalive.Identify(startSleepChild(t).Process.Pid)
	if now.Start == 0 {
		t.Fatal("no start value")
	}
	var ln net.Listener
	ln = serveLayoutControl(t, b, false, func(op string) controlResponse {
		if op == "stop" {
			go ln.Close()
		}
		return controlResponse{OK: true, PID: now.PID, ProcStart: now.Start - 1}
	})
	start := time.Now()
	noErr(t, (taskScheduler{}).stop(b))
	if len(ft.got()) != 0 || time.Since(start) >= stopWait {
		t.Fatalf("argv=%q took=%v", ft.got(), time.Since(start))
	}
}

func TestRunningDaemonTakesReport(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	self := procalive.Identify(os.Getpid())
	serveLayoutControl(t, b, false, func(string) controlResponse {
		return controlResponse{OK: true, PID: self.PID, ProcStart: self.Start + 7}
	})
	if got, want := must(b.runningDaemon())(t), (procalive.Identity{PID: self.PID, Start: self.Start + 7}); got != want {
		t.Fatalf("runningDaemon = %+v, want %+v", got, want)
	}
}

func TestDaemonReportsOwnStart(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	h := b.controlHandler(nil, "127.0.0.1:1", false, time.Now(), make(chan struct{}, 1))
	want := procalive.Identify(os.Getpid()).Start
	if want == 0 {
		t.Fatal("no start value")
	}
	for _, op := range []string{"status", "stop"} {
		if got := h(op); got.ProcStart != want {
			t.Fatalf("%s ProcStart = %d, want %d", op, got.ProcStart, want)
		}
	}
}

func TestCheckPeerUID(t *testing.T) {
	noErr(t, checkPeerUID(501, 501))
	for _, c := range []struct {
		peer uint32
		self int
	}{{502, 501}, {0, 501}, {501, 0}, {1<<32 - 1, -1}} {
		if checkPeerUID(c.peer, c.self) == nil {
			t.Errorf("checkPeerUID(%d, %d) accepted foreign peer", c.peer, c.self)
		}
	}
}

func TestLaunchdStopNotRunningIsNoop(t *testing.T) {
	b, ft, _ := testBattery(t, "darwin", Config{})
	withLaunchdUID(t)
	noErr(t, (launchd{}).stop(b))
	assertArgv(t, ft.got(), nil)
}

func TestLaunchdStopWaitsForExit(t *testing.T) {
	b, ft, _ := testBattery(t, "darwin", Config{})
	withLaunchdUID(t)
	d := startFakeDaemon(t, b, false)
	ft.hook["launchctl kill"] = func() { go func() { time.Sleep(200 * time.Millisecond); d.kill() }() }
	noErr(t, (launchd{}).stop(b))
	if !d.killed.Load() {
		t.Fatal("stop returned while alive")
	}
	assertArgv(t, ft.got(), []string{"launchctl kill SIGTERM gui/501/dev.gofastr.svctest"})
}

func TestLaunchdStopTimesOut(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	withLaunchdUID(t)
	shortStopWait(t)
	d := startFakeDaemon(t, b, false)
	if err := (launchd{}).stop(b); err == nil || !strings.Contains(err.Error(), "did not exit") || !procalive.Alive(d.pid) {
		t.Fatalf("err=%v alive=%v", err, procalive.Alive(d.pid))
	}
}

func TestWaitExitWatchesThePID(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	shortStopWait(t)
	child := startSleepChild(t)
	daemon := procalive.Identify(child.Process.Pid)
	if b.waitExit(daemon) == nil {
		t.Fatal("waitExit returned nil for live pid")
	}
	_ = child.Process.Kill()
	_ = child.Wait()
	noErr(t, b.waitExit(daemon))
}

func TestWaitExitIgnoresRecycledPID(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	shortStopWait(t)
	now := procalive.Identify(startSleepChild(t).Process.Pid)
	if now.Start == 0 {
		t.Fatal("no start value")
	}
	noErr(t, b.waitExit(procalive.Identity{PID: now.PID, Start: now.Start - 1}))
}

func TestRunningDaemonReadsStart(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	d := startFakeDaemon(t, b, false)
	if got := must(b.runningDaemon())(t); got.PID != d.pid || got.Start == 0 || got.Start != procalive.Identify(d.pid).Start {
		t.Fatalf("runningDaemon = %+v; want pid %d", got, d.pid)
	}
}

func TestTaskSchedulerStopDrains(t *testing.T) {
	b, ft, _ := testBattery(t, "windows", Config{})
	d := startFakeDaemon(t, b, true)
	noErr(t, (taskScheduler{}).stop(b))
	if !d.killed.Load() || len(ft.got()) != 0 {
		t.Fatalf("killed=%v argv=%q", d.killed.Load(), ft.got())
	}
}

func TestTaskSchedulerStopEndsAnOverrunningDaemon(t *testing.T) {
	b, ft, _ := testBattery(t, "windows", Config{})
	shortStopWait(t)
	d := startFakeDaemon(t, b, false)
	ft.hook["schtasks /End"] = func() { go d.kill() }
	noErr(t, (taskScheduler{}).stop(b))
	if !d.killed.Load() {
		t.Fatal("stop returned while alive")
	}
	assertArgv(t, ft.got(), []string{"schtasks /End /TN dev.gofastr.svctest-S-1-5-21-7"})
}

func TestTaskSchedulerStopEndsAStuckDaemon(t *testing.T) {
	b, ft, _ := testBattery(t, "windows", Config{})
	shortStopWait(t)
	d := startFakeDaemon(t, b, false)
	if err := (taskScheduler{}).stop(b); err == nil || !strings.Contains(err.Error(), "did not exit") || !procalive.Alive(d.pid) {
		t.Fatalf("err=%v alive=%v", err, procalive.Alive(d.pid))
	}
	assertArgv(t, ft.got(), []string{"schtasks /End /TN dev.gofastr.svctest-S-1-5-21-7"})
}

func TestUninstallKeepsFilesWhileRunning(t *testing.T) {
	b, _, out := testBattery(t, "darwin", Config{})
	withLaunchdUID(t)
	shortStopWait(t)
	startFakeDaemon(t, b, false)
	inst, bin := mustLayout(t, b, false), makeBinDir(t, b)
	if err := b.uninstall(true); err == nil || !strings.Contains(err.Error(), "nothing was deleted") || !fileExists(bin) || !fileExists(inst.dir) || strings.Contains(out.String(), "uninstalled") {
		t.Fatalf("err=%v bin=%v dir=%v out=%q", err, fileExists(bin), fileExists(inst.dir), out.String())
	}
}

func TestLockInstanceRefusesSecondHolder(t *testing.T) {
	dir := shortTempDir(t)
	release := must(lockInstance(dir))(t)
	if _, err := lockInstance(dir); !errors.Is(err, errAlreadyRunning) {
		t.Fatalf("second lock = %v", err)
	}
	release()
	must(lockInstance(dir))(t)()
	if fi := must(os.Stat(filepath.Join(dir, "instance.lock")))(t); fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("lock mode %v", fi.Mode().Perm())
	}
}

func TestTaskSchedulerStopEndsAWedgedDaemon(t *testing.T) {
	noStartingGrace(t)
	b, ft, _ := testBattery(t, "windows", Config{})
	ft.hook["schtasks /End"] = silentDaemon(t, b)
	noErr(t, (taskScheduler{}).stop(b))
	assertArgv(t, ft.got(), []string{"schtasks /End /TN dev.gofastr.svctest-S-1-5-21-7"})
}

func TestLaunchdStopBootsOutStartingDaemon(t *testing.T) {
	noStartingGrace(t)
	b, ft, _ := testBattery(t, "darwin", Config{})
	withLaunchdUID(t)
	shortStopWait(t)
	ft.hook["launchctl bootout"] = silentDaemon(t, b)
	noErr(t, (launchd{}).stop(b))
	assertArgv(t, ft.got(), []string{"launchctl bootout gui/501/dev.gofastr.svctest"})
}

func TestUninstallProceedsWhileStarting(t *testing.T) {
	noStartingGrace(t)
	b, ft, out := testBattery(t, "darwin", Config{})
	withLaunchdUID(t)
	shortStopWait(t)
	ft.hook["launchctl bootout"] = silentDaemon(t, b)
	bin := makeBinDir(t, b)
	noErr(t, b.uninstall(false))
	if fileExists(bin) || !strings.Contains(out.String(), "uninstalled") {
		t.Fatalf("bin=%v out=%q", fileExists(bin), out.String())
	}
}

func TestUninstallKeepsFilesWhileStarting(t *testing.T) {
	noStartingGrace(t)
	b, _, _ := testBattery(t, "darwin", Config{})
	withLaunchdUID(t)
	shortStopWait(t)
	silentDaemon(t, b)
	bin := makeBinDir(t, b)
	if err := b.uninstall(false); err == nil || !strings.Contains(err.Error(), "nothing was deleted") || !fileExists(bin) {
		t.Fatalf("err=%v bin=%v", err, fileExists(bin))
	}
}

func TestTaskSchedulerStopWaitsOutStartup(t *testing.T) {
	b, ft, _ := testBattery(t, "windows", Config{})
	ln := must(listenControl(mustEnsureLayout(t, b, false).socketPath()))(t)
	s := &controlServer{ln: ln, log: slog.New(slog.DiscardHandler), handle: func(op string) controlResponse {
		if op == "stop" {
			go func() { time.Sleep(500 * time.Millisecond); ln.Close() }()
		}
		return controlResponse{OK: true}
	}}
	t.Cleanup(s.Close)
	go func() { time.Sleep(controlDeadline + time.Second); s.serve() }()
	noErr(t, (taskScheduler{}).stop(b))
	assertArgv(t, ft.got(), nil)
}

func TestRotateReportsUnreachableDaemon(t *testing.T) {
	b, _, out := testBattery(t, "darwin", Config{})
	noErr(t, b.rotate(true))
	serveLayoutControl(t, b, true, func(string) controlResponse { return controlResponse{Error: "busy"} })
	if err := b.rotate(true); err == nil || !strings.Contains(err.Error(), "did not answer") || strings.Contains(out.String(), "restart the dev run") {
		t.Fatalf("err=%v out=%q", err, out.String())
	}
}

type flakyListener struct {
	net.Listener
	once sync.Once
}

func (f *flakyListener) Accept() (net.Conn, error) {
	var fail bool
	f.once.Do(func() { fail = true })
	if fail {
		return nil, errors.New("accept: too many open files")
	}
	return f.Listener.Accept()
}

func TestControlServerSurvivesAcceptError(t *testing.T) {
	prev := acceptRetryDelay
	acceptRetryDelay = time.Millisecond
	t.Cleanup(func() { acceptRetryDelay = prev })
	path := filepath.Join(shortTempDir(t), "c.sock")
	s := &controlServer{ln: &flakyListener{Listener: must(listenControl(path))(t)}, handle: echoOp, log: slog.New(slog.DiscardHandler)}
	go s.serve()
	t.Cleanup(s.Close)
	must(callControl(path, "status"))(t)
}

var readyDaemon = controlResponse{OK: true, PID: 4242, Addr: "127.0.0.1:47811", Version: "v1.2.3", Started: "2026-01-02T03:04:05Z"}

func answerReady(string) controlResponse { return readyDaemon }

func linuxBattery(t *testing.T) (*Battery, *fakeTools, *bytes.Buffer) {
	t.Helper()
	setHome(t)
	bootedSystemd(t, true)
	return testBattery(t, "linux", Config{})
}

func runService(t *testing.T, b *Battery, args ...string) error {
	t.Helper()
	return b.Run(t.Context(), append([]string{"service"}, args...), nil)
}

func TestLifecycleVerbsDriveTheManager(t *testing.T) {
	b, ft, out := linuxBattery(t)
	for _, verb := range []string{"start", "stop", "restart"} {
		if err := runService(t, b, verb); err == nil || !strings.Contains(err.Error(), "svctest is not installed") || len(ft.got()) != 0 {
			t.Fatalf("%s before install: err=%v argv=%q", verb, err, ft.got())
		}
	}
	noErr(t, (systemdUser{}).install(b, "/opt/hello", 47811))
	serveLayoutControl(t, b, false, answerReady)
	for _, c := range []struct{ verb, out string }{
		{"start", "running at http://127.0.0.1:47811 (pid 4242)\n"},
		{"restart", "running at http://127.0.0.1:47811 (pid 4242)\n"},
		{"stop", "stopped svctest\n"},
	} {
		out.Reset()
		noErr(t, runService(t, b, c.verb))
		argv := ft.got()
		if out.String() != c.out || argv[len(argv)-1] != "systemctl --user "+c.verb+" dev.gofastr.svctest.service" {
			t.Errorf("%s: out=%q last argv=%q", c.verb, out.String(), argv[len(argv)-1])
		}
	}
	for _, verb := range []string{"start", "stop", "restart"} {
		ft.fail["systemctl --user "+verb] = errors.New("exit status 5")
		out.Reset()
		if err := runService(t, b, verb); err == nil || !strings.Contains(err.Error(), "exit status 5") || out.Len() != 0 {
			t.Errorf("%s with a failing systemctl: err=%v out=%q", verb, err, out.String())
		}
	}
}

func TestStatusReportsInstallAndBothRuns(t *testing.T) {
	b, _, out := linuxBattery(t)
	inst := mustLayout(t, b, false)
	noErr(t, runService(t, b, "status"))
	if want := "installed:  no\nrunning:    no\ndata:       " + inst.dir + "\n"; out.String() != want {
		t.Fatalf("idle status = %q, want %q", out.String(), want)
	}
	noErr(t, (systemdUser{}).install(b, "/opt/hello", 47811))
	serveLayoutControl(t, b, false, answerReady)
	serveLayoutControl(t, b, true, func(string) controlResponse { return controlResponse{OK: true, PID: 77, Addr: "127.0.0.1:5000"} })
	out.Reset()
	noErr(t, runService(t, b, "status"))
	want := "installed:  yes (systemd --user)\nrunning:    yes, pid 4242 since 2026-01-02T03:04:05Z\n" +
		"address:    http://127.0.0.1:47811\nversion:    v1.2.3\ndata:       " + inst.dir + "\ndev run:    pid 77 at http://127.0.0.1:5000\n"
	if out.String() != want {
		t.Fatalf("running status = %q, want %q", out.String(), want)
	}
}

func TestCommandsSurfaceADaemonRefusal(t *testing.T) {
	b, ft, out := linuxBattery(t)
	serveLayoutControl(t, b, false, func(string) controlResponse { return controlResponse{Error: "busy"} })
	for _, c := range [][2]string{{"status", `refused "status": busy`}, {"open", `refused "token": busy`}, {"mcp", `refused "mcp": this daemon serves no MCP`}} {
		if err := runService(t, b, c[0]); err == nil || !strings.Contains(err.Error(), c[1]) || len(ft.got()) != 0 {
			t.Errorf("%s: err=%v argv=%q", c[0], err, ft.got())
		}
	}
	if strings.Contains(out.String(), "running:") {
		t.Fatalf("status reported a run state for a refusing daemon: %q", out.String())
	}
}

func TestInstallCopiesBinaryAndReportsAddress(t *testing.T) {
	b, ft, out := linuxBattery(t)
	serveLayoutControl(t, b, false, answerReady)
	noErr(t, runService(t, b, "install", "--port", "47900"))
	exe := must(b.installedExe())(t)
	self := must(os.Stat(must(os.Executable())(t)))(t)
	if fi := must(os.Stat(exe))(t); fi.Size() != self.Size() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("installed copy: size %d mode %v, want size %d mode 0700", fi.Size(), fi.Mode().Perm(), self.Size())
	}
	if leftovers := must(filepath.Glob(filepath.Join(filepath.Dir(exe), ".svctest-*")))(t); len(leftovers) != 0 {
		t.Fatalf("temp copies left behind: %q", leftovers)
	}
	want := "installed svctest with systemd --user: " + exe + "\nrunning at http://127.0.0.1:47811 (pid 4242)\n" +
		"sign in with: svctest service open\nto keep it running while you are logged out: loginctl enable-linger\n"
	if out.String() != want {
		t.Fatalf("install printed %q, want %q", out.String(), want)
	}
	unit := string(must(os.ReadFile(must((systemdUser{}).unitPath(b))(t)))(t))
	if !strings.Contains(unit, `ExecStart="`+exe+`" "service" "daemon" "--port" "47900"`) {
		t.Fatalf("unit does not start the installed copy on the asked port:\n%s", unit)
	}
	noErr(t, os.Remove(exe))
	ft.fail["systemctl --user stop"] = errors.New("exit status 1")
	if err := b.install(47900); err == nil || !strings.Contains(err.Error(), "stop the installed copy before replacing it") || fileExists(exe) {
		t.Fatalf("reinstall over a copy that will not stop: err=%v copied=%v", err, fileExists(exe))
	}
}

func TestUninstallKeepsDataUnlessPurged(t *testing.T) {
	b, ft, out := linuxBattery(t)
	inst, bin := mustEnsureLayout(t, b, false), makeBinDir(t, b)
	noErr(t, runService(t, b, "uninstall"))
	if want := "uninstalled svctest\ndata kept in " + inst.dir + " (uninstall --purge deletes it)\n"; fileExists(bin) || !fileExists(inst.dir) || out.String() != want {
		t.Fatalf("uninstall: bin=%v data=%v out=%q", fileExists(bin), fileExists(inst.dir), out.String())
	}
	out.Reset()
	noErr(t, runService(t, b, "uninstall", "--purge"))
	if want := "uninstalled svctest\ndeleted " + inst.dir + "\n"; fileExists(inst.dir) || out.String() != want {
		t.Fatalf("uninstall --purge: data=%v out=%q", fileExists(inst.dir), out.String())
	}
	assertArgv(t, ft.got(), []string{"systemctl --user daemon-reload", "systemctl --user daemon-reload"})
}

func TestRotateRestartsTheInstalledDaemon(t *testing.T) {
	b, ft, out := linuxBattery(t)
	noErr(t, (systemdUser{}).install(b, "/opt/hello", 47811))
	inst := mustLayout(t, b, false)
	writeFile(t, inst.secretPath(), []byte(strings.Repeat("o", 43)))
	serveLayoutControl(t, b, false, answerReady)
	out.Reset()
	noErr(t, runService(t, b, "rotate-secret"))
	argv := ft.got()
	secret := string(must(os.ReadFile(inst.secretPath()))(t))
	if len(secret) != 43 || strings.Contains(secret, "ooo") || argv[len(argv)-1] != "systemctl --user restart dev.gofastr.svctest.service" ||
		out.String() != "rotated the secret in "+inst.dir+"\nrunning at http://127.0.0.1:47811 (pid 4242)\n" {
		t.Fatalf("secret=%q argv=%q out=%q", secret, argv, out.String())
	}
	dev := mustLayout(t, b, true)
	serveLayoutControl(t, b, true, answerReady)
	out.Reset()
	noErr(t, runService(t, b, "rotate-secret", "--dev"))
	if out.String() != "rotated the secret in "+dev.dir+"\nrestart the dev run to apply it\n" || len(ft.got()) != len(argv) {
		t.Fatalf("dev rotate: out=%q argv=%q", out.String(), ft.got())
	}
}

func TestOpenFallsBackToNamingThePage(t *testing.T) {
	b, ft, out := testBattery(t, "windows", Config{})
	serveLayoutControl(t, b, false, func(string) controlResponse {
		return controlResponse{OK: true, Addr: "127.0.0.1:47811", Token: "tok-123"}
	})
	login := mustLayout(t, b, false).loginDir()
	noErr(t, os.MkdirAll(filepath.Join(login, "old.html"), 0o700))
	old := time.Now().Add(-2 * loginPageMaxAge)
	for _, name := range []string{"stale.html", "notes.txt", "old.html"} {
		if name != "old.html" {
			writeFile(t, filepath.Join(login, name), nil)
		}
		noErr(t, os.Chtimes(filepath.Join(login, name), old, old))
	}
	writeFile(t, filepath.Join(login, "fresh.html"), nil)
	ft.fail["rundll32"] = errors.New("exit status 1")
	noErr(t, runService(t, b, "open"))
	argv := ft.got()
	if len(argv) != 1 || !strings.HasPrefix(argv[0], "rundll32 url.dll,FileProtocolHandler "+login) {
		t.Fatalf("launch argv = %q", argv)
	}
	page := strings.TrimPrefix(argv[0], "rundll32 url.dll,FileProtocolHandler ")
	if !strings.Contains(out.String(), "could not open a browser") || !strings.HasSuffix(out.String(), "open this file within a minute: "+page+"\n") {
		t.Fatalf("fallback message = %q", out.String())
	}
	for name, want := range map[string]bool{"stale.html": false, "notes.txt": true, "old.html": true, "fresh.html": true} {
		if fileExists(filepath.Join(login, name)) != want {
			t.Errorf("%s exists = %v, want %v", name, !want, want)
		}
	}
}

func exitStatus(t *testing.T, code string) error {
	t.Helper()
	err := exec.Command("sh", "-c", "exit "+code).Run()
	if err == nil {
		t.Fatalf("sh exit %s reported success", code)
	}
	return err
}

func TestTaskSchedulerInstalledReadsQueryExitCode(t *testing.T) {
	b, ft, _ := testBattery(t, "windows", Config{})
	if ok := must((taskScheduler{}).installed(b))(t); !ok {
		t.Fatal("a task schtasks finds is not installed")
	}
	ft.fail["schtasks /Query"] = exitStatus(t, "1")
	if ok, err := (taskScheduler{}).installed(b); ok || err != nil {
		t.Fatalf("exit 1 from /Query: installed=%v err=%v, want false, nil", ok, err)
	}
	ft.fail["schtasks /Query"] = exitStatus(t, "2")
	if ok, err := (taskScheduler{}).installed(b); ok || err == nil || !strings.Contains(err.Error(), "schtasks /Query /TN dev.gofastr.svctest-S-1-5-21-7") {
		t.Fatalf("exit 2 from /Query: installed=%v err=%v", ok, err)
	}
	if got := exitCode(errors.New("schtasks: not found")); got != -1 {
		t.Fatalf("exitCode of a non-exit error = %d, want -1", got)
	}
}

func TestTaskSchedulerInstallArgv(t *testing.T) {
	b, ft, _ := testBattery(t, "windows", Config{})
	inst := mustLayout(t, b, false)
	var definition []byte
	var xmlPath string
	ft.hook["schtasks /Create"] = func() {
		calls := ft.got()
		xmlPath = strings.Fields(calls[len(calls)-1])[5]
		definition, _ = os.ReadFile(xmlPath)
	}
	noErr(t, (taskScheduler{}).install(b, `C:\hello.exe`, 47811))
	const name = "dev.gofastr.svctest-S-1-5-21-7"
	assertArgv(t, ft.got(), []string{"schtasks /End /TN " + name, "schtasks /Create /TN " + name + " /XML " + xmlPath + " /F", "schtasks /Run /TN " + name})
	want := encodeUTF16((taskScheduler{}).taskXML(b, daemonArgs(`C:\hello.exe`, 47811, os.Getenv(dataDirEnv)), `PC\tester`))
	if filepath.Dir(xmlPath) != inst.dir || !bytes.Equal(definition, want) || fileExists(xmlPath) {
		t.Fatalf("task definition at %s: matches=%v left behind=%v", xmlPath, bytes.Equal(definition, want), fileExists(xmlPath))
	}
	ft.calls = nil
	noErr(t, (taskScheduler{}).restart(b))
	assertArgv(t, ft.got(), []string{"schtasks /End /TN " + name, "schtasks /Run /TN " + name})
	ft.fail["schtasks /Create"] = errors.New("exit status 1")
	if err := (taskScheduler{}).install(b, `C:\hello.exe`, 47811); err == nil || slices.Contains(ft.got()[2:], "schtasks /Run /TN "+name) {
		t.Fatalf("install after a failed /Create: err=%v argv=%q", err, ft.got())
	}
}

func TestSdNotifyWritesToTheNotifySocket(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "notify.sock")
	conn := must(net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"}))(t)
	defer conn.Close()
	t.Setenv("NOTIFY_SOCKET", path)
	noErr(t, sdNotify("READY=1"))
	noErr(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	buf := make([]byte, 64)
	if n := must(conn.Read(buf))(t); string(buf[:n]) != "READY=1" {
		t.Fatalf("notify datagram = %q", buf[:n])
	}
	t.Setenv("NOTIFY_SOCKET", path+".gone")
	if sdNotify("READY=1") == nil {
		t.Fatal("a notify socket nobody listens on reported success")
	}
	t.Setenv("NOTIFY_SOCKET", "relative.sock")
	noErr(t, sdNotify("READY=1"))
}

func TestDaemonServesTheInstalledLayoutAndWarnsOfOpenings(t *testing.T) {
	disableIsolationEnv(t)
	b, _, _ := testBattery(t, runtime.GOOS, Config{AllowHosts: []string{"proxy.internal"}, OpenPrefixes: []string{"/api"}, InsecureTokenInURL: true})
	probe := must(net.Listen("tcp", "127.0.0.1:0"))(t)
	port := strconv.Itoa(probe.Addr().(*net.TCPAddr).Port)
	noErr(t, probe.Close())
	base, done := shortTempDir(t), make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var log lockedBuf
	go func() {
		done <- b.Run(ctx, []string{"service", "daemon", "--port", port, "--base-dir", base}, func(rt Runtime) (*framework.App, error) {
			opts, err := rt.AppOptions()
			return framework.NewApp(append(opts, framework.WithLogger(slog.New(slog.NewTextHandler(&log, nil))))...), err
		})
	}()
	sock := layout{dir: filepath.Join(base, "dev.gofastr.svctest")}.socketPath()
	if resp := waitForStatus(t, sock, done, 20*time.Second); resp.Dev || resp.Addr != "127.0.0.1:"+port {
		t.Fatalf("daemon status = %+v, want the installed layout on port %s", resp, port)
	}
	cancel()
	noErr(t, waitChan(t, done, 15*time.Second, "daemon stop"))
	for _, want := range []string{"Config.AllowHosts", "Config.OpenPrefixes", "Config.InsecureTokenInURL", "sign_in=\"`svctest service open`\""} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("daemon log lacks %s:\n%s", want, log.String())
		}
	}
	if strings.Contains(log.String(), "listening beyond") {
		t.Errorf("loopback daemon warned of a wider bind:\n%s", log.String())
	}
}

func TestToolStreamAndBareToolError(t *testing.T) {
	var out bytes.Buffer
	noErr(t, (execTools{}).stream(&out, "sh", "-c", "echo line; echo warn >&2"))
	if out.String() != "line\nwarn\n" {
		t.Fatalf("stream wrote %q", out.String())
	}
	if (execTools{}).stream(&out, "sh", "-c", "exit 3") == nil {
		t.Fatal("stream hid a failing tool")
	}
	if got := toolError("schtasks", []string{"/Run", "/TN", "x"}, []byte(" \n"), errors.New("exit status 1")).Error(); got != "service: schtasks /Run /TN x: exit status 1" {
		t.Fatalf("toolError with no output = %q", got)
	}
}
