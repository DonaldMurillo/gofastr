// Package testinputs puts a subprocess's source files into the calling
// test's Go test cache key.
package testinputs

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Command reads the directory, embedded files and directories between
// them of every main-module package importPath builds from, so Go's test
// cache keys the calling test on them, and returns the paths it read.
func Command(t testing.TB, importPath string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-json=Dir,Module,EmbedFiles", importPath)
	cmd.WaitDelay = 10 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v\n%s", importPath, err, stderr.String())
	}
	var read []string
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p struct {
			Dir        string
			Module     *struct{ Main bool }
			EmbedFiles []string
		}
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("go list -deps %s output: %v", importPath, err)
		}
		if p.Module == nil || !p.Module.Main {
			continue
		}
		if _, err := os.ReadDir(p.Dir); err != nil {
			t.Fatalf("read %s: %v", p.Dir, err)
		}
		read = append(read, p.Dir)
		listed := map[string]bool{p.Dir: true}
		for _, name := range p.EmbedFiles {
			path := filepath.Join(p.Dir, filepath.FromSlash(name))
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("stat %s: %v", path, err)
			}
			read = append(read, path)
			for dir := filepath.Dir(path); !listed[dir]; dir = filepath.Dir(dir) {
				listed[dir] = true
				if _, err := os.ReadDir(dir); err != nil {
					t.Fatalf("read %s: %v", dir, err)
				}
				read = append(read, dir)
			}
		}
	}
	if len(read) == 0 {
		t.Fatalf("go list -deps %s found no package in the main module", importPath)
	}
	return read
}
