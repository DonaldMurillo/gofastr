//go:build !windows

package log

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func requirePOSIXFileModes(t *testing.T) { t.Helper() }

func setOwnershipSeams(t *testing.T, owner func(os.FileInfo) (int, bool), euid func() int) {
	t.Helper()
	prevOwner, prevEUID := fileOwnerUID, processEUID
	fileOwnerUID, processEUID = owner, euid
	t.Cleanup(func() { fileOwnerUID, processEUID = prevOwner, prevEUID })
}

func setWarnOut(t *testing.T, w io.Writer) {
	t.Helper()
	prev := tightenWarnOut
	tightenWarnOut = w
	t.Cleanup(func() { tightenWarnOut = prev })
}

func TestFileSinkTightensExistingLooseFile(t *testing.T) {
	for _, c := range []struct {
		name                string
		existing, opt, want os.FileMode
	}{
		{"default tightens 0644", 0o644, 0, 0o600},
		{"explicit 0640 tightens 0666", 0o666, 0o640, 0o640},
		{"never loosens", 0o600, 0o644, 0o600},
		{"keeps only bits both allow", 0o604, 0o640, 0o600},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "server.log")
			mustNoErr(t, os.WriteFile(path, []byte("old\n"), 0o600))
			mustNoErr(t, os.Chmod(path, c.existing))
			s, err := FileSink(path, FileOpts{FileMode: c.opt})
			mustNoErr(t, err)
			defer s.Close()
			info, err := os.Stat(path)
			mustNoErr(t, err)
			mustLogIf(t, info.Mode().Perm() != c.want, "mode = %o, want %o", info.Mode().Perm(), c.want)
			b, _ := os.ReadFile(path)
			mustLogIf(t, string(b) != "old\n", "existing content changed: %q", b)
		})
	}
}

func TestFileSinkLeavesSharedLogFileMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.log")
	mustNoErr(t, os.WriteFile(path, []byte("old\n"), 0o600))
	mustNoErr(t, os.Chmod(path, 0o664))
	setOwnershipSeams(t, func(os.FileInfo) (int, bool) { return 0, true }, func() int { return 1000 })
	var warned strings.Builder
	setWarnOut(t, &warned)

	s, err := FileSink(path, FileOpts{})
	mustNoErr(t, err)
	defer s.Close()
	mustNoErr(t, s.Write([]byte(`{"msg":"x"}`)))
	info, err := os.Stat(path)
	mustNoErr(t, err)
	mustLogIf(t, info.Mode().Perm() != 0o664, "shared file mode = %o, want 0664", info.Mode().Perm())
}

func TestFileSinkTightenEPERMWarnsOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.log")
	mustNoErr(t, os.WriteFile(path, []byte("old\n"), 0o600))
	mustNoErr(t, os.Chmod(path, 0o644))
	prev := chmodHandle
	chmodHandle = func(*os.File, os.FileMode) error { return &os.PathError{Op: "chmod", Path: path, Err: syscall.EPERM} }
	t.Cleanup(func() { chmodHandle = prev })
	var warned strings.Builder
	setWarnOut(t, &warned)

	s, err := FileSink(path, FileOpts{})
	mustNoErr(t, err)
	defer s.Close()
	fs := s.(*fileSink)
	for range 3 {
		fs.mu.Lock()
		_ = fs.f.Close()
		fs.f = nil
		fs.mu.Unlock()
		mustNoErr(t, s.Write([]byte(`{"msg":"y"}`)))
	}
	n := strings.Count(warned.String(), "log: could not tighten")
	mustLogIf(t, n != 1, "tighten warnings = %d, want 1; output:\n%s", n, warned.String())
}
