//go:build unix

package main

import (
	"context"
	"os/exec"
	"syscall"
	"testing"
)

func TestAGoTestsGroupIdIsHeldUntilRelease(t *testing.T) {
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
	// member stands in for go test: it runs until its stdin closes.
	member := exec.CommandContext(context.Background(), "sh", "-c", "read line")
	group.adopt(member)
	stdin, err := member.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := member.Start(); err != nil {
		t.Fatal(err)
	}
	pgid, err := syscall.Getpgid(member.Process.Pid)
	if err != nil || pgid != group.holder.Process.Pid {
		t.Errorf("go test runs in group %d (%v), want the holder's group %d", pgid, err, group.holder.Process.Pid)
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
