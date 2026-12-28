package uihost

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/lazyre"
)

// CustomCSS returns the extra CSS string injected into every page.
func (ds *UIHost) CustomCSS() string { return ds.customCSS }

// AppCSS returns the app stylesheet under the app theme, the body
// /__gofastr/app.css serves and static export writes.
func (ds *UIHost) AppCSS() string { return ds.AppCSSFor(ds.activeTheme()) }

// AppCSSFor returns the app stylesheet under t without touching App.Theme.
// The caller content-addresses the result.
func (ds *UIHost) AppCSSFor(t style.Theme) string {
	out := t.CSSCustomProperties() + "\n" + registry.CSSLayerOrder + "\n" + frameworkResetCSS + "\n@layer gofastr-kit {\n" + ds.frameworkCSS()
	if ds.hasInterceptingRoute() {
		out += app.InterceptOverlayCSS() + "\n"
	}
	out += "}\n"
	if overrides := style.AllThemeOverridesCSS(); overrides != "" {
		out += overrides + "\n"
	}
	out += ds.customCSS
	contrib := style.NewStyleSheet(t)
	style.Apply(contrib)
	if css := contrib.CSS(); css != "" {
		out += "\n" + css
	}
	if strings.Contains(out, "--size-widget-bottom") && bottomBarSet.MatchString(out) {
		out += "\nhtml { scroll-padding-block-end: var(--size-widget-bottom); }\n" +
			":where(.cui-nav-toast) { inset-block-end: calc(var(--size-widget-bottom) + var(--fui-safe-block-end)); }\n"
	}
	return out
}

// bottomBarSet finds an app with a fixed bottom bar: only its pages carry the rules that keep focus above it.
var bottomBarSet = lazyre.Pattern{Expr: `@property\s+--size-widget-bottom\b|--size-widget-bottom\s*:`}

func (ds *UIHost) frameworkCSS() string {
	if ds.pageLoading != nil {
		return frameworkBuiltinCSS + frameworkPageLoadingCSS + frameworkDimCSS
	}
	return frameworkBuiltinCSS + frameworkProgressStripCSS + frameworkDimCSS
}

const frameworkResetCSS = `@layer gofastr-reset {
*, *::before, *::after { box-sizing: border-box; }
[hidden]:not([hidden="until-found" i]) { display: none !important; }
}`

