package check

import (
	"os"
	"path/filepath"
	"testing"
)

const adoptedStylesFixture = `(() => {
  const a = () => { const s = new CSSStyleSheet(); return s; }; // 1 new CSSStyleSheet
  const b = (s, css) => s.replaceSync(css);                      // 2 replaceSync
  const c = (s) => { document.adoptedStyleSheets = [s]; };       // 3 adoptedStyleSheets
  const d = () => document.querySelector('[data-cui-css]');      // 4 data-cui-css
  // new CSSStyleSheet() and .replaceSync() in comments are ignored
  const ok = 'CSSStyleSheet'; // plain name without constructor or sink is fine
})();
`

func TestLintAdoptedStylesSinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fixture.js"), []byte(adoptedStylesFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	lintExpectFindings(t, LintAdoptedStylesSinks, dir, 4, "a, b, c, d", "[adopted-styles-sink]")
}

func TestLintAdoptedStylesSinks_DuplicateInNavRejected(t *testing.T) {
	dir := t.TempDir()
	navDir := filepath.Join(dir, "core-ui", "runtime", "frag")
	if err := os.MkdirAll(navDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dup := `(() => {
  const one = (css) => { const s = new CSSStyleSheet(); s.replaceSync(css); document.adoptedStyleSheets = [...document.adoptedStyleSheets, s]; };
  const two = (css) => { const s = new CSSStyleSheet(); s.replaceSync(css); document.adoptedStyleSheets = [...document.adoptedStyleSheets, s]; };
})();
`
	if err := os.WriteFile(filepath.Join(navDir, "nav.js"), []byte(dup), 0o644); err != nil {
		t.Fatal(err)
	}
	lintExpectFindings(t, LintAdoptedStylesSinks, dir, 4, "second new CSSStyleSheet, second replaceSync, two extra adoptedStyleSheets", "[adopted-styles-sink]")
}

func TestLintAdoptedStylesSinks_RepoIsClean(t *testing.T) {
	lintRuntimeRepo(t, "shipped JavaScript creates a second CSSStyleSheet/adoptedStyleSheets sink or reads DOM-carried data-cui-css", LintAdoptedStylesSinks)
}
