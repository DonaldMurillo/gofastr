package treegate

import (
	"fmt"
	"go/ast"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/check"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/internal/sourcewalk"
)

// Source-level contract gates for registered behaviours, over the
// packages that own them rather than the registrations this test binary
// happens to link (core-ui/ARCHITECTURE.md, "Component behaviour:
// the same seam"). framework/ui's behavior_test.go covers the two action
// adapters through the registry; this one walks the tree, so a module
// registered by a package core-ui/runtime cannot import is held to the
// same rule.

// loadedFlagAssign matches the loadedModules ASSIGNMENT (an equals
// sign follows the identifier), never the identifier alone: every
// module's early-return guard READS loadedModules before any listener,
// so a bare identifier match is satisfied by the guard and holds
// nothing — the first mutation run of this gate proved that the hard
// way (flag moved to the end of toggleaction.js, gate still green).
// It matches the per-module WRITE (`loadedModules[NAME] = true`,
// `(… loadedModules … {}).name = true`, minified `!0` included), not
// the table initialisation `loadedModules = loadedModules || {}`,
// which a module may put at the top while its own flag stays at the
// end; the fixture test below proves the difference.
var loadedFlagAssign = regexp.MustCompile(`loadedModules[^;]*?(\[[^\]]*\]|\.[A-Za-z_$][\w$]*)\s*=\s*(true|!0)`)

// flagBeforeInstall reports whether src writes its loaded flag before
// its first addEventListener; "" when it does, otherwise the reason.
func flagBeforeInstall(src string) string {
	src = minify.Minify(src)
	am := loadedFlagAssign.FindStringIndex(src)
	if am == nil {
		return "never sets its loaded flag"
	}
	if inst := strings.Index(src, "addEventListener"); inst != -1 && inst < am[0] {
		return "installs a listener before setting its loaded flag"
	}
	return ""
}

// The gate's own fixtures: an init of the table at the top with the
// flag at the end must fail, the flag first must pass, and a
// minified `!0` counts as true.
func TestFlagBeforeInstallReadsTheWriteNotTheInit(t *testing.T) {
	cases := []struct {
		name, src string
		ok        bool
	}{
		{"init at top, flag at end", `NS.loadedModules = NS.loadedModules || {}; document.addEventListener('click', f); NS.loadedModules[NAME] = true;`, false},
		{"flag first", `NS.loadedModules = NS.loadedModules || {}; NS.loadedModules[NAME] = true; document.addEventListener('click', f);`, true},
		{"one-liner adapter form", `(NS.loadedModules = NS.loadedModules || {})[NAME] = true; document.addEventListener('click', f);`, true},
		{"kernel dotted form, minified", `(window.__gofastr.loadedModules||={}).reveal=!0;document.addEventListener("click",f)`, true},
		{"no flag at all", `document.addEventListener('click', f);`, false},
		{"flag only in a comment", "// NS.loadedModules[NAME] = true;\ndocument.addEventListener('click', f);", false},
		{"listener only in a comment", "/* document.addEventListener('click', f); */ NS.loadedModules[NAME] = true;", true},
	}
	for _, c := range cases {
		if got := flagBeforeInstall(c.src) == ""; got != c.ok {
			t.Errorf("%s: pass=%v, want %v", c.name, got, c.ok)
		}
	}
}

// A registered module sets its loadedModules flag before it installs
// anything: the loader resolves on registration, and a script that
// failed halfway with its flag unset has its cached promise dropped, so
// a later loadModule re-executes the file and installs every listener
// of the first pass a second time. The check runs on the minified
// source so a comment naming either token cannot satisfy it.
//
//gofastr:test-reads importers:github.com/DonaldMurillo/gofastr/core-ui/registry
func TestRegisteredBehaviorsSetLoadedFlagBeforeInstalling(t *testing.T) {
	files, err := check.RegisteredBehaviorSources(repoRoot)
	if err != nil {
		t.Fatalf("registered behaviours: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no registered behaviour sources found under the repo root: the walk is broken, not the tree empty")
	}
	for _, f := range files {
		// The walk returns paths under repoRoot; report them from the
		// root so they read as tree-shaped paths.
		rel, _ := filepath.Rel(repoRoot, f)
		rel = filepath.ToSlash(rel)
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if why := flagBeforeInstall(string(raw)); why != "" {
			t.Errorf("%s %s: a retry re-executes the file and would install it twice", rel, why)
		}
	}
}

