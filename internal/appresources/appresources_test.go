package appresources

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// folder writes files, path to content, with a trailing "*" on the content marking one executable.
func folder(t *testing.T, files map[string]string) *os.Root {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		body, exec := strings.CutSuffix(body, "*")
		mode := os.FileMode(0o600)
		if exec {
			mode = 0o700
		}
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	return openRoot(t, dir)
}

func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func TestCopyKeepsTheListedTree(t *testing.T) {
	src := folder(t, map[string]string{"tools/bin/cc": "cc*", "tools/lib/a.h": "a", "read me.txt": "é"})
	if err := src.Mkdir("empty", 0o700); err != nil {
		t.Fatal(err)
	}
	files, err := List(src)
	if err != nil {
		t.Fatal(err)
	}
	onUnix := runtime.GOOS != "windows"
	want := []File{{"read me.txt", false}, {"tools/bin/cc", onUnix}, {"tools/lib/a.h", false}}
	if !slices.Equal(files, want) {
		t.Fatalf("List = %v, want %v", files, want)
	}
	dst := openRoot(t, t.TempDir())
	if err := Copy(src, dst, files); err != nil {
		t.Fatal(err)
	}
	if got, err := List(dst); err != nil || !slices.Equal(got, want) {
		t.Fatalf("the copy holds %v (%v), want %v", got, err, want)
	}
	if err := Copy(src, dst, files); err == nil {
		t.Fatal("a second copy overwrote the first")
	}
	a, errA := Digest(src)
	b, errB := Digest(dst)
	if errA != nil || errB != nil || a != b {
		t.Fatalf("digests %q (%v) and %q (%v), want the same", a, errA, b, errB)
	}
}

func TestDigestNamesPathsAndContents(t *testing.T) {
	seen := map[string]string{}
	for name, files := range map[string]map[string]string{
		"one file":     {"a": "1"},
		"its content":  {"a": "2"},
		"its name":     {"b": "1"},
		"its folder":   {"x/a": "1"},
		"another file": {"a": "1", "b": ""},
	} {
		sum, err := Digest(folder(t, files))
		if err != nil {
			t.Fatal(err)
		}
		if other, ok := seen[sum]; ok {
			t.Errorf("%q and %q have one digest", name, other)
		}
		seen[sum] = name
	}
}

func refused(t *testing.T, root *os.Root, want string) {
	t.Helper()
	if files, err := List(root); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("List = %d files, %v; want an error with %q", len(files), err, want)
	}
}

func TestListRefusesAFolderWithoutFiles(t *testing.T) {
	root := folder(t, nil)
	if err := root.Mkdir("empty", 0o700); err != nil {
		t.Fatal(err)
	}
	refused(t, root, "no files")
}

func TestListRefusesALink(t *testing.T) {
	root := folder(t, map[string]string{"a": "1"})
	if err := root.Symlink("a", "b"); err != nil {
		t.Skipf("links need a privilege here: %v", err)
	}
	refused(t, root, `"b" cannot be packaged: only regular files`)
}

func TestListRefusesTooMuch(t *testing.T) {
	big := folder(t, map[string]string{"big": ""})
	if err := os.Truncate(filepath.Join(big.Name(), "big"), MaxFileSize+1); err != nil {
		t.Skipf("no sparse file: %v", err)
	}
	refused(t, big, "larger than")
	many := fstest.MapFS{}
	for i := range MaxFiles {
		many[fmt.Sprint(i)] = &fstest.MapFile{}
	}
	if files, err := list(many); err != nil || len(files) != MaxFiles {
		t.Fatalf("list = %d files, %v; want all %d", len(files), err, MaxFiles)
	}
	many["one more"] = &fstest.MapFile{}
	if files, err := list(many); err == nil {
		t.Fatalf("listed %d files, more than %d", len(files), MaxFiles)
	}
}

func TestListRefusesANameSystemsDisagreeOn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no such names")
	}
	refused(t, folder(t, map[string]string{"a\nb": ""}), "printable UTF-8")
}

func TestCheckPath(t *testing.T) {
	for _, name := range []string{"a", "tools/bin/cc", "read me.txt", "é/ü", "..a", ".hidden"} {
		if err := CheckPath(name); err != nil {
			t.Errorf("CheckPath(%q) = %v", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", "../a", "a/../b", "/a", "a/", "a//b", `a\b`, "a\x00b", "a\nb", "a\x7f", "a\u0085", "\xff"} {
		if CheckPath(name) == nil {
			t.Errorf("CheckPath(%q) accepted", name)
		}
	}
}

func TestBesideExe(t *testing.T) {
	for exe, want := range map[string]string{"Notes.exe": "Notes.resources", "My.App.EXE": "My.App.resources", filepath.Join("a.b", "Notes.exe"): filepath.Join("a.b", "Notes.resources")} {
		if got := BesideExe(exe); got != want {
			t.Errorf("BesideExe(%q) = %q, want %q", exe, got, want)
		}
	}
}
