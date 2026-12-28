//go:build unix

package fileperm

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenLeafRefusesSymlinkWithoutLstat(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	f, err := openLeaf(link, os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, _ = f.WriteString("x")
		f.Close()
	}
	if !errors.Is(err, ErrSymlinkLeaf) {
		t.Errorf("openLeaf(symlink) err = %v, want ErrSymlinkLeaf", err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "keep" {
		t.Errorf("victim changed through a symlink: %q", got)
	}
}
