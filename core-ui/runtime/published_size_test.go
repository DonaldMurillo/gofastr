package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

var publishedCoreSize = regexp.MustCompile(`~(\d+) KB gzip`)

// Every page that quotes the core runtime's size quotes the size this tree
// builds, to the nearest KiB.
//
//gofastr:test-reads /README.md
//gofastr:test-reads framework/docs/content/
func TestPublishedCoreSizeMatchesTheBuild(t *testing.T) {
	core, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprint((gzipSize(t, core) + 512) / 1024)
	root := filepath.Join("..", "..")
	docs, err := filepath.Glob(filepath.Join(root, "framework", "docs", "content", "*.md"))
	if err != nil || len(docs) == 0 {
		t.Fatalf("no docs found: %v", err)
	}
	quotes := map[string]int{}
	for _, path := range append(docs, filepath.Join(root, "README.md")) {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range publishedCoreSize.FindAllSubmatch(body, -1) {
			quotes[filepath.Base(path)]++
			if got := string(m[1]); got != want {
				t.Errorf("%s says the core runtime is ~%s KB gzipped; it measures ~%s KB", path, got, want)
			}
		}
	}
	// A reworded claim must not slip out of the check.
	for _, doc := range []string{"README.md", "comparison.md", "plugin-platform.md"} {
		if quotes[doc] == 0 {
			t.Errorf("%s no longer quotes the size as %q; update publishedCoreSize with it", doc, publishedCoreSize)
		}
	}
}
