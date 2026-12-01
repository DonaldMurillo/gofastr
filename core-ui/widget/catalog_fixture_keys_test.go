package widget

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	fixtureCfg = regexp.MustCompile(`"cfg":\s*\{([^{}]*)\}`)
	fixtureKey = regexp.MustCompile(`"([A-Za-z_][A-Za-z0-9_]*)"\s*:`)
)

// A browser test that serves its own /__gofastr/widgets catalog writes
// each entry's cfg by hand. A key the catalog never sends (a misspelling,
// or a field renamed since) is read by nothing, so the fixture tests
// something the runtime is never given. Every cfg key in a repo test
// fixture is one catalogConfig marshals.
func TestCatalogFixturesUseRealConfigKeys(t *testing.T) {
	known := map[string]bool{}
	ct := reflect.TypeOf(catalogConfig{})
	for i := 0; i < ct.NumField(); i++ {
		name, _, _ := strings.Cut(ct.Field(i).Tag.Get("json"), ",")
		known[name] = true
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	seen := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == ".git" || n == "node_modules" || n == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for _, m := range fixtureCfg.FindAllSubmatch(src, -1) {
			seen++
			for _, k := range fixtureKey.FindAllSubmatch(m[1], -1) {
				if !known[string(k[1])] {
					bad = append(bad, rel+": "+string(k[1]))
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("found no \"cfg\" fixtures under the repo root: the walk is broken, not the tree empty")
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		t.Fatalf("widget catalog fixtures use cfg keys the catalog never sends (see catalogConfig's json tags):\n  %s", strings.Join(bad, "\n  "))
	}
}