// globalFetch matches a use of the global fetch: a call, the bare name handed on as a value.
var globalFetch = regexp.MustCompile(`(^|[^\w.$'"` + "`" + `])fetch\s*([(;,)}\]]|$)|\?\s*fetch\b|\b(window|globalThis|self)\s*(\?\.|\.)\s*fetch\b|\b(window|globalThis|self)\s*(\?\.)?\s*\[\s*["'` + "`" + `]fetch["'` + "`" + `]\s*\]`)

// The guard's pattern, case by case: every shape that reaches the
// global fetch matches, and the spellings that do not reach it stay quiet.
func TestGlobalFetchPattern(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]bool{
		`fetch(url)`:                        true,
		`await fetch(url, init);`:           true,
		`const f = fetch`:                   true,
		`const f = fetch;`:                  true,
		`run(fetch)`:                        true,
		`const o = { go: fetch }`:           true,
		`const a = [fetch]`:                 true,
		`const g = cond ? fetch : null`:     true,
		`const g = cond ? null : fetch;`:    true,
		`window.fetch(url)`:                 true,
		`globalThis?.fetch`:                 true,
		`self.fetch.bind(self)`:             true,
		`globalThis["fetch"](url)`:          true,
		`window['fetch'](url)`:              true,
		"self[`fetch`]":                     true,
		`_fetch(url)`:                       false,
		`NS.fetch(url)`:                     false,
		`window.__gofastr.fetch(url)`:       false,
		`prefetch(url)`:                     false,
		`$fetch(url)`:                       false,
		`fetch: _fetch,`:                    false,
		`console.warn('refused fetch:', u)`: false,
		`const msg = "fetch";`:              false,
		`fetchAll(url)`:                     false,
	} {
		if got := globalFetch.MatchString(line); got != want {
			t.Errorf("globalFetch.MatchString(%q) = %v, want %v", line, got, want)
		}
	}
}

// fetchExempt holds the JavaScript that runs where no host transport exists or that is built from checked sources.
var fetchExempt = map[string]bool{
	"core-ui/runtime/frag/boot-embed.js": true,
	"internal/wasmhost/js/browser.js":    true,
	"internal/wasmhost/js/cloudflare.js": true,
}

// TestJSFetchesThroughHost: every request page JavaScript makes goes through the host transport.
//
//gofastr:test-reads *.js
func TestJSFetchesThroughHost(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	skipDir := map[string]bool{".git": true, ".claude": true, "_scratch": true, "kiln": true, "examples": true, "internal/testapps": true, "testdata": true,
		"node_modules": true, "dist": true, ".gofastr": true, "framework/experimental": true, "benchmarks/compare": true}
	bad, scanned, err := scanTreeForGlobalFetch(root, skipDir)
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 50 {
		t.Fatalf("scanned %d JavaScript files from %s; the walk lost the tree", scanned, root)
	}
	if len(bad) > 0 {
		t.Errorf("global fetch in page JavaScript; call _fetch (kernel fragments), NS.fetch (modules, behaviours) or window.__gofastr.fetch (battery scripts):\n%s", strings.Join(bad, "\n"))
	}
}

func scanTreeForGlobalFetch(root string, skipDir map[string]bool) ([]string, int, error) {
	var bad []string
	scanned := 0
	prefix := root + string(filepath.Separator)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, prefix))
		if d.IsDir() {
			if skipDir[rel] || skipDir[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".js") || fetchExempt[rel] {
			return nil
		}
		hits, readErr := scanJSFileForGlobalFetch(path, rel)
		if readErr != nil {
			return readErr
		}
		scanned++
		bad = append(bad, hits...)
		return nil
	})
	return bad, scanned, err
}

func scanJSFileForGlobalFetch(path, rel string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var bad []string
	for i, line := range strings.Split(string(b), "\n") {
		if isDisallowedGlobalFetchLine(rel, line) {
			bad = append(bad, fmt.Sprintf("%s:%d: %s", rel, i+1, strings.TrimSpace(line)))
		}
	}
	return bad, nil
}

func isDisallowedGlobalFetchLine(rel, line string) bool {
	trim := strings.TrimSpace(line)
	if strings.HasPrefix(trim, "//") || strings.HasPrefix(trim, "*") {
		return false
	}
	// The two fallbacks: the kernel's _fetch, and the hostFetch
	// helper a battery script uses on a page with no runtime.
	if rel == "core-ui/runtime/frag/kernel.js" && strings.Contains(trim, "t(input, init) : fetch(input, init)") {
		return false
	}
	if strings.HasPrefix(trim, "const hostFetch = ") && strings.Contains(trim, "window.__gofastr.fetch) || fetch)(u, i)") {
		return false
	}
	return globalFetch.MatchString(line)
}

