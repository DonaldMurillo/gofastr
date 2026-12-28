//gofastr:test-reads framework/ui/dictate.js framework/ui/dictate-audio.js framework/ui/dictate-ui.js
//gofastr:test-reads framework/ui/styles/*.css
package ui

import (
	"bytes"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

func init() { EnsureRegistered() }

func TestDictateAssetsArchiveMatchesDisk(t *testing.T) {
	for _, file := range []string{"dictate.js", "dictate-audio.js", "dictate-ui.js"} {
		got := dictateAssetsFS.MustString(file)
		want, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if got != string(want) {
			t.Errorf("%s differs from dictate_assets.tar.gz (got %d B, want %d B); run `go generate ./framework/ui`", file, len(got), len(want))
		}
	}
}

func TestUIStylesArchiveMatchesDisk(t *testing.T) {
	diskPaths, err := filepath.Glob("styles/*.css")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(diskPaths)
	if len(diskPaths) == 0 {
		t.Fatal("expected framework/ui/styles/*.css files on disk")
	}
	entries, err := fs.ReadDir(uiStylesFS, "styles")
	if err != nil {
		t.Fatal(err)
	}
	archivePaths := make([]string, 0, len(entries))
	for _, de := range entries {
		archivePaths = append(archivePaths, "styles/"+de.Name())
	}
	slices.Sort(archivePaths)
	if !slices.Equal(diskPaths, archivePaths) {
		t.Fatalf("styles.tar.gz entries mismatch disk styles/*.css: disk=%d archive=%d", len(diskPaths), len(archivePaths))
	}
	for _, rel := range diskPaths {
		want, err := os.ReadFile(filepath.FromSlash(rel))
		if err != nil {
			t.Fatal(err)
		}
		got, err := uiStylesFS.ReadFile(rel)
		if err != nil {
			t.Fatalf("styles.tar.gz missing %s: %v", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("styles.tar.gz entry %s differs from disk; run `go generate ./framework/ui`", rel)
		}
	}
}

func TestFocusRingIsNeutral(t *testing.T) {
	t.Parallel()
	colorRing := regexp.MustCompile(`outline:\s*(?:[0-9.]+px|var\(--stroke-focus(?:,\s*[0-9.]+px)?\)) solid var\((--fui-primary,\s*var\()?--color-(primary|danger|accent|info|success|warning)` +
		`|focus-visible[^{]*\{[^}]*box-shadow:[^;}]*var\(--color-(primary|danger|accent|info|success|warning)`)
	thm := style.DefaultTheme()
	for _, e := range registry.All() {
		for _, m := range colorRing.FindAllString(e.CSSFor(thm), -1) {
			t.Errorf("%s: %q; spell the ring outline: var(--stroke-focus, 2px) solid var(--color-text-subtle)", e.Name, m)
		}
	}
}

func TestSheetVarsNameDeclaredTokens(t *testing.T) {
	hostSet := []string{"--nav-h", "--color-overlay"}
	declRe := regexp.MustCompile(`(--[A-Za-z0-9_-]+)\s*:`)
	readRe := regexp.MustCompile(`var\((--[A-Za-z0-9_-]+)`)
	knob := regexp.MustCompile(`^--(ui|fui|cui|hui)-`)
	thm := style.DefaultTheme()
	declared := map[string]bool{}
	for _, root := range []string{thm.CSSCustomProperties(), theme.Default(theme.Overrides{}).CSSCustomProperties()} {
		for _, m := range declRe.FindAllStringSubmatch(root, -1) {
			declared[m[1]] = true
		}
	}
	sheets := map[string]string{"app.InterceptOverlayCSS": app.InterceptOverlayCSS()}
	for _, e := range registry.All() {
		css := e.CSSFor(thm)
		sheets[e.Name] = css
		for _, m := range declRe.FindAllStringSubmatch(css, -1) {
			declared[m[1]] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(sheets)) {
		seen := map[string]bool{}
		for _, m := range readRe.FindAllStringSubmatch(sheets[name], -1) {
			v := m[1]
			if !declared[v] && !knob.MatchString(v) && !slices.Contains(hostSet, v) && !seen[v] {
				seen[v] = true
				t.Errorf("%s reads %s, which no theme or sheet declares", name, v)
			}
		}
	}
	if !strings.Contains(thm.CSSCustomProperties(), "--radii-lg") {
		t.Fatal("theme root lost --radii-lg")
	}
}

func TestEveryThemeTokenReferenceResolves(t *testing.T) {
	defined := map[string]bool{}
	families := map[string]bool{
		"shadows": true, "fonts": true, "zindex": true, "durations": true,
		"easings": true, "colors": true, "radius": true, "ring": true,
	}
	thm := style.DefaultTheme()
	declRe := regexp.MustCompile(`(--[a-z][a-z0-9-]*)\s*:`)
	for _, m := range declRe.FindAllStringSubmatch(thm.CSSCustomProperties(), -1) {
		defined[m[1]] = true
		families[strings.SplitN(strings.TrimPrefix(m[1], "--"), "-", 2)[0]] = true
	}
	delete(families, "fui")
	delete(families, "ui")
	sheets := collectTokenSheets(t, thm, declRe, defined)
	refRe := regexp.MustCompile(`var\(\s*(--([a-z][a-z0-9]*)-[a-z0-9-]+)`)
	missing := map[string][]string{}
	for where, body := range sheets {
		for _, m := range refRe.FindAllStringSubmatch(body, -1) {
			if families[m[2]] && !defined[m[1]] {
				missing[m[1]] = append(missing[m[1]], where)
			}
		}
	}
	for _, tok := range slices.Sorted(maps.Keys(missing)) {
		files := missing[tok]
		slices.Sort(files)
		t.Errorf("%s referenced but never defined — used in %v", tok, slices.Compact(files))
	}
}

func collectTokenSheets(t *testing.T, thm style.Theme, declRe *regexp.Regexp, defined map[string]bool) map[string]string {
	t.Helper()
	sheets := map[string]string{}
	for _, e := range registry.All() {
		css := e.CSSFor(thm)
		sheets["sheet "+e.Name] = css
		for _, m := range declRe.FindAllStringSubmatch(css, -1) {
			defined[m[1]] = true
		}
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	layouts, err := filepath.Glob(filepath.Join("..", "..", "core-ui", "app", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range append(files, layouts...) {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		sheets[f] = string(src)
	}
	return sheets
}

func balancedBraceEnd(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
		}
		if depth == 0 {
			return i
		}
	}
	return -1
}

func mediaBlocks(css, query string) (inside []string, outside string) {
	var out strings.Builder
	for {
		at := strings.Index(css, "@media")
		if at < 0 {
			out.WriteString(css)
			break
		}
		relOpen := strings.IndexByte(css[at:], '{')
		if relOpen < 0 {
			out.WriteString(css)
			break
		}
		open := at + relOpen
		end := balancedBraceEnd(css, open)
		if end < 0 {
			out.WriteString(css)
			break
		}
		if strings.Contains(css[at:open], query) {
			out.WriteString(css[:at])
			inside = append(inside, css[open+1:end])
		} else {
			out.WriteString(css[:end+1])
		}
		css = css[end+1:]
	}
	return inside, out.String()
}

func keyframes(t *testing.T, css, name string) string {
	t.Helper()
	at := strings.Index(css, "@keyframes "+name)
	if at < 0 {
		t.Fatalf("no @keyframes %s in:\n%s", name, css)
	}
	open := at + strings.IndexByte(css[at:], '{')
	end := balancedBraceEnd(css, open)
	if end < 0 {
		t.Fatalf("unterminated @keyframes %s", name)
	}
	return css[open+1 : end]
}

var motionProps = regexp.MustCompile(`\b(transform|translate|rotate|scale|background-position|inset|left|right|top|bottom|inline-size|block-size|width|height)\s*:`)

func TestCollapsibleChevronTurnsOnlyWithoutReducedMotion(t *testing.T) {
	t.Parallel()
	css := collapsibleStyle.Entry().CSSFor(style.DefaultTheme())
	inside, outside := mediaBlocks(css, "prefers-reduced-motion: no-preference")
	if strings.Contains(outside, "transition") {
		t.Errorf("a collapsible transition sits outside the no-preference block:\n%s", outside)
	}
	if len(inside) != 1 || !strings.Contains(inside[0], "transition:rotate") {
		t.Errorf("the chevron's rotate transition is not gated on no-preference: %q", inside)
	}
}

func TestSpinnerHoldsStillUnderReducedMotion(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&spinnerStyle)
	inside, _ := mediaBlocks(css, "prefers-reduced-motion: reduce")
	if len(inside) != 1 {
		t.Fatalf("want one reduced-motion block in spinner sheet, got %d", len(inside))
	}
	block := inside[0]
	for _, part := range []string{".fui-spinner__ring", ".fui-spinner__dot", ".fui-spinner__cell"} {
		if !strings.Contains(block, part) {
			t.Errorf("reduced motion does not cover %s:\n%s", part, block)
		}
	}
	if !strings.Contains(block, "animation: fui-spinner-breathe") {
		t.Errorf("reduced motion keeps moving keyframes:\n%s", block)
	}
	if motionProps.MatchString(keyframes(t, css, "fui-spinner-breathe")) {
		t.Errorf("reduced-motion keyframe moves something")
	}
}

func TestProgressIndeterminateSweepsAndHoldsStillUnderReducedMotion(t *testing.T) {
	t.Parallel()
	css := sheetCSS(&progressStyle)
	_, outside := mediaBlocks(css, "prefers-reduced-motion: reduce")
	if !strings.Contains(outside, ".fui-progress__bar:indeterminate {") || !strings.Contains(outside, "animation: fui-progress-sweep") {
		t.Errorf("indeterminate bar draws no sweep:\n%s", outside)
	}
	if !strings.Contains(keyframes(t, css, "fui-progress-sweep"), "background-position") {
		t.Errorf("sweep keyframe moves nothing")
	}
	inside, _ := mediaBlocks(css, "prefers-reduced-motion: reduce")
	held := false
	for _, blk := range inside {
		if strings.Contains(blk, ":indeterminate") && strings.Contains(blk, "animation: fui-progress-breathe") {
			held = true
		}
		if strings.Contains(blk, "fui-progress-sweep") {
			t.Errorf("reduced-motion block runs the sweep: %q", blk)
		}
	}
	if !held {
		t.Fatalf("reduced motion leaves indeterminate sweep running: %q", inside)
	}
	if motionProps.MatchString(keyframes(t, css, "fui-progress-breathe")) {
		t.Errorf("reduced-motion keyframe moves something")
	}
}

func TestProgressNegativeValueIsIndeterminate(t *testing.T) {
	t.Parallel()
	h := string(Progress(ProgressConfig{Label: "Uploading", Value: -1}))
	at := strings.Index(h, "<progress")
	if at < 0 {
		t.Fatalf("no <progress> in %s", h)
	}
	if strings.Contains(h[at:at+strings.IndexByte(h[at:], '>')], " value=") {
		t.Errorf("indeterminate bar carries a value: %s", h)
	}
}
