//gofastr:test-reads framework/docs/content/runtime-contract.md
//gofastr:test-reads /README.md
//gofastr:test-reads framework/docs/content/
//gofastr:test-reads /framework/headless/
//gofastr:test-reads /framework/docs/content/runtime-contract.md
package runtime

import (
	"fmt"
	"github.com/DonaldMurillo/gofastr/core-ui/check"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"
)

// The bespoke-behaviour modules are retired: ConditionalField, FileUpload and FileDropzone render their behaviour.
var retiredModuleNames = []string{
	"conditionalfield", "fileupload", "dropzone",
	"numberinput", "slider", "rangeslider", "taginput", "formrepeater",
	"animatedcounter", "backtotop", "banner", "copy", "networkretrybanner",
	"themeswitch", "toasts",
	"scrollspy", "toc", "disclosure", "menu", "shortcut", "combobox", "tabs", "carousel", "panehost", "sidebar", "infinitescroll",
	"tree", "multiselect", "sortablelist",
}

func TestBespokeBehaviourModulesAreRetired(t *testing.T) {
	checkRetiredNotServed(t)
	checkRetiredNotInBootOrPreload(t)
	for _, gone := range []string{"optimisticaction", "toggleaction"} {
		if _, ok := registry.LookupBehavior(gone); ok {
			t.Errorf("the registered behaviour %q is still live — the headless action module owns the button; delete the adapter's registration with its source", gone)
		}
	}
	for _, moved := range []string{"searchinput", "filedropzone"} {
		if _, ok := embeddedModule(moved); ok {
			t.Errorf("%s is embedded in the kernel again — framework/ui registers it beside the component it drives; the kernel names no kit class", moved)
		}
	}
}

func checkRetiredNotServed(t *testing.T) {
	t.Helper()
	listed := make(map[string]bool)
	for _, name := range ModuleNames() {
		listed[name] = true
	}
	for _, name := range retiredModuleNames {
		if _, ok := Module(name); ok {
			t.Errorf("a module named %s is still served — the headless module owns this behaviour; two modules binding one control is the double-arm the retirement exists to prevent", name)
		}
		if listed[name] {
			t.Errorf("%s is listed in the module manifest", name)
		}
	}
}

func checkRetiredNotInBootOrPreload(t *testing.T) {
	t.Helper()
	boot, err := fs.ReadFile(fragFS, "frag/boot.js")
	if err != nil {
		t.Fatalf("read boot fragment: %v", err)
	}
	retired := make(map[string]bool, len(retiredModuleNames))
	for _, name := range retiredModuleNames {
		retired[name] = true
		if strings.Contains(string(boot), "'"+name+"'") {
			t.Errorf("frag/boot.js still demand-loads %s", name)
		}
	}
	for _, m := range demandLoadMarkers {
		if retired[m.Module] {
			t.Fatalf("preload still maps %q to a retired module", m.Marker)
		}
	}
}

// The color-scheme bootstrap is the one script that blocks first paint, so it ships minified like every runtime.
func TestColorSchemeJSShipsMinified(t *testing.T) {
	if !minify.Enabled() {
		t.Skip("minification disabled by the environment")
	}
	raw, err := os.ReadFile("colorscheme.js")
	if err != nil {
		t.Fatal(err)
	}
	js, err := ColorSchemeJS()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(js, "// GoFastr color-scheme") {
		t.Error("served bootstrap still carries its source comments")
	}
	if len(js) >= len(raw)*2/3 {
		t.Errorf("served bootstrap is %d bytes of %d source bytes; want it minified", len(js), len(raw))
	}
	if !strings.Contains(js, "gofastr.colorScheme") {
		t.Error("minified bootstrap lost its storage key")
	}
}

