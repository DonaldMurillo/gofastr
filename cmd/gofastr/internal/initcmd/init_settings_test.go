package initcmd

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/internal/filelock"
)

func TestInitWaitsForSettingsWriter(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("OS file locks unavailable")
	}
	dir := t.TempDir()
	conf := filepath.Join(dir, settings.FileName)
	clitest.WriteTestFile(t, conf, "version: 1\n")
	if err := os.Mkdir(filepath.Join(dir, ".gofastr"), 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := os.Create(filepath.Join(dir, ".gofastr", settings.FileName+".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := filelock.Lock(lock); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- initializeSettings(dir) }()
	select {
	case err := <-done:
		t.Fatalf("init returned while another writer held the lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	const updated = "version: 1\nprimitives:\n  strict: false\nunmounted: []\n"
	clitest.WriteTestFile(t, conf, updated)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := clitest.ReadFile(t, dir, settings.FileName); got != updated {
		t.Fatalf("init lost a settings update: %q", got)
	}
	if info, err := os.Stat(conf); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("expected owner-only settings, got %v, %v", info, err)
	}
}

func TestInitPreflightsSettingsLock(t *testing.T) {
	root := inPlaceDir(t, "lock-conflict")
	clitest.WriteTestFile(t, filepath.Join(root, ".gofastr"), "keep")
	if code := runInitCode(t, ".", "--template=ui"); code != 1 {
		t.Fatalf("init with blocked settings lock exited %d", code)
	}
	if got := clitest.ReadFile(t, root, ".gofastr"); got != "keep" {
		t.Fatalf("changed .gofastr to %q", got)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 || entries[0].Name() != ".gofastr" {
		t.Errorf("wrote files before checking the settings lock: %v, %v", entries, err)
	}
}
