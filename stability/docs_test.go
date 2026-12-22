package stability

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	batteryName        = regexp.MustCompile("`(battery/[a-z]+)`")
	experimentalNotice = regexp.MustCompile("(?m)^# .*\\(`(battery/[a-z]+)`, experimental\\)$")
)

// The tier a reader is told and the tier the manifest assigns are the same:
// stability.md and public-api.md list exactly the manifest's experimental
// batteries, and a guide titled experimental documents one of them.
//
//gofastr:test-reads /docs/public-api.md
//gofastr:test-reads framework/docs/content/
func TestExperimentalBatteriesMatchTheDocs(t *testing.T) {
	want := experimentalBatteries()
	content := filepath.Join("..", "framework", "docs", "content")
	checkExperimentalList(t, want, filepath.Join(content, "stability.md"), "- Packages classified as Experimental", "are exempt")
	checkExperimentalList(t, want, filepath.Join("..", "docs", "public-api.md"), "- **Experimental**:", "- **Internal**:")
	checkExperimentalTitles(t, want, content)
}

func experimentalBatteries() map[string]bool {
	set := map[string]bool{}
	for _, r := range manifest {
		if r.tier == Experimental && strings.HasPrefix(r.prefix, "battery/") {
			set[r.prefix] = true
		}
	}
	return set
}

// checkExperimentalList compares want with the batteries path names between
// from and to.
func checkExperimentalList(t *testing.T, want map[string]bool, path, from, to string) {
	t.Helper()
	_, rest, found := strings.Cut(readFile(t, path), from)
	section, _, ended := strings.Cut(rest, to)
	if !found || !ended {
		t.Fatalf("%s: no experimental list between %q and %q", path, from, to)
	}
	got := map[string]bool{}
	for _, m := range batteryName.FindAllStringSubmatch(section, -1) {
		got[m[1]] = true
	}
	for b := range got {
		if !want[b] {
			t.Errorf("%s calls %s experimental; the manifest does not", path, b)
		}
	}
	for b := range want {
		if !got[b] {
			t.Errorf("%s leaves %s out of its experimental list", path, b)
		}
	}
}

func checkExperimentalTitles(t *testing.T, want map[string]bool, content string) {
	t.Helper()
	guides, err := filepath.Glob(filepath.Join(content, "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	titled := 0
	for _, path := range guides {
		for _, m := range experimentalNotice.FindAllStringSubmatch(readFile(t, path), -1) {
			titled++
			if !want[m[1]] {
				t.Errorf("%s is titled experimental; the manifest gives %s another tier", path, m[1])
			}
		}
	}
	if titled == 0 {
		t.Error("no guide is titled experimental: the title pattern matches nothing")
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}