// TestRuntimeModule_Desktop pins the desktop bridge module's shape: the transport contract with battery/desktop.
func TestRuntimeModule_Desktop(t *testing.T) {
	src, ok := Module("desktop")
	if !ok {
		t.Fatal("desktop module not embedded")
	}
	for _, want := range []string{
		"__gofastr_desktop",        // host-injected availability flag
		"/__gofastr/desktop/call/", // the single chokepoint
		"X-CSRF-Token",             // forwarded when the app ships a csrf meta
		"_dispatch",                // native event entry point
		"loadedModules",            // self-registers as loaded
		"NS.desktop",               // namespace the generated bridge.js extends
		"manifest",                 // null until the generated bridge sets it
		"startDrag",                // window-drag entry point (window namespace)
		"data-cui-window-drag",     // the drag-handle attribute the module wires
		"messageHandlers",          // the drag rides the WebView message channel
		"chrome.webview",           // WebView2's native message channel
	} {
		if !strings.Contains(src, want) {
			t.Errorf("desktop module missing %q", want)
		}
	}
	// Names are shape-gated before they can touch a URL (the regex is
	// hoisted into a const; the minifier keeps NAME.test).
	if !strings.Contains(src, "NAME.test(cap)") || !strings.Contains(src, "NAME.test(method)") {
		t.Error("desktop module must validate cap/method names against the anchored identifier class before building the URL")
	}
	// The module must never log payloads; the only console call names
	// the event, not the payload.
	if strings.Contains(src, "console.error('desktop listener failed', payload") {
		t.Error("desktop module logs payloads in listener failures — name only")
	}
	// Per-module raw-size ceiling, same shape as the modules above.
	if size := ModuleSize("desktop"); size > 5000 {
		t.Errorf("desktop module is %d bytes — budget is 5000", size)
	}
	// Structural syntax check (the repo has no JS parser; the ws/menu modules get the same class of structural pin):.
	trimmed := strings.TrimSpace(src)
	if !strings.HasPrefix(trimmed, "(()=>{'use strict'") && !strings.HasPrefix(trimmed, "(() => {") {
		t.Errorf("desktop module should be an arrow IIFE, got %q", truncate(trimmed, 40))
	}
	if !strings.HasSuffix(trimmed, "})();") {
		t.Error("desktop module should end with })();")
	}
	for _, pair := range [][2]string{{"{", "}"}, {"(", ")"}, {"[", "]"}} {
		if strings.Count(src, pair[0]) != strings.Count(src, pair[1]) {
			t.Errorf("desktop module unbalanced %q: %d open vs %d close", pair[0], strings.Count(src, pair[0]), strings.Count(src, pair[1]))
		}
	}
}

// TestRuntimeModule_DesktopWindowID pins the cross-window additions: windowID is exposed on the namespace, and every.
func TestRuntimeModule_DesktopWindowID(t *testing.T) {
	src, ok := Module("desktop")
	if !ok {
		t.Fatal("desktop module not embedded")
	}
	for _, want := range []string{
		"windowID",                 // exposed on the namespace
		"X-Gofastr-Window",         // sent on every call
		"__gofastr_desktop.window", // read from the host marker
	} {
		if !strings.Contains(src, want) {
			t.Errorf("desktop module missing %q", want)
		}
	}
	// The header rides the one shared headers builder (csrf), not a second fetch site: one transport, one place the claim attaches.
	if !strings.Contains(src, "headers['X-Gofastr-Window']=windowID()") &&
		!strings.Contains(src, "headers['X-Gofastr-Window'] = windowID()") {
		t.Error("the window header must be set inside csrf(headers), the one shared headers builder")
	}
	// A marker with no window field falls back to "main".
	if !strings.Contains(src, "||'main'") && !strings.Contains(src, "|| 'main'") {
		t.Error("windowID must fall back to 'main' when the marker carries no window field")
	}
}

// TestRuntimeModule_DesktopSetPath pins the navigation report: the module listens for the router's gofastr:navigate.
func TestRuntimeModule_DesktopSetPath(t *testing.T) {
	src, ok := Module("desktop")
	if !ok {
		t.Fatal("desktop module not embedded")
	}
	for _, want := range []string{
		"gofastr:navigate",  // the router's post-swap event
		"setPath",           // the bridge method the report rides
		"location.pathname", // the at-load report of the entry path
		"e.detail",          // the event's path wins over location
		".path",             // (detail.path, minifier-safe spelling)
	} {
		if !strings.Contains(src, want) {
			t.Errorf("desktop module missing %q", want)
		}
	}
	// The report is fire-and-forget: a rejected setPath (remembering
	// off, an app that never Runs) must not surface as an error.
	if !strings.Contains(src, ".catch(()=>{})") && !strings.Contains(src, ".catch(() => {})") {
		t.Error("setPath report must swallow its rejection")
	}
	// A path not starting with "/" is never sent (the server would
	// refuse it anyway; the client check keeps broken pages quiet).
	if !strings.Contains(src, "charAt(0)==='/'") && !strings.Contains(src, "charAt(0) === '/'") {
		t.Error("setPath report must check the leading slash before sending")
	}
}

