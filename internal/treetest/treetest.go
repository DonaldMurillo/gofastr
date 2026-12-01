// Package treetest writes the file trees tests build their fixtures from.
package treetest

import (
	"os"
	"path/filepath"
	"testing"
)

// Write writes each slash-separated path in files, relative to root, with
// its body, creating parent directories owner-only and files 0o600, and
// replacing a file already there.
func Write(t testing.TB, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
