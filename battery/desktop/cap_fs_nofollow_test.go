package desktop

import (
	"os"
	"path/filepath"
	"testing"
)

// fs.writeText replaces a symlink at an allowed path with its own file and leaves the link's target alone.
func TestFSWriteTextDoesNotFollowALink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "note.txt")
	if err := os.Symlink(victim, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	b, _ := newTestBattery(t)
	if err := b.AllowPath(link); err != nil {
		t.Fatal(err)
	}
	if _, err := callMethod(t, b, "fs", "writeText", `{"path":`+quoteJSON(link)+`,"text":"ours"}`); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "keep" {
		t.Fatalf("writeText followed the link: target now %q", got)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("the link was not replaced by a file: %v %v", info, err)
	}
}
