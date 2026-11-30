package fileperm

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestOpenOwnerOnlyRefusesSymlinkLeafAndTightens(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"live", "dangling"} {
		target := victim
		if name == "dangling" {
			target = filepath.Join(dir, "missing")
		}
		link := filepath.Join(dir, name)
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		f, err := OpenOwnerOnly(link, os.O_APPEND|os.O_CREATE|os.O_WRONLY)
		if err == nil {
			_, _ = f.WriteString("x")
			f.Close()
		}
		if !errors.Is(err, ErrSymlinkLeaf) {
			t.Errorf("OpenOwnerOnly(%s symlink) err = %v, want ErrSymlinkLeaf", name, err)
		}
	}
	if got, _ := os.ReadFile(victim); string(got) != "keep" {
		t.Errorf("victim changed through a symlink: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Errorf("a dangling symlink's target was created: %v", err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	f, err := OpenOwnerOnly(victim, os.O_APPEND|os.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if fi, _ := os.Stat(victim); fi.Mode().Perm() != 0o600 {
		t.Errorf("loose file left at %04o, want 0600", fi.Mode().Perm())
	}
}
