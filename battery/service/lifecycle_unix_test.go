//go:build darwin || linux

package service

import (
	"errors"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
