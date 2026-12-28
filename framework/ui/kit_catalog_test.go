package ui_test

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	_ "github.com/DonaldMurillo/gofastr/framework/ui"
)

// The catalog of a process that has rendered nothing: package variables are set before any test
// runs, and a component a test renders registers itself.
var kitStylesAtStartup, kitBehaviorsAtStartup = registry.All(), registry.Behaviors()

//gofastr:test-reads /core-ui/interactive/
//gofastr:test-reads /framework/headless/
func TestCatalogHoldsTheWholeKitBeforeAnyRender(t *testing.T) {
	var styles, behaviors []string
	for _, dir := range []string{"../../core-ui/interactive", "../headless", "."} {
		src := packageSource(t, dir)
		styles = append(styles, declaredNames(src, "Name", `registry\.LazyStyle\{Name: |registry\.RegisterStyle\(`)...)
		behaviors = append(behaviors, declaredNames(src, "BehaviorName", `registry\.RegisterBehavior\(\s*`)...)
	}
	if len(styles) < 100 || len(behaviors) < 40 {
		t.Errorf("found %d styles and %d behaviors declared in the kit's source; the patterns above no longer match how it declares them", len(styles), len(behaviors))
	}
	for _, name := range styles {
		if !slices.ContainsFunc(kitStylesAtStartup, func(e *registry.Entry) bool { return e.Name == name }) {
			t.Errorf("style %q is not in the catalog until something renders it, so the first manifest leaves it out; add it to its package's EnsureRegistered", name)
		}
	}
	for _, name := range behaviors {
		if !slices.ContainsFunc(kitBehaviorsAtStartup, func(b *registry.BehaviorEntry) bool { return b.Name == name }) {
			t.Errorf("behavior %q is not in the catalog until something renders it, so the first manifest leaves it out; add it to its package's EnsureRegistered", name)
		}
		if !registry.ResolveBehavior(name) {
			t.Errorf("behavior %q does not resolve by name; add it to its package's resolveBuiltinBehavior", name)
		}
	}
}

//gofastr:test-reads framework/ui/styles/*.css
func TestEveryStylesheetIsServed(t *testing.T) {
	files, err := filepath.Glob("styles/*.css")
	if err != nil || len(files) == 0 {
		t.Fatalf("styles/*.css = %v, %v", files, err)
	}
	src := packageSource(t, ".")
	for _, f := range files {
		if name := filepath.Base(f); !strings.Contains(src, `staticCSS("`+name+`")`) {
			t.Errorf("%s: nothing reads it, so an edit to it changes no page; serve it with staticCSS(%q) or delete it", f, name)
		}
	}
}

func packageSource(t *testing.T, dir string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var src strings.Builder
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src.Write(b)
	}
	return src.String()
}

func declaredNames(src, constSuffix, before string) []string {
	consts := map[string]string{}
	for _, m := range regexp.MustCompile(`\b(\w*`+constSuffix+`)\s*=\s*"([^"]+)"`).FindAllStringSubmatch(src, -1) {
		consts[m[1]] = m[2]
	}
	names := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?:`+before+`)(?:"([^"]+)"|(\w+))`).FindAllStringSubmatch(src, -1) {
		name := m[1]
		if name == "" {
			name = consts[m[2]]
		}
		if name == "" {
			name = "the constant " + m[2]
		}
		names[name] = true
	}
	return slices.Sorted(maps.Keys(names))
}
