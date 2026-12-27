package interactive

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
)

func declaredNames(t *testing.T, pattern string) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(pattern).FindAllSubmatch(src, -1) {
			names = append(names, string(m[1]))
		}
	}
	if len(names) == 0 {
		t.Fatalf("no source matches %s", pattern)
	}
	return names
}

// alsoInAFreshProcess reruns the calling test by itself, where no other test
// has rendered a component and so registered it.
func alsoInAFreshProcess(t *testing.T) {
	t.Helper()
	const child = "GOFASTR_INTERACTIVE_REGISTER_CHILD"
	if os.Getenv(child) != "" {
		return
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	cmd.Env = append(os.Environ(), child+"=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("in a fresh process: %v\n%s", err, out)
	}
}

func TestEveryDeferredStyleReachesTheCatalog(t *testing.T) {
	alsoInAFreshProcess(t)
	EnsureRegistered()
	var catalog []string
	for _, e := range registry.All() {
		catalog = append(catalog, e.Name)
	}
	for _, name := range declaredNames(t, `lazyStyle\{name: "([^"]+)"`) {
		if !slices.Contains(catalog, name) {
			t.Errorf("style %q is not in the catalog; add it to EnsureRegistered", name)
		}
	}
}

func TestEveryDeferredBehaviorResolvesByName(t *testing.T) {
	alsoInAFreshProcess(t)
	for _, name := range declaredNames(t, `RegisterBehavior\("([^"]+)"`) {
		if !resolveBuiltinBehavior(name) {
			t.Errorf("behavior %q does not resolve; add it to resolveBuiltinBehavior", name)
		}
		if !registry.ResolveBehavior(name) {
			t.Errorf("behavior %q resolved without registering", name)
		}
	}
	if resolveBuiltinBehavior("no-such-behavior") {
		t.Error("an unknown name resolved")
	}
}