// How an app.LazyJS screen starts each marker's module.
const (
	onAction = "action" // lazy.js captures the reader's first action on it, or nothing happens before one
	atIdle   = "idle"   // it must work without, or before, an action lazy.js captures
	atOnce   = "eager"  // what the reader does before the JS is in is lost, so the screen does not use lazy.js
	asAsked  = "fresh"  // background freshness, which waits for the trigger the app asked for
)

// lazyStart classifies every selector a kernel marker or a registered behaviour names.
var lazyStart = map[string]string{
	`[data-cui-rpc]`:                    onAction,
	`[data-kiln-tool]`:                  onAction,
	`[data-cui-fill-input]`:             onAction,
	`[data-cui-clear-on-esc]`:           onAction,
	`[data-cui-submit-on-enter]`:        onAction,
	`[data-cui-compute]`:                onAction,
	`[data-cui-popover-anchor]`:         onAction,
	`[data-cui-widget]`:                 onAction, // uihost reads the definition of a widget the page opens
	`[data-cui-open]`:                   onAction,
	`[data-cui-dropdown-wrap]`:          onAction,
	`[data-cui-animate-signal]`:         onAction,
	`[data-cui-drag-dismiss="true"]`:    onAction,
	`[data-cui-vt]`:                     onAction,
	`[data-cui-vt-kinds]`:               onAction,
	`[data-hui-reveal]`:                 onAction,
	`[data-hui-color]`:                  onAction,
	`[data-hui-action]`:                 onAction,
	`[data-hui-system]`:                 onAction,
	`[data-hui-table]`:                  onAction,
	`[data-hui-selection]`:              onAction,
	`[data-hui-carousel]`:               onAction,
	`[data-hui-tag-input]`:              onAction,
	`[data-hui-repeater]`:               onAction,
	`[data-hui-combobox-input]`:         onAction,
	`[data-hui-copy]`:                   onAction,
	`[data-hui-counter-value]`:          onAction,
	`[data-hui-number-input-decrement]`: onAction,
	`[data-hui-slider-output]`:          onAction,
	`[data-hui-range-slider]`:           onAction,
	`[data-hui-json]`:                   onAction,
	`[data-hui-datepicker]`:             onAction,
	`[data-hui-disclosure]`:             onAction,
	`[data-hui-toast-stack]`:            onAction,
	`[data-cui-toast-stack]`:            onAction,
	`[data-hui-network-retry]`:          onAction,
	`[data-hui-fullscreen]`:             onAction,
	`[data-hui-menu]`:                   onAction,
	`[data-hui-menu-trigger]`:           onAction,
	`[data-hui-theme-toggle]`:           onAction,
	`[data-hui-theme-picker]`:           onAction,
	`[data-hui-shortcut-focus]`:         onAction,
	`[data-hui-shortcut-click]`:         onAction,
	`[data-cui-signal-mode="number"]`:   onAction,
	`[data-hui-otp]`:                    onAction,
	`[data-hui-overlay]`:                onAction,
	`[data-hui-panehost]`:               onAction,
	`[data-hui-table-row-click]`:        onAction,
	`[data-hui-selection-copy]`:         onAction,
	`[data-hui-sidebar]`:                onAction,
	`[data-hui-sidebar-group-toggle]`:   onAction,
	`[data-hui-sortable]`:               onAction,
	`[data-hui-tabs]`:                   onAction,
	`[data-hui-tooltip]`:                onAction,
	`[data-hui-tree]`:                   onAction,
	`[data-hui-drop-trigger]`:           onAction,
	`[data-hui-drop-preview-for]`:       onAction,
	`[data-hui-drop-item-template]`:     onAction,
	`[data-hui-drop-removable]`:         onAction,
	`[data-hui-upload-mode]`:            onAction,
	`[data-hui-upload-url]`:             onAction,
	`[data-hui-field]`:                  onAction,
	`[data-hui-choice]`:                 onAction,
	`[data-hui-step-wizard]`:            onAction,
	`[data-cui-live-m]`:                 onAction,
	`[data-cui-dir="rtl"]`:              onAction,
	`[data-cui-bundle-href]`:            onAction,
	`[data-cui-dictate]`:                onAction,
	`[data-fui-dropzone-preview]`:       onAction,
	`[data-fui-lightbox]`:               onAction,
	`[data-fui-local-form]`:             onAction,
	`[data-search]`:                     onAction,
	`[data-cui-static]`:                 onAction,

	`[data-cui-tick-elapsed]`:            atIdle,
	`[data-cui-persist-storage]`:         atIdle,
	`[data-cui-charcount-source]`:        atIdle,
	`[data-cui-disable-when-invalid]`:    atIdle,
	`[data-cui-computed]`:                atIdle,
	`[data-cui-autogrow]`:                atIdle,
	`[data-cui-reveal]`:                  atIdle,
	`[data-hui-form-errors]`:             atIdle,
	`[data-hui-drop]`:                    atIdle,
	`[data-hui-carousel-rotate-ms]`:      atIdle,
	`[data-cui-spa]`:                     atIdle,
	`[data-cui-confirm]`:                 atIdle,
	`[data-hui-leave-guard]`:             atIdle,
	`[data-hui-counter-animate]`:         atIdle,
	`[data-hui-disclosure-persist]`:      atIdle,
	`[data-hui-toast-ttl-ms]`:            atIdle,
	`[data-hui-multiselect]`:             atIdle,
	`[data-hui-back-to-top]`:             atIdle,
	`[data-hui-theme-option]`:            atIdle,
	`[data-hui-theme-pick]`:              atIdle,
	`[data-hui-pane-deeplink]`:           atIdle,
	`[data-hui-pane-open]`:               atIdle,
	`[data-hui-rail]`:                    atIdle,
	`[data-hui-toc]`:                     atIdle,
	`[data-hui-resizable]`:               atIdle,
	`[data-hui-sidebar-storage]`:         atIdle,
	`[data-hui-sortable-grip]`:           atIdle,
	`[data-hui-toolbar-overflow]`:        atIdle,
	`[data-hui-validation-live]`:         atIdle,
	`[data-hui-when]`:                    atIdle,
	`[data-cui-comp="cui-section-menu"]`: atIdle,
	`[data-cui-comp="cui-phone-sheet"]`:  atIdle,
	`[data-cui-comp="ui-search-input"]`:  atIdle,
	`[data-cui-browser-zone]`:            atIdle,
	`[data-cui-time-choice]`:             atIdle,
	`[data-passkey-login]`:               atIdle,
	`[data-passkey-autofill]`:            atIdle,
	`[data-passkey-register]`:            atIdle,
	`[data-passkey-upgrade]`:             atIdle,
	`[data-passkey-rename]`:              atIdle,
	`[data-passkey-delete]`:              atIdle,
	`[data-passkey-reauth]`:              atIdle,
	`[data-passkey-list]`:                atIdle,
	`[data-search-page]`:                 atIdle,
	`[data-fui-local-list]`:              atIdle,
	`[data-fui-local-count]`:             atIdle,
	`[data-fui-canvas]`:                  atIdle,
	`[data-fui-canvas-select]`:           atIdle,
	`[data-fui-board]`:                   atIdle,
	`[data-fui-board-edit]`:              atIdle,

	`[data-hui-combobox-pick]`: atOnce, // a name cleared or changed by typing empties the hidden id on blur

	`[data-cui-push]`:              asAsked,
	`[data-hui-system-offline]`:    asAsked,
	`[data-cui-poll]`:              asAsked,
	`[data-hui-notification-bell]`: asAsked,
	`[data-cui-live-ch]`:           asAsked,
	`[data-cui-live]`:              asAsked,
	`[data-cui-live-field]`:        asAsked,
	`[data-cui-live-feed]`:         asAsked,
}

