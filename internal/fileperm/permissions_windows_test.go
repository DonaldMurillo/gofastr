//go:build windows

package fileperm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestRestrictProtectsFileDACL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(path, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Restrict(path, false); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("DACL control = %#x, want protected DACL", control)
	}
}

func TestRestrictDirectoryTreeStopsAtRootWithDifferentCase(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ROOT")
	leaf := filepath.Join(filepath.Dir(root), "root", "tenant", "app")
	var visited []string
	err := restrictDirectoryTree(leaf, root, func(path string, directory bool) error {
		if !directory {
			t.Error("tree restriction requested a file ACL")
		}
		visited = append(visited, path)
		return nil
	})
	if err != nil {
		t.Fatalf("restrict tree: %v (visited %v)", err, visited)
	}
	if len(visited) != 3 || !strings.EqualFold(visited[len(visited)-1], root) {
		t.Fatalf("ACL targets = %v; want leaf, tenant, and root only", visited)
	}
}

func TestRestrictDirectoryTreeRejectsOutsideBeforeChangingACL(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	called := false
	err := restrictDirectoryTree(filepath.Join(root, "..", "outside"), root, func(string, bool) error {
		called = true
		return nil
	})
	if err == nil || called {
		t.Fatalf("outside root: error = %v, ACL changed = %v", err, called)
	}
}
