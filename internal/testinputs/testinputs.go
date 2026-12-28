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
	"slices"
	"testing"
	"time"
)

type listed struct {
	Dir        string
	Module     *struct{ Main bool }
	EmbedFiles []string
}

// Command reads the directory, embedded files and directories between
// them of every main-module package importPath builds from, so Go's test
// cache keys the calling test on them, and returns the paths it read. env is
// added to the go command's environment, for a build with another GOOS.
func Command(t testing.TB, importPath string, env ...string) []string {
	t.Helper()
	var read []string
	for _, p := range deps(t, importPath, env) {
		if p.Module != nil && p.Module.Main {
			read = append(read, readPackage(t, p)...)
		}
	}
	if len(read) == 0 {
		t.Fatalf("go list -deps %s found no package in the main module", importPath)
	}
	return read
}

func deps(t testing.TB, importPath string, env []string) []listed {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-json=Dir,Module,EmbedFiles", importPath)
	cmd.WaitDelay = 10 * time.Second
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps %s: %v\n%s", importPath, err, stderr.String())
	}
	var all []listed
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listed
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			return all
		} else if err != nil {
			t.Fatalf("go list -deps %s output: %v", importPath, err)
		}
		all = append(all, p)
	}
}

func readPackage(t testing.TB, p listed) []string {
	t.Helper()
	var read []string
	readNew := func(dir string) bool {
		if slices.Contains(read, dir) {
			return false
		}
		if _, err := os.ReadDir(dir); err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		read = append(read, dir)
		return true
	}
	readNew(p.Dir)
	for _, name := range p.EmbedFiles {
		path := filepath.Join(p.Dir, filepath.FromSlash(name))
		//gofastr:allow(rootread) go list named the directory and the embedded file, and nothing is read from it
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		read = append(read, path)
		dir := filepath.Dir(path)
		for readNew(dir) {
			dir = filepath.Dir(dir)
		}
	}
	return read
}