// kernelMarkers is every [data-*] selector in boot.js's _moduleMarkers.
func kernelMarkers(t *testing.T) map[string]bool {
	t.Helper()
	boot, err := os.ReadFile(filepath.Join(coreUI, "runtime", "frag", "boot.js"))
	if err != nil {
		t.Fatal(err)
	}
	_, table, _ := strings.Cut(string(boot), "_moduleMarkers = [")
	table, _, _ = strings.Cut(table, "];")
	all := map[string]bool{}
	for _, m := range regexp.MustCompile(`\[data-[a-z-]+(?:="[^"]*")?\]`).FindAllString(table, -1) {
		all[m] = true
	}
	if len(all) == 0 {
		t.Fatal("no marker found in boot.js's _moduleMarkers")
	}
	return all
}

// registrations returns the source of each registry.RegisterBehavior call in src as a file of its own,
// so MarkerSelectors, lazyClasses and Interactions read one behaviour at a time.
func registrations(src string) []string {
	var out []string
	registryCalls(src, "RegisterBehavior", func(call *ast.CallExpr) {
		local := "."
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			local = types.ExprString(sel.X)
		}
		// registryCalls parses into a new file set, whose first file starts at position 1.
		out = append(out, "package p\nimport "+local+" "+strconv.Quote(RegistryImportPath)+"\nvar _ = "+src[call.Pos()-1:call.End()-1]+"\n")
	})
	return out
}

