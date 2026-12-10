//go:build unix

package procgroup

import (
	"errors"
	"os/exec"
	"syscall"
	"testing"
)

func TestGroupHoldsPGIDUntilRelease(t *testing.T) {
	t.Run("live holder", func(t *testing.T) { assertGroupHoldsPGID(t, false) })
	t.Run("dead holder", func(t *testing.T) { assertGroupHoldsPGID(t, true) })
}

func assertGroupHoldsPGID(t *testing.T, holderDiesFirst bool) {
	t.Helper()
	g, err := New()
	if err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			g.Release(true)
		}
	}()
	member, stdin := startGroupMember(t, g)
	pgid, err := syscall.Getpgid(member.Process.Pid)
	if err != nil || pgid != g.PGID() {
		t.Fatalf("member pgid = %d (%v), want holder pgid %d", pgid, err, g.PGID())
	}
	if holderDiesFirst {
		_ = g.KillHolder()
	}
	_ = stdin.Close()
	_ = member.Wait()
	// Before Release the process group must still exist in the kernel
	// (nil on Linux; macOS returns EPERM when only a zombie remains,
	// whereas ESRCH means the PGID was freed).
	if err := syscall.Kill(-g.PGID(), 0); errors.Is(err, syscall.ESRCH) {
		t.Fatalf("PGID %d freed before Release (%v)", g.PGID(), err)
	}
	g.Release(false)
	released = true
	if err := g.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("Signal after Release returned %v, want nil no-op", err)
	}
	g.Release(true) // second Release is a harmless no-op
}

func startGroupMember(t *testing.T, g *Group) (*exec.Cmd, interface{ Close() error }) {
	t.Helper()
	member := exec.Command("sh", "-c", "read line")
	g.Join(member)
	stdin, err := member.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := member.Start(); err != nil {
		t.Fatal(err)
	}
	return member, stdin
}