// TestRuntimeModule_DesktopChromeClasses pins the phase 13 chrome contract: the boot marker's Reduce Transparency.
func TestRuntimeModule_DesktopChromeClasses(t *testing.T) {
	src, ok := Module("desktop")
	if !ok {
		t.Fatal("desktop module not embedded")
	}
	for _, want := range []string{
		"desktop-reduce-transparency", // the flattened-glass class
		"desktop-inactive",            // the inactive-window class
		"reduce_transparency",         // the change event
		"window_focus",                // key events
		"window_blur",
		"reduceTransparency", // the boot marker field
		"documentElement",    // the classes land on <html>
	} {
		if !strings.Contains(src, want) {
			t.Errorf("desktop module missing %q", want)
		}
	}
	// The id check gates the focus classes: a blur naming another window must not dim this page.
	if !strings.Contains(src, "p.id===windowID()") && !strings.Contains(src, "p.id === windowID()") {
		t.Error("window_focus/window_blur classes must be gated on the event's id matching this window")
	}
	// The boot-time read happens once, before any event can arrive.
	if !strings.Contains(src, "__gofastr_desktop.reduceTransparency") {
		t.Error("the module must read the marker's reduceTransparency at load for the first paint")
	}
}

// docManifest extracts the frozen DOC_MANIFEST arrays from runtime.js source.
func docManifest(t *testing.T) map[string][]string {
	t.Helper()
	raw := composedRuntime(t)
	out := map[string][]string{}
	for _, key := range []string{"htmlAttrs", "bodyClasses", "singletons"} {
		// Matches the manifest source form: htmlAttrs: Object.freeze('a b c'.split(' ')),
		re := regexp.MustCompile(key + `:\s*Object\.freeze\('([^']*)'\.split`)
		m := re.FindStringSubmatch(string(raw))
		if m == nil {
			t.Fatalf("doc MANIFEST.%s not found in runtime.js — the doc module's frozen manifest is a contract (framework/docs/content/runtime-contract.md, Global document state)", key)
		}
		out[key] = strings.Fields(m[1])
		sort.Strings(out[key])
	}
	return out
}

// architectureDocTable parses the "Global document state" table in framework/docs/content/runtime-contract.md and.

