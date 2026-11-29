package chromedptest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// The reaper kills its process and deletes the profile once its stdin closes, as when the test binary exits.
func TestReaperKillsAndCleansWhenStdinCloses(t *testing.T) {
	sh := reaperShell("linux")
	if sh == "" {
		t.Skip("no sh")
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
