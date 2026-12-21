package settingslock

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/filelock"
)

func TestAcquireSerializesSettingsWriters(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "gofastr.settings.yml")
	for range 2 {
		lock, err := Acquire(file)
		if errors.Is(err, errors.ErrUnsupported) {
			t.Skip("OS file locks unavailable")
		}
		if err != nil {
			t.Fatal(err)
		}
		other, err := os.OpenFile(filepath.Join(dir, ".gofastr", "gofastr.settings.yml.lock"), os.O_RDWR, 0)
		if err != nil {
			lock.Close()
			t.Fatal(err)
		}
		if ok, err := filelock.TryLock(other); err != nil || ok {
			t.Errorf("second writer acquired an occupied lock: %t, %v", ok, err)
		}
		if err := lock.Close(); err != nil {
			t.Fatal(err)
		}
		if ok, err := filelock.TryLock(other); err != nil || !ok {
			t.Errorf("lock after first writer closed: %t, %v", ok, err)
		}
		other.Close()
	}
}

func TestAcquireRejectsInvalidStateDirectory(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, ".gofastr")
	if err := os.WriteFile(state, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if lock, err := Acquire(filepath.Join(dir, "gofastr.settings.yml")); err == nil {
		lock.Close()
		t.Fatal("expected an error for a file in place of the lock directory")
	}
	if data, err := os.ReadFile(state); err != nil || string(data) != "keep" {
		t.Fatalf("changed the state file: %q, %v", data, err)
	}
}

func TestAcquireStaysInProject(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, ".gofastr")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if lock, err := Acquire(filepath.Join(dir, "gofastr.settings.yml")); err == nil {
		lock.Close()
		t.Error("settings lock followed a state directory outside the project")
	}
	if files, err := os.ReadDir(outside); err != nil || len(files) != 0 {
		t.Errorf("expected an untouched target, got %v, %v", files, err)
	}
}