func architectureDocTable(t *testing.T) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "framework", "docs", "content", "runtime-contract.md"))
	if err != nil {
		t.Fatalf("read runtime-contract.md: %v", err)
	}
	sections := strings.Split(string(raw), "### Global document state")
	if len(sections) < 2 {
		t.Fatal(`framework/docs/content/runtime-contract.md has no "Global document state" section — it must document the runtime DOC_MANIFEST`)
	}
	// Stop at the next heading so unrelated tables aren't swept in.
	body := sections[1]
	if i := strings.Index(body, "\n#"); i >= 0 {
		body = body[:i]
	}
	kindKey := map[string]string{
		"attr":      "htmlAttrs",
		"class":     "bodyClasses",
		"singleton": "singletons",
	}
	row := regexp.MustCompile("(?m)^\\|\\s*`<(?:html|body)>`\\s+(attr|class|singleton)\\s*\\|\\s*`([^`]+)`")
	out := map[string][]string{}
	for _, m := range row.FindAllStringSubmatch(body, -1) {
		key := kindKey[m[1]]
		out[key] = append(out[key], m[2])
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

// TestDocManifestMatchesArchitectureTable enforces hard rule 5 for global document state: the frozen DOC_MANIFEST in.
func TestDocManifestMatchesArchitectureTable(t *testing.T) {
	js := docManifest(t)
	md := architectureDocTable(t)
	for _, key := range []string{"htmlAttrs", "bodyClasses", "singletons"} {
		if got, want := strings.Join(md[key], ", "), strings.Join(js[key], ", "); got != want {
			t.Errorf("%s drift between runtime.js DOC_MANIFEST and the runtime-contract.md Global-document-state table:\n  runtime.js:          %s\n  runtime-contract.md: %s",
				key, want, got)
		}
	}
}

// TestFormDispatcher_SingleSourceOfTruth pins the single-listener contract.
func TestFormDispatcher_SingleSourceOfTruth(t *testing.T) {
	runtimeJS, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	widgetsJS, ok := Module("widgets")
	if !ok {
		t.Fatal("widgets module not embedded")
	}
	rpcJS, ok := Module("rpc")
	if !ok {
		t.Fatal("rpc module not embedded")
	}

	if !strings.Contains(runtimeJS, "data-cui-rpc") {
		t.Error("runtime.js missing data-cui-rpc form-submit branch")
	}
	if strings.Count(runtimeJS, `document.addEventListener('submit'`) != 1 {
		t.Error("runtime.js must install exactly one document-level submit bridge")
	}
	if !strings.Contains(rpcJS, "redirect:'follow'") &&
		!strings.Contains(rpcJS, "redirect: 'follow'") {
		t.Error("rpc module missing Location-follow path")
	}

	if strings.Contains(rpcJS, `document.addEventListener('submit'`) {
		t.Error("rpc module installs a document-level submit listener")
	}

	// widgets.js must NOT install a second document-scope submit handler.
	docSubmit := strings.Count(widgetsJS, `document.addEventListener('submit'`)
	if docSubmit != 0 {
		t.Errorf("widgets.js still installs %d document-level submit handler(s) — should be 0 (delegated to runtime.js)", docSubmit)
	}
}

// TestRuntimeJSIsCleanText guards against control-byte corruption in the embedded runtime sources (colorscheme.js.
func TestRuntimeJSIsCleanText(t *testing.T) {
	for _, name := range []string{"colorscheme.js"} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !utf8.Valid(raw) {
			t.Errorf("%s is not valid UTF-8", name)
		}
		for i, b := range raw {
			if b == '\t' || b == '\n' || b == '\r' {
				continue
			}
			if b < 0x20 || b == 0x7f {
				t.Errorf("%s: control byte 0x%02x at offset %d", name, b, i)
			}
		}
	}
}

// TestModuleSourcesAreCleanText extends the same guarantee to every fragment under frag/ (what the composed bundle.
func TestModuleSourcesAreCleanText(t *testing.T) {
	for _, dir := range []string{"frag", "src"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s dir: %v", dir, err)
		}
		for _, e := range entries {
			if !e.IsDir() {
				checkCleanTextFile(t, dir+"/"+e.Name())
			}
		}
	}
}

func checkCleanTextFile(t *testing.T, name string) {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if !utf8.Valid(raw) {
		t.Errorf("%s is not valid UTF-8", name)
	}
	for i, b := range raw {
		if b != '\t' && b != '\n' && b != '\r' && (b < 0x20 || b == 0x7f) {
			t.Errorf("%s: control byte 0x%02x at offset %d", name, b, i)
		}
	}
}

