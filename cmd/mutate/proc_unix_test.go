//go:build unix

package main

import (
	"context"
	"io"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// startMember starts a stand-in for go test in group: a shell that runs
// until its stdin closes.
func startMember(t *testing.T, ctx context.Context, group *processGroup) (*exec.Cmd, io.WriteCloser) {
	t.Helper()
	member := exec.CommandContext(ctx, "sh", "-c", "read line")
	group.adopt(member)
	stdin, err := member.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := member.Start(); err != nil {
		t.Fatal(err)
	}
	return member, stdin
}

func TestAGoTestsGroupIdIsHeldUntilRelease(t *testing.T) {
	t.Run("live holder", func(t *testing.T) { groupIdIsHeldUntilRelease(t, false) })
	t.Run("dead holder", func(t *testing.T) { groupIdIsHeldUntilRelease(t, true) })
}

func groupIdIsHeldUntilRelease(t *testing.T, holderDiesFirst bool) {
	group, err := newProcessGroup()
	if err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			group.release(true)
		}
	}()
	member, stdin := startMember(t, context.Background(), group)
	pgid, err := syscall.Getpgid(member.Process.Pid)
	if err != nil || pgid != group.holder.Process.Pid {
		t.Errorf("go test runs in group %d (%v), want the holder's group %d", pgid, err, group.holder.Process.Pid)
	}
	if holderDiesFirst {
		// As on an interrupt: the holder dies first and stays
		// unreaped until release.
		_ = group.holder.Process.Kill()
	}
	_ = stdin.Close()
	_ = member.Wait()
	if err := syscall.Kill(-group.holder.Process.Pid, 0); err != nil {
		t.Errorf("the group id is free once go test is reaped (%v), so a later kill could reach a group that reused it", err)
	}
	group.release(false)
	released = true
	if err := group.signal(syscall.SIGKILL); err != nil {
		t.Errorf("a kill after release was sent to the group id (%v); it may belong to another group by then", err)
	}
}

func TestReleaseEndsThePendingDelayedKill(t *testing.T) {
	saved := killGrace
	killGrace = time.Hour
	defer func() { killGrace = saved }()
	before := runtime.NumGoroutine()
	group, err := newProcessGroup()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	member, stdin := startMember(t, ctx, group)
	cancel()
	_ = member.Wait()
	_ = stdin.Close()
	group.release(true)
	for deadline := time.Now().Add(5 * time.Second); runtime.NumGoroutine() > before; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines remain after release, %d before: the delayed kill waits out killGrace", runtime.NumGoroutine(), before)
		}
	}
}

func TestASecondReleaseIsHarmless(t *testing.T) {
	group, err := newProcessGroup()
	if err != nil {
		t.Fatal(err)
	}
	group.release(false)
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("a second release panicked: %v", r)
		}
	}()
	group.release(true)
}
