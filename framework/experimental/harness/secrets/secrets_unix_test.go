//go:build unix

package secrets

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func nestedSecrets(t *testing.T) (child, file string) {
	t.Helper()
	child = filepath.Join(writeRepo(t, "OPENROUTER_API_KEY=from-parent\n"), "child")
	file = filepath.Join(child, secretsRelPath)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	unset(t, "OPENROUTER_API_KEY")
	return child, file
}

func TestUnreadableSecretsFileIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file") // allow-skip: the mode bits do not bind root
	}
	child, file := nestedSecrets(t)
	if err := os.WriteFile(file, []byte("OPENROUTER_API_KEY=from-child\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	path, err := LoadFrom(child)
	if !errors.Is(err, fs.ErrPermission) || path != file || os.Getenv("OPENROUTER_API_KEY") != "" {
		t.Fatalf("LoadFrom = %q, %v with key %q; want the unreadable file's own error", path, err, os.Getenv("OPENROUTER_API_KEY"))
	}
}

func TestSecretsWalkSkipsAFIFO(t *testing.T) {
	child, file := nestedSecrets(t)
	if err := syscall.Mkfifo(file, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := LoadFrom(child); done <- err }()
	select {
	case err := <-done:
		if err != nil || os.Getenv("OPENROUTER_API_KEY") != "from-parent" {
			t.Fatalf("err = %v, key %q; want the parent's file", err, os.Getenv("OPENROUTER_API_KEY"))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("LoadFrom blocked opening a FIFO")
	}
}
