package runtime

// The host transport slot (core-ui ARCHITECTURE.md "Host transport"): a
// native host whose WebView cannot carry what fetch sends installs a
// fetch-compatible window.__gofastr_transport, and every runtime request
// goes through it. The kernel reads the slot at call time, so a host may
// install it from a rail script that runs after the runtime booted.

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestHostTransportCarriesRequests: a transport installed after boot
// carries the client navigation and the RPC form submission (the server
// sees the header only the transport adds), and the page keeps its
// window state across the navigation.
func TestHostTransportCarriesRequests(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu   sync.Mutex
		seen []string
	)
	record := func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, fmt.Sprintf("%s %s via=%s", r.Method, r.URL.Path, r.Header.Get("X-Via-Transport")))
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	mux.HandleFunc("/rpc/save", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			record(r)
		}
		body := `<h1 id="screen-a">A</h1><a id="next" href="/b">Next</a>`
		if r.URL.Path == "/b" {
			body = `<h1 id="screen-b">B</h1>
<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><input name="title" value="x"><button type="submit">Save</button></form>`
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>T</title><script type="application/json" id="gofastr-routes">[{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}]</script></head><body><div data-cui-layout="site" data-cui-layout-key="l:site"><main id="main-content" data-cui-layout-slot="l:site">`+body+`</main></div>
<script src="/__gofastr/runtime.js"></script>
<script>
window.__gofastr_transport = (input, init) => {
  const req = new Request(input, init);
  req.headers.set('X-Via-Transport', '1');
  return fetch(req);
};
</script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	var ok bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Evaluate[chromedp.Void](`window.stamp = 'kept'; window.__results = [];
document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));`),
		chromedp.Click(chromedp.ID(`next`)),
		chromedp.WaitVisible(chromedp.ID(`screen-b`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('f').requestSubmit()`),
		chromedp.Poll[chromedp.Void](`window.__results.length === 1`),
		chromedptest.EvalInto(`window.stamp === 'kept' && window.__results[0] === true && window.__gofastr.fetch !== undefined`, &ok),
	); err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Error("the navigation reloaded the document, or the form did not report ok")
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"GET /b via=1", "POST /rpc/save via=1"}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Errorf("requests the server saw:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

// globalFetch matches a use of the global fetch: a call, the bare
// name handed on as a value (assigned at the end of a line, an
// argument, an object or array value, either arm of a ternary), or a
// member or bracket read off window/globalThis/self. _fetch, NS.fetch,
// prefetch, an object key named fetch and the word inside a string do
// not match.
var globalFetch = regexp.MustCompile(`(^|[^\w.$'"` + "`" + `])fetch\s*([(;,)}\]]|$)|\?\s*fetch\b|\b(window|globalThis|self)\s*(\?\.|\.)\s*fetch\b|\b(window|globalThis|self)\s*(\?\.)?\s*\[\s*["'` + "`" + `]fetch["'` + "`" + `]\s*\]`)

// The guard's pattern, case by case: every shape that reaches the
// global fetch matches, and the spellings that do not reach it stay quiet.
func TestGlobalFetchPattern(t *testing.T) {
	chromedptest.Parallel(t)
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

// fetchExempt holds the JavaScript that runs where no host transport
// exists or that is built from checked sources: boot-embed.js runs in a
// third-party frame and carries embed grants of its own, and the two of
// internal/wasmhost are the service worker and the Worker that answer a
// WebAssembly build's requests, where there is no page.
var fetchExempt = map[string]bool{
	"core-ui/runtime/frag/boot-embed.js": true,
	"internal/wasmhost/js/browser.js":    true,
	"internal/wasmhost/js/cloudflare.js": true,
}

// TestJSFetchesThroughHost: every request page JavaScript makes goes
// through the host transport, so a shipped script using the global
// fetch is a request a native host never sees. The walk covers every
// JavaScript file in the repo (runtime fragments and modules, headless
// behaviours, battery scripts) except tooling trees. The fallbacks to
// the global fetch are the kernel's _fetch and each battery script's
// hostFetch helper.
//
//gofastr:test-reads *.js
func TestJSFetchesThroughHost(t *testing.T) {
	chromedptest.Parallel(t)
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	skipDir := map[string]bool{".git": true, ".claude": true, "kiln": true, "examples": true, "internal/testapps": true, "testdata": true,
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
