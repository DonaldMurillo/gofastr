//gofastr:test-reads /framework/**/*.go /core-ui/**/*.go /battery/**/*.go /examples/**/*.go
//gofastr:test-reads framework/headless/*.js
package headless

import (
	"bytes"
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestBuiltinSpecNamesMatchRegisteredSpecs(t *testing.T) {
	specs := Specs()
	if len(specs) < len(builtinSpecNames) {
		t.Fatalf("Specs() returned %d specs, fewer than %d builtinSpecNames", len(specs), len(builtinSpecNames))
	}
	got := make(map[string]bool, len(specs))
	for _, sp := range specs {
		got[sp.Name] = true
		if !builtinSpecNames[sp.Name] {
			t.Errorf("spec %q registered by registerBuiltinSpecs is missing from builtinSpecNames", sp.Name)
		}
	}
	for name := range builtinSpecNames {
		if !got[name] {
			t.Errorf("builtinSpecNames entry %q was not registered by registerBuiltinSpecs", name)
		}
	}
}

func TestDropHooksHaveOneWriter(t *testing.T) {
	own := filepath.Join("..", "headless", "upload.go")
	for _, dir := range []string{"..", filepath.Join("..", "..", "core-ui"), filepath.Join("..", "..", "battery"), filepath.Join("..", "..", "examples")} {
		if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || path == own {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(b), `"data-hui-drop`) {
				t.Errorf("%s writes a data-hui-drop hook itself; take it from headless.DropHooks, DropListHooks or DropStatusHooks", path)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(own); err != nil {
		t.Fatalf("the hooks' writer moved: %v", err)
	}
}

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

func TestSpecGolden(t *testing.T) {
	var b strings.Builder
	for _, sp := range Specs() {
		for _, c := range sp.Cases(Kit{}) {
			b.WriteString("=== " + sp.Name + " / " + c.Name + " ===\n" + c.Why + "\n" + string(c.HTML) + "\n\n")
		}
	}
	got := b.String()
	const path = "testdata/spec_golden.txt"
	if os.Getenv("GOFASTR_UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatalf("writing golden: %v", err)
		}
		return
	}
	golden, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden: %v (run with GOFASTR_UPDATE_GOLDEN=1 to create)", err)
	}
	if strings.ReplaceAll(string(golden), "\r\n", "\n") != got {
		t.Fatalf("the structure of one or more components changed.\nIf it is intended, regenerate with GOFASTR_UPDATE_GOLDEN=1 and read the diff.\n\n%s",
			firstDifference(string(golden), got))
	}
}

func firstDifference(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) && i < len(g); i++ {
		if w[i] != g[i] {
			return "line " + strconv.Itoa(i+1) + ":\n  want: " + w[i] + "\n   got: " + g[i]
		}
	}
	if len(w) != len(g) {
		return "the fixtures gained or lost lines: " + strconv.Itoa(len(w)) + " -> " + strconv.Itoa(len(g))
	}
	return "(no line differs; whitespace?)"
}

func init() { EnsureRegistered() }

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
