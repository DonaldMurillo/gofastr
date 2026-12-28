// Package treetest writes the file trees and small Go programs tests build their fixtures from.
package treetest

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// Write writes each slash-separated path in files, relative to root, with
// its body, creating parent directories owner-only and files 0o600, and
// replacing a file already there. It writes through os.Root, so no path
// can leave root.
func Write(t testing.TB, root string, files map[string]string) {
	t.Helper()
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		body, p := files[name], filepath.FromSlash(name)
		if err := r.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		f, err := r.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Chmod(0o600); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if _, err := f.WriteString(body); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// BuildGo writes source as name.go in dir, builds it, and returns the binary.
func BuildGo(t testing.TB, source, dir, name string) string {
	t.Helper()
	Write(t, dir, map[string]string{name + ".go": source})
	bin := filepath.Join(dir, name)
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, filepath.Join(dir, name+".go")).CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, out)
	}
	return bin
}