const frameworkBuiltinCSS = `
html {
  --fui-safe-inline-start: env(safe-area-inset-left, 0px);
  --fui-safe-inline-end: env(safe-area-inset-right, 0px);
  --fui-safe-block-start: env(safe-area-inset-top, 0px);
  --fui-safe-block-end: env(safe-area-inset-bottom, 0px);
  background-color: var(--color-background, #fff);
}
html:dir(rtl) { --fui-safe-inline-start: env(safe-area-inset-right, 0px); --fui-safe-inline-end: env(safe-area-inset-left, 0px); }
body {
  margin: 0;
  padding-inline: var(--fui-safe-inline-start) var(--fui-safe-inline-end);
  padding-block: var(--fui-safe-block-start) var(--fui-safe-block-end);
  min-block-size: 100vh; min-block-size: 100dvh;
  background-color: var(--color-background, #fff); color: var(--color-text, #09090B);
  font-family: var(--font-body, sans-serif); line-height: var(--leading-normal, 1.5);
  -webkit-text-size-adjust: 100%; -webkit-font-smoothing: antialiased;
}
body:has([data-cui-comp="ui-step-rail"]) { container: gofastr-page / inline-size; }
h1, h2, h3, h4 { font-family: var(--font-heading, var(--font-body, inherit)); }
:where(kbd:not(:has(kbd))) {
  font-family: var(--font-mono, monospace); font-size: 0.85em; font-weight: var(--font-weight-semibold, 600);
  padding: 0.05em var(--spacing-sm, 4px);
  border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7); border-bottom-width: var(--stroke-thick, 2px);
  border-radius: var(--radii-sm, 6px); background: var(--color-surface-soft, #F4F4F5); color: var(--color-text, #09090B);
  white-space: nowrap;
}
:root { accent-color: var(--color-primary, #18181B); }
::selection { background-color: color-mix(in oklab, var(--color-primary, #18181B) 22%, transparent); }
[data-cui-comp="ui-data-table"] td, [data-cui-comp="ui-stat-card"], [data-cui-comp="ui-bar-chart"],
[data-cui-comp="ui-detail-list"] .fui-detail-list__value, .ui-money, td[data-align="end"] {
  font-variant-numeric: tabular-nums; font-feature-settings: "tnum" 1, "lnum" 1;
}
#main-content:focus:not(:focus-visible), main[tabindex="-1"]:focus:not(:focus-visible),
article[tabindex="-1"]:focus:not(:focus-visible), .layout-content[tabindex="-1"]:focus:not(:focus-visible) { outline: none; }
:where([popover="manual"])::backdrop { display: none; }
.cui-visually-hidden, .fui-visually-hidden { position: absolute !important; width: 1px; height: 1px; padding: 0; margin: -1px; overflow: clip; clip-path: inset(50%); white-space: nowrap; border: 0; }
.skip-link { position: absolute !important; width: 1px; height: 1px; padding: 0; margin: -1px; overflow: clip; clip-path: inset(50%); white-space: nowrap; border: 0; }
.skip-link:focus {
  position: fixed !important;
  inset-block-start: calc(var(--spacing-md, 8px) + var(--fui-safe-block-start));
  inset-inline-start: calc(var(--spacing-md, 8px) + var(--fui-safe-inline-start));
  width: auto; height: auto; padding: var(--spacing-md, 8px) var(--spacing-lg, 16px); margin: 0;
  overflow: visible; clip-path: none; white-space: normal; z-index: calc(var(--z-toast, 500) + 1);
  background: var(--color-text, #09090B); color: var(--color-background, #FFFFFF);
  border-radius: var(--radii-sm, 6px); font: var(--text-sm, 0.875rem) var(--font-body, sans-serif); text-decoration: none;
}
.cui-nav-toast {
  position: fixed;
  inset-inline-end: calc(var(--spacing-lg, 16px) + var(--fui-safe-inline-end));
  inset-block-end: calc(var(--spacing-lg, 16px) + var(--fui-safe-block-end));
  z-index: var(--z-toast, 500); max-width: calc(100vi - var(--spacing-2xl, 32px));
  padding: calc(var(--spacing-sm, 4px) * 3) var(--spacing-lg, 16px);
  background: var(--color-code-surface, #18181B); color: var(--color-code-text, #E4E4E7);
  border-radius: var(--radii-md, 8px); font: var(--text-sm, 0.875rem) var(--font-body, sans-serif);
  box-shadow: var(--shadow-lg); opacity: 0; transform: translateY(8px);
  transition: opacity var(--duration-fast, 150ms), transform var(--duration-fast, 150ms); pointer-events: none;
}
.cui-nav-toast.is-visible { opacity: 1; transform: translateY(0); }
@media (prefers-reduced-motion: no-preference) {
  .cui-flash { animation: cui-flash var(--duration-slow, 400ms) var(--easing-ease-out, ease-out); }
}
@keyframes cui-flash { from { background-color: color-mix(in oklab, var(--color-primary, #18181B) 25%, transparent); } }
html[aria-busy="true"] { cursor: progress; }
`

const frameworkProgressStripCSS = `html[aria-busy="true"]::after {
  content: ''; position: fixed; inset: 0 0 auto 0; height: var(--ui-nav-progress-height, 2px);
  background: linear-gradient(90deg, transparent, currentColor 50%, transparent);
  animation: fui-nav-progress 1s linear infinite; z-index: calc(var(--z-toast, 500) + 1);
  pointer-events: none; color: var(--color-primary, #18181B);
}
html[aria-busy="true"]:dir(rtl)::after { animation-direction: reverse; }
@keyframes fui-nav-progress { 0% { transform: translateX(-100%); } 100% { transform: translateX(100%); } }`

const frameworkPageLoadingCSS = `[data-fui-page-loading] { visibility: hidden; opacity: 0; transition: opacity var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), visibility var(--duration-fast, 150ms); pointer-events: none; }
html[aria-busy="true"] [data-fui-page-loading] { visibility: visible; opacity: 1; pointer-events: auto; }`

