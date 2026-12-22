//go:build !windows

package devbrowser

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestSweepLeavesAnotherUsersDirectory(t *testing.T) {
	dir := abandonedProfile(t, tempRoot(t), "planted")
	me := userID
	defer func() { userID = me }()
	userID = func() int { return me() + 1 }
	if SweepProfiles(); !isDir(dir) {
		t.Error("a sweep took a directory another user owns")
	}
	userID = me
	if SweepProfiles(); isDir(dir) {
		t.Error("a sweep left the user's own")
	}
}

func TestSweepOpensNoPipe(t *testing.T) {
	root := tempRoot(t)
	dir := abandonedProfile(t, root, "swapped")
	listed, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(dir, 0o600); err != nil {
		t.Skip("no named pipes here:", err)
	}
	if r, err := openListed(dir, listed); err == nil {
		r.Close()
		t.Error("a pipe was opened as a profile")
	}
}

func TestASweepThatFailsIsTakenUpByTheNext(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes from a read-only directory")
	}
	root := tempRoot(t)
	held := filepath.Join(abandonedProfile(t, root, "held"), "Default")
	if err := os.MkdirAll(filepath.Join(held, "Cookies"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(held, 0o500); err != nil {
		t.Fatal(err)
	}
	SweepProfiles()
	left, err := filepath.Glob(filepath.Join(root, "*", "Default"))
	if err != nil || len(left) != 1 {
		t.Fatalf("left %q, %v, want the directory that could not be removed", left, err)
	}
	if err := os.Chmod(left[0], 0o700); err != nil {
		t.Fatal(err)
	}
	SweepProfiles()
	if left, _ := os.ReadDir(root); len(left) > 0 {
		t.Errorf("the next sweep left %v", left)
	}
}

func TestClosingWaitsForAHeldFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes from a read-only directory")
	}
	root := tempRoot(t)
	p, err := newProfile()
	if err != nil {
		t.Fatal(err)
	}
	held := filepath.Join(p.dir, "Default")
	if err := os.MkdirAll(filepath.Join(held, "Cookies"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(held, 0o500); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(300*time.Millisecond, func() {
		found, _ := filepath.Glob(filepath.Join(root, "*", "Default"))
		for _, dir := range found {
			os.Chmod(dir, 0o700)
		}
	})
	p.remove()
	if left, _ := os.ReadDir(root); len(left) > 0 {
		t.Errorf("closing left %v", left)
	}
}