// The kernel names no kit class and no data-fui-* attribute: its vocabulary is data-cui-*/cui-*, and the hooks it.
func TestKernelNamesNoKitVocabulary(t *testing.T) {
	js, err := check.LintLayerPrefixJS(".")
	if err != nil {
		t.Fatal(err)
	}
	if js.HasErrors() {
		t.Errorf("the runtime names the kit's vocabulary:\n%s", strings.TrimSpace(js.Error()))
	}

	vdir := t.TempDir()
	if err := os.WriteFile(filepath.Join(vdir, "vacuity.js"),
		[]byte("(function(){ const p = document.createElement('p'); p.className = 'fui-field__error'; })();\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	vres, err := check.LintLayerPrefixJS(vdir)
	if err != nil {
		t.Fatal(err)
	}
	if !vres.HasErrors() {
		t.Error("VACUITY: LintLayerPrefixJS no longer fires on the v0.86 formerrors spelling")
	}
}

// TestSignalModulesTearDownOnNavigate guards against the signal-listener leak in the animate + computed runtime modules.
func TestSignalModulesTearDownOnNavigate(t *testing.T) {
	for _, name := range []string{"animate", "computed"} {
		raw, err := os.ReadFile("src/" + name + ".js")
		if err != nil {
			t.Fatalf("read src/%s.js: %v", name, err)
		}
		src := string(raw)

		if !strings.Contains(src, "gofastr:navigate") {
			t.Errorf("src/%s.js: no gofastr:navigate handler — per-page signal "+
				"listeners leak across SPA swaps", name)
		}
		// The teardown must actually remove listeners from a signal slot, not merely re-scan.
		if !strings.Contains(src, ".listeners.splice(") {
			t.Errorf("src/%s.js: does not splice stale closures out of "+
				"G._signals[...].listeners — the leak is not torn down", name)
		}
		// And it must only remove DETACHED elements (isConnected gate), otherwise
		// it would tear down still-live subscriptions.
		if !strings.Contains(src, "isConnected") {
			t.Errorf("src/%s.js: teardown lacks an isConnected gate — it must only "+
				"reclaim detached elements", name)
		}
	}
}

// TestKernelMarkupMatchesGo: the generation the kernel sends in X-Gofastr-Markup is the one hosts compare against.
func TestKernelMarkupMatchesGo(t *testing.T) {
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	flat := strings.ReplaceAll(js, " ", "")
	if want := "_markup:'" + MarkupVersion + "'"; !strings.Contains(flat, want) {
		t.Fatalf("runtime.js does not declare %s: frag/kernel.js and MarkupVersion disagree", want)
	}
	if want := "'X-Gofastr-Markup':'" + MarkupVersion + "'"; !strings.Contains(flat, want) {
		t.Fatalf("runtime.js does not send %s: frag/nav.js and MarkupVersion disagree", want)
	}
}

// TestMinifiedBundle runs the minifier's corpus and security checks on the composed full bundle, which only this.
func TestMinifiedBundle(t *testing.T) {
	src := composedRuntime(t)
	out := minify.Minify(src)
	if out == "" || len(out) >= len(src) {
		t.Fatalf("minify did not shrink the bundle (in=%d out=%d)", len(src), len(out))
	}
	if again := minify.Minify(out); again != out {
		t.Errorf("minify is not idempotent on the bundle (len1=%d len2=%d)", len(out), len(again))
	}
	for _, want := range []string{"data-cui-os", "__gofastr", "_isUnsafeSignalUrl", "'javascript:'", "'vbscript:'", "'data:'"} {
		if !strings.Contains(out, want) {
			t.Errorf("SECURITY: minified bundle lost %q", want)
		}
	}
	if in, got := strings.Count(strings.ToLower(src), "</script>"), strings.Count(strings.ToLower(out), "</script>"); got > in {
		t.Errorf("SECURITY: [script-closer] minify introduced </script> (in=%d out=%d)", in, got)
	}
}

// composedRuntime is the full composition RuntimeJS minifies, unminified:
// the source the gate tests read.
func composedRuntime(t testing.TB) string {
	t.Helper()
	src, err := composeFull()
	if err != nil {
		t.Fatalf("composeFull: %v", err)
	}
	return src
}

// TestComputeMarkerMatchesRuntimeJS: the composed bundle's demand-load
// scanner names the compute module and its data-cui-compute marker.
func TestComputeMarkerMatchesRuntimeJS(t *testing.T) {
	src := composedRuntime(t)
	if !strings.Contains(src, `{ name: 'compute',`) ||
		!strings.Contains(src, `selector: '[data-cui-compute]'`) {
		t.Fatal("runtime scanner missing data-cui-compute marker")
	}
}

// The passwordinput module is retired: ui.PasswordInput renders through headless.Password and the headless behaviour.
func TestPasswordInputModuleIsRetired(t *testing.T) {
	if _, ok := Module("passwordinput"); ok {
		t.Fatal("a module named passwordinput is still served — the headless module's reveal owns this behaviour; two modules binding one control is the double-arm the retirement exists to prevent")
	}
	for _, name := range ModuleNames() {
		if name == "passwordinput" {
			t.Fatal("passwordinput is listed in the module manifest")
		}
	}
	// The kernel's marker table (frag/boot.js) and the preload map
	// must not point at it either: a stale row demand-loads a 404.
	boot, err := fs.ReadFile(fragFS, "frag/boot.js")
	if err != nil {
		t.Fatalf("read boot fragment: %v", err)
	}
	if strings.Contains(string(boot), "passwordinput") {
		t.Fatal("frag/boot.js still demand-loads passwordinput")
	}
	for _, m := range demandLoadMarkers {
		if m.Module == "passwordinput" {
			t.Fatalf("preload still maps %q to the retired module", m.Marker)
		}
	}
}

var publishedCoreSize = regexp.MustCompile(`~(\d+) KB gzip`)

// Every page that quotes the core runtime's size quotes the size this tree builds, to the nearest KiB.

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

var ownRaiseStep = regexp.MustCompile(`catch\s*\(\w*\)\s*\{[^}]*removeAttribute\(\s*'popover'\s*\)`)

// TestRaiseIsTheOneManualPopoverStep keeps the kernel's _raise the only show-as-manual-popover-or-drop-the-attribute.
func TestRaiseIsTheOneManualPopoverStep(t *testing.T) {
	callers := map[string]bool{
		filepath.Join("src", "popover.js"):                                  true,
		filepath.Join("..", "..", "framework", "headless", "feedback.js"):   true,
		filepath.Join("..", "..", "framework", "headless", "disclosure.js"): true,
	}
	kernel := filepath.Join("frag", "kernel.js")
	for _, dir := range []string{"frag", "src", filepath.Join("..", "..", "framework", "headless")} {
		matches, err := filepath.Glob(filepath.Join(dir, "*.js"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range matches {
			checkRaiseSource(t, f, kernel, callers)
		}
	}
	for f := range callers {
		t.Errorf("%s was not read", f)
	}
}

func checkRaiseSource(t *testing.T, f, kernel string, callers map[string]bool) {
	t.Helper()
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	switch {
	case f == kernel:
		if !strings.Contains(src, "_raise(el) {") || !ownRaiseStep.MatchString(src) {
			t.Errorf("%s no longer defines _raise with its refusal drop", f)
		}
	case ownRaiseStep.MatchString(src):
		t.Errorf("%s raises a manual popover with its own refusal drop; call NS._raise", f)
	}
	if callers[f] {
		delete(callers, f)
		if !strings.Contains(src, "NS._raise(") {
			t.Errorf("%s no longer calls NS._raise", f)
		}
	}
}

func TestRegisterStringsRefusesAZeroPhrase(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("RegisterStrings took a zero Phrase")
		}
	}()
	RegisterStrings(i18n.Phrase{})
}

// The kernel's policy name is the one the default CSP allows.
func TestRuntimePolicyIsTheOneTheCSPAllows(t *testing.T) {
	want := "createPolicy('" + middleware.TrustedTypesPolicy + "'"
	core, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	embed, err := EmbedJS()
	if err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{"runtime.js": core, "embed runtime": embed} {
		if strings.Count(src, "createPolicy(") != 1 || !strings.Contains(src, want) {
			t.Errorf("%s does not create exactly one Trusted Types policy, %s", name, want)
		}
	}
}

func TestHelperDocsMatchRuntime(t *testing.T) {
	const path = "../../framework/docs/content/runtime-contract.md"
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(body), "\n")
	for _, check := range []struct {
		attribute string
		want      []string
	}{
		{"data-cui-charcount-source", []string{`data-cui-charcount-source="<selector>"`, "CSS selector"}},
		{"data-cui-fill-input", []string{`data-cui-fill-text="<text>"`, "literal", "text content"}},
		{"data-cui-disable-when-invalid", []string{"On a submit button or image input", "On a form"}},
		{"data-cui-tick-elapsed", []string{"200 ms", "tenths", "milliseconds"}},
	} {
		row := findAttrDocRow(lines, check.attribute)
		for _, want := range check.want {
			if !strings.Contains(row, want) {
				t.Errorf("%s: %s row must include %q", path, check.attribute, want)
			}
		}
	}
}

func findAttrDocRow(lines []string, attribute string) string {
	prefix := "| `" + attribute
	for _, line := range lines {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}
