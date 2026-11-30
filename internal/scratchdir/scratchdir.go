// Package scratchdir owns where the app spec gate tests generate their
// scratch packages, and checks that go list ./... cannot see them.
package scratchdir

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/ancestor"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// Root is where the gates generate, relative to the module root.
const Root = "_scratch/appspecs"

const modulePath = "github.com/DonaldMurillo/gofastr"

// ModuleRoot returns the nearest directory at or above the working directory
// that holds a go.mod.
func ModuleRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root, found, err := ancestor.Find(dir, func(dir string) (bool, error) {
		_, err := os.Stat(filepath.Join(dir, "go.mod"))
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	})
	if err != nil {
		t.Fatalf("stat %s: %v", filepath.Join(root, "go.mod"), err)
	}
	if !found {
		t.Fatalf("no go.mod at or above the working directory")
	}
	return root
}

// Package clears the scratch package Root/name, creates it, and returns its
// absolute directory and import path; cleanup removes it.
func Package(t testing.TB, name string) (dir, importPath string) {
	t.Helper()
	dir, importPath, err := Make(ModuleRoot(t), name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Remove(dir) })
	return dir, importPath
}

// Make is Package for a scratch package that outlives one test; the
// caller removes it with Remove.
func Make(moduleRoot, name string) (dir, importPath string, err error) {
	dir = filepath.Join(moduleRoot, filepath.FromSlash(Root), name)
	if err := removeTree(dir); err != nil {
		return "", "", fmt.Errorf("clear stale scratch %s: %w", dir, err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", "", fmt.Errorf("mkdir scratch %s: %w", dir, err)
	}
	return dir, modulePath + "/" + Root + "/" + name, nil
}

// Remove deletes a scratch package Make created, without opening Root.
func Remove(dir string) error {
	return removeTree(dir)
}

func removeTree(dir string) error {
	if fi, err := os.Lstat(dir); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		return os.Remove(dir)
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if err := removeTree(p); err != nil {
				return err
			}
			continue
		}
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// AssertHiddenFromGoList writes a Go package under parent/name and fails t
// if go list ./... in parent lists it.
func AssertHiddenFromGoList(t testing.TB, parent, name string) {
	t.Helper()
	scratch := filepath.Join(parent, name)
	_, statErr := os.Stat(scratch)
	created := errors.Is(statErr, os.ErrNotExist)

	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("probe suffix: %v", err)
	}
	probe := filepath.Join(scratch, "listprobe"+hex.EncodeToString(b[:]))
	if err := os.MkdirAll(probe, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", probe, err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(probe)
		if created {
			_ = os.Remove(scratch)
		}
	})
	if err := fileperm.WriteOwnerOnly(filepath.Join(probe, "probe.go"), []byte("package listprobe\n")); err != nil {
		t.Fatalf("write probe: %v", err)
	}

	cmd := exec.CommandContext(t.Context(), "go", "list", "-e", "-f", "{{.Dir}}", "./...")
	cmd.Dir = parent
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list ./... in %s: %v", parent, err)
	}
	if strings.TrimSpace(string(out)) == "" {
		t.Fatalf("go list ./... in %s listed nothing, so it proves nothing about %s", parent, name)
	}
	if strings.Contains(string(out), filepath.Base(probe)) {
		t.Errorf("go list ./... in %s found the scratch package %s: a scratch directory needs a leading underscore so ./... skips it", parent, name)
	}
}
