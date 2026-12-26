package headless

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//gofastr:test-reads framework/headless/*.js

func TestBehaviorsArchiveMatchesDisk(t *testing.T) {
	diskPaths, err := filepath.Glob("*.js")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(diskPaths)
	if len(diskPaths) == 0 {
		t.Fatal("expected headless *.js files on disk")
	}

	entries, err := fs.ReadDir(behaviorsFS, ".")
	if err != nil {
		t.Fatal(err)
	}
	archiveNames := make([]string, 0, len(entries))
	for _, de := range entries {
		archiveNames = append(archiveNames, de.Name())
	}
	slices.Sort(archiveNames)
	if !slices.Equal(diskPaths, archiveNames) {
		t.Fatalf("behaviors.tar.gz entries mismatch disk *.js (run `go generate ./framework/headless`):\ndisk:    %v\narchive: %v", diskPaths, archiveNames)
	}

	for _, name := range diskPaths {
		want, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := behaviorsFS.ReadFile(name)
		if err != nil {
			t.Fatalf("behaviors.tar.gz missing %s: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("behaviors.tar.gz entry %s differs from disk %s; run `go generate ./framework/headless`", name, name)
		}
	}
}

func TestResolveBuiltinBehaviorCoversAllRegisteredBehaviors(t *testing.T) {
	EnsureRegistered()
	for _, b := range uiregistry.Behaviors() {
		if b.Name != BehaviorName && !bytes.HasPrefix([]byte(b.Name), []byte("headless-")) {
			continue
		}
		if !resolveBuiltinBehavior(b.Name) {
			t.Fatalf("resolveBuiltinBehavior(%q) = false; add a case in register.go", b.Name)
		}
	}
	if resolveBuiltinBehavior("headless-does-not-exist") {
		t.Fatal("resolveBuiltinBehavior unexpectedly matched unknown name")
	}
}
