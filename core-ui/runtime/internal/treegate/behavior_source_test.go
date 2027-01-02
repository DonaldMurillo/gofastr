package treegate

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/check"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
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