const frameworkDimCSS = `
[data-cui-outlet], [data-cui-area], [data-cui-layout-slot] { transition: opacity var(--duration-fast, 150ms) var(--easing-ease-in-out, ease); }
[data-cui-outlet][aria-busy="true"], [data-cui-area][aria-busy="true"], [data-cui-layout-slot][aria-busy="true"] { opacity: var(--opacity-muted, 0.6); transition-delay: var(--duration-fast, 150ms); }
[data-cui-outlet][data-cui-loadstate], [data-cui-area][data-cui-loadstate], [data-cui-layout-slot][data-cui-loadstate] { opacity: 1; transition-delay: 0s; }
[data-cui-outlet][data-cui-loadstate="shown"], [data-cui-area][data-cui-loadstate="shown"], [data-cui-layout-slot][data-cui-loadstate="shown"] { animation: fui-load-in var(--duration-fast, 150ms) var(--easing-ease-in-out, ease) both; }
[data-cui-outlet][data-cui-loadstate="exit"], [data-cui-area][data-cui-loadstate="exit"], [data-cui-layout-slot][data-cui-loadstate="exit"] { animation: fui-load-out var(--duration-fast, 150ms) var(--easing-ease-in-out, ease) both; }
@keyframes fui-load-in { from { opacity: 0; } }
@keyframes fui-load-out { to { opacity: 0; } }
`

// ActiveTheme returns App.Theme, or the default theme when it is unset.
func (ds *UIHost) ActiveTheme() style.Theme { return ds.activeTheme() }

// ComponentCSSFiles maps each registered component's sheet path
// ("/__gofastr/comp/<name>.css") to its CSS under the app theme.
func (ds *UIHost) ComponentCSSFiles() map[string]string {
	all := registry.All()
	if len(all) == 0 {
		return nil
	}
	theme := ds.activeTheme()
	out := make(map[string]string, len(all))
	for _, e := range all {
		out["/__gofastr/comp/"+e.Name+".css"] = e.ServedCSSFor(theme)
	}
	return out
}

func (ds *UIHost) handleAppCSS(w http.ResponseWriter, r *http.Request) {
	if hash := r.URL.Query().Get("t"); hash != "" {
		if t, ok := ds.themeVariant(hash); ok {
			writeText(w, "text/css; charset=utf-8", "public, max-age=31536000, immutable", minify.ServedCSS(ds.AppCSSFor(t)))
			return
		}
		body, _ := ds.appCSSCached()
		writeText(w, "text/css; charset=utf-8", "no-cache", body)
		return
	}

	body, hash := ds.appCSSCached()
	serveVersionedText(w, r, "text/css; charset=utf-8", body, hash, false)
}

func (ds *UIHost) appCSSCached() (body, hash string) {
	ds.appCSSOnce.Do(func() {
		ds.appCSSContribN = style.ContributedCount()
		ds.appCSSLayoutsSeen.Store(ds.App.LayoutsVersion())
		ds.warnSheetlessTransitions()
		ds.appCSSBody = minify.ServedCSS(ds.AppCSS())
		ds.appCSSHash = style.CSSFingerprint(ds.appCSSBody)
	})
	if style.ContributedCount() != ds.appCSSContribN {
		ds.appCSSFrozenWarn.Do(func() {
			slog.Warn("uihost: style.Contribute called after the first page render: app.css is frozen per process; contribute at package init, before Mount")
		})
	}
	if gen := ds.App.LayoutsVersion(); gen != ds.appCSSLayoutsSeen.Load() {
		ds.appCSSLayoutsSeen.Store(gen)
		ds.warnSheetlessTransitions()
	}
	return ds.appCSSBody, ds.appCSSHash
}

// warnSheetlessTransitions names, once each, the layouts whose
// transition sheet the host's catalog does not list: they arrived after
// the first page render built it, so client navigations into them run
// without their transitions.
func (ds *UIHost) warnSheetlessTransitions() {
	listed := ds.catalogListed.Load()
	if listed == nil {
		return
	}
	ds.transitionWarnMu.Lock()
	defer ds.transitionWarnMu.Unlock()
	for _, l := range ds.App.Layouts() {
		sheet := l.TransitionSheet()
		if sheet == "" || (*listed)[sheet] || ds.transitionWarned[l] {
			continue
		}
		if ds.transitionWarned == nil {
			ds.transitionWarned = map[*app.Layout]bool{}
		}
		ds.transitionWarned[l] = true
		slog.Warn("uihost: layout registered after the first page render built the component catalog, so client navigations into it run without its transitions; register routes before Mount",
			"layout", l.Name)
	}
}