var lazyClassNames = map[string]registry.LazyClass{"LazyIdle": registry.LazyIdle, "LazyEager": registry.LazyEager}

// lazyClasses returns the registry.LazyLoad options in src with the selectors they name, and every argument it cannot read.
func lazyClasses(src string) (opts []registry.BehaviorOption, named, unread []string) {
	_ = registryCalls(src, "LazyLoad", func(call *ast.CallExpr) {
		class := types.ExprString(call.Args[0])
		var selectors []string
		for _, a := range call.Args[1:] {
			if s, ok := stringLit(a); ok {
				selectors = append(selectors, s)
			} else {
				unread = append(unread, types.ExprString(a))
			}
		}
		c, ok := lazyClassNames[class[strings.LastIndex(class, ".")+1:]]
		if !ok {
			unread = append(unread, class)
			return
		}
		opts = append(opts, registry.LazyLoad(c, selectors...))
		named = append(named, selectors...)
	})
	return opts, named, unread
}

func skipsRegistrations(path, name string) bool {
	return path != repoRoot && (slices.Contains([]string{"examples", "testdata", "node_modules"}, name) || strings.HasPrefix(name, "."))
}

// registeringFiles is the tree's Go files that register a behaviour. Apps under examples/ are left out.
func registeringFiles(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := sourcewalk.Walk(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipsRegistrations(path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if strings.Contains(string(raw), "RegisterBehavior(") {
			files[path] = string(raw)
		}
		return err
	})
	if err != nil || len(files) == 0 {
		t.Fatalf("%d files register a behaviour: %v", len(files), err)
	}
	return files
}

// registerFromSource registers the one behaviour src holds under name and returns the selectors it
// names. This package cannot import most of the packages that register one.
func registerFromSource(t *testing.T, name, src string) []string {
	t.Helper()
	markers, badM := MarkerSelectors(src)
	lazy, named, badL := lazyClasses(src)
	keys, badK := Interactions(src)
	if bad := slices.Concat(badM, badL, badK); len(bad) > 0 {
		t.Errorf("the gate cannot read %q in %s; write it as a literal", bad, src)
	}
	if len(markers) == 0 {
		return nil // OnRequest
	}
	registry.RegisterBehavior(name, "x", append(lazy, registry.Markers(markers...), registry.Interactions(keys...))...)
	return append(markers, named...)
}

// A marker without a row, or whose screen starts otherwise than its row says, fails: a new marker and a
// new keydown interaction both need someone to decide what a lazy page does before the JS is in.
//
//gofastr:test-reads core-ui/runtime/frag/ importers:github.com/DonaldMurillo/gofastr/core-ui/registry
func TestLazyStartIsClassified(t *testing.T) {
	registry.IsolateForTest(t)
	markers := kernelMarkers(t)
	for _, raw := range registeringFiles(t) {
		for _, src := range registrations(raw) {
			for _, m := range registerFromSource(t, fmt.Sprint("b", len(registry.Behaviors())), src) {
				markers[m] = true
			}
		}
	}
	for m := range markers {
		class, ok := lazyStart[m]
		if !ok {
			t.Errorf("%s has no row in lazyStart: decide whether lazy.js starts it on the reader's first action, and give it registry.LazyLoad if not", m)
			continue
		}
		want := map[string]registry.LazyClass{atIdle: registry.LazyIdle, atOnce: registry.LazyEager}[class]
		if got := runtime.LazyClassOf("<i " + strings.Trim(m, "[]") + ">"); got != want {
			t.Errorf("%s is classified %q but LazyClassOf = %q, want %q", m, class, got, want)
		}
	}
	for m := range lazyStart {
		if !markers[m] {
			t.Errorf("lazyStart names %s, which no kernel marker or behaviour does", m)
		}
	}
}