func (ds *UIHost) handleColorSchemeJS(w http.ResponseWriter, r *http.Request) {
	js, err := runtime.ColorSchemeJS()
	if err != nil {
		writeInternalErr(w, r)
		return
	}
	serveVersionedText(w, r, "application/javascript; charset=utf-8", js, colorSchemeHash(), false)
}

// colorSchemeMeta opens every page head: uihost/color-scheme-meta-is-static.
const colorSchemeMeta = `<meta name="color-scheme" content="light dark">`

var (
	colorSchemeHashOnce sync.Once
	colorSchemeHashVal  string
)

func colorSchemeHash() string {
	colorSchemeHashOnce.Do(func() {
		if js, err := runtime.ColorSchemeJS(); err == nil {
			colorSchemeHashVal = style.CSSFingerprint(js)
		}
	})
	return colorSchemeHashVal
}

func (ds *UIHost) componentCSSTagsWithTemplate(page, confirmTpl string, bundle bool, always ...string) string {
	names, held := pageSheetNamesWithTemplate(page, confirmTpl, always...)
	if len(names) == 0 && len(held) == 0 {
		return ""
	}
	theme, th := ds.activeThemeHash()
	links := ds.stylesheetLinks(names, bundle, theme, th)
	prefetch := prefetchLinks(held, setOf(names), theme, th)
	if links != "" && prefetch != "" {
		return links + "\n" + prefetch
	}
	return links + prefetch
}

func pageSheetNamesWithTemplate(page, confirmTpl string, always ...string) (names, held []string) {
	used, held := registry.ScanSplit(page)
	if confirmTpl != "" {
		tLive, tHeld := registry.ScanSplit(confirmTpl)
		used = append(used, tLive...)
		if len(tHeld) > 0 {
			seenHeld := setOf(held)
			for _, n := range tHeld {
				seenHeld[n] = struct{}{}
			}
			held = make([]string, 0, len(seenHeld))
			for n := range seenHeld {
				held = append(held, n)
			}
			sort.Strings(held)
		}
	}
	seen := setOf(used)
	for _, n := range registry.EagerNames() {
		seen[n] = struct{}{}
	}
	for _, n := range always {
		seen[n] = struct{}{}
	}
	names = make([]string, 0, len(seen))
	for n := range seen {
		if entry, ok := registry.Lookup(n); ok && safeComponentName(n) {
			names = append(names, entry.Name)
		}
	}
	sort.Strings(names)
	return names, held
}

func setOf(names []string) map[string]struct{} {
	m := make(map[string]struct{}, len(names))
	for _, n := range names {
		m[n] = struct{}{}
	}
	return m
}

func prefetchLinks(held []string, linked map[string]struct{}, theme style.Theme, th string) string {
	b := borrowBuilder()
	defer returnBuilder(b)
	for _, n := range held {
		if _, ok := linked[n]; ok || !safeComponentName(n) {
			continue
		}
		e, ok := registry.Lookup(n)
		if !ok {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(b, `<link rel="prefetch" href="/__gofastr/comp/%s.css?v=%s">`, n, e.VersionForHash(theme, th))
	}
	return b.String()
}

func (ds *UIHost) stylesheetLinks(names []string, bundle bool, theme style.Theme, th string) string {
	if len(names) == 0 {
		return ""
	}
	if len(names) == 1 || !bundle {
		b := borrowBuilder()
		defer returnBuilder(b)
		for i, n := range names {
			e, ok := registry.Lookup(n)
			if !ok || !safeComponentName(n) {
				continue
			}
			if i > 0 {
				b.WriteByte('\n')
			}
			fmt.Fprintf(b, `<link rel="stylesheet" href="/__gofastr/comp/%s.css?v=%s" data-cui-style="%s" id="cui-css-%s">`,
				n, e.VersionForHash(theme, th), n, n)
		}
		return b.String()
	}
	return fmt.Sprintf(`<link rel="stylesheet" href="%s" data-cui-bundle="%s">`,
		liveSheetURL(names, theme, th), strings.Join(names, ","))
}

func liveSheetURL(names []string, theme style.Theme, th string) string {
	if len(names) == 1 {
		e, ok := registry.Lookup(names[0])
		if !ok || !safeComponentName(names[0]) {
			return ""
		}
		return "/__gofastr/comp/" + names[0] + ".css?v=" + e.VersionForHash(theme, th)
	}
	versions := make([]string, 0, len(names))
	for _, n := range names {
		if e, ok := registry.Lookup(n); ok {
			versions = append(versions, e.VersionForHash(theme, th))
		}
	}
	return "/__gofastr/comp-bundle.css?names=" + strings.Join(names, ",") + "&v=" + hashStrings(versions...)
}

func safeComponentName(n string) bool {
	if n == "" {
		return false
	}
	for _, r := range n {
		if !(r == '_' || r == ':' || r == '.' || r == '-' ||
			r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return true
}

func (ds *UIHost) handleComponentCSS(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/comp/"), ".css")
	if !isValidAssetName(name) {
		http.NotFound(w, r)
		return
	}
	e, ok := registry.Lookup(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	theme := ds.requestTheme(r)
	cc := "no-cache"
	if v := r.URL.Query().Get("v"); v != "" && v == e.VersionFor(theme) {
		cc = "public, max-age=31536000, immutable"
	}
	writeText(w, "text/css; charset=utf-8", cc, e.ServedCSSFor(theme))
}

func (ds *UIHost) handleCompBundleCSS(w http.ResponseWriter, r *http.Request) {
	namesParam := r.URL.Query().Get("names")
	if namesParam == "" {
		http.NotFound(w, r)
		return
	}
	theme := ds.requestTheme(r)
	versions, bodies, skipped, ok := collectBundleSheets(strings.Split(namesParam, ","), r.URL.Query().Get("strict") == "1", theme, style.ThemeHash(theme))
	if !ok || len(bodies) == 0 {
		http.NotFound(w, r)
		return
	}
	cc := "no-cache"
	if v := r.URL.Query().Get("v"); v != "" && v == hashStrings(versions...) && !skipped {
		cc = "public, max-age=31536000, immutable"
	}
	writeText(w, "text/css; charset=utf-8", cc, strings.Join(bodies, "\n")+"\n")
}

func collectBundleSheets(names []string, strict bool, theme style.Theme, th string) (versions, bodies []string, skipped, ok bool) {
	versions = make([]string, 0, len(names))
	bodies = make([]string, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if !isValidAssetName(n) {
			return nil, nil, false, false
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		e, found := registry.Lookup(n)
		if !found {
			if strict {
				return nil, nil, false, false
			}
			skipped = true
			continue
		}
		css := e.ServedCSSForHash(theme, th)
		if strict && cssHasRelativeRef(css) {
			return nil, nil, false, false
		}
		versions = append(versions, e.VersionForHash(theme, th))
		bodies = append(bodies, css)
	}
	return versions, bodies, skipped, true
}

func (ds *UIHost) activeTheme() style.Theme {
	if ds.App != nil && ds.App.Theme != nil {
		return *ds.App.Theme
	}
	return style.DefaultTheme()
}

func (ds *UIHost) activeThemeHash() (style.Theme, string) {
	var ptr *style.Theme
	if ds.App != nil {
		ptr = ds.App.Theme
	}
	ds.themeHashMu.RLock()
	if ds.themeHashSet && ds.themeHashPtr == ptr {
		th := ds.themeHashVal
		ds.themeHashMu.RUnlock()
		return ds.activeTheme(), th
	}
	ds.themeHashMu.RUnlock()

	theme := ds.activeTheme()
	th := style.ThemeHash(theme)
	ds.themeHashMu.Lock()
	ds.themeHashPtr, ds.themeHashVal, ds.themeHashSet = ptr, th, true
	ds.themeHashMu.Unlock()
	return theme, th
}

func loadModeString(m registry.LoadMode) string {
	switch m {
	case registry.LoadAlways:
		return "always"
	case registry.LoadPrewarm:
		return "prewarm"
	default:
		return "auto"
	}
}

func hashStrings(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}

// ReadCustomCSSFile returns the content of the file at path, or "" when it
// cannot be read.
func ReadCustomCSSFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}
