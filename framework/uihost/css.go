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

	"github.com/DonaldMurillo/gofastr/core/i18n"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/internal/lazyre"
)

// CustomCSS returns the extra CSS string injected into every page.
func (ds *UIHost) CustomCSS() string {
	return ds.customCSS
}

// AppCSS returns the app stylesheet under the app theme, the body
// /__gofastr/app.css serves and static export writes.
func (ds *UIHost) AppCSS() string {
	return ds.AppCSSFor(ds.activeTheme())
}

// AppCSSFor returns the app stylesheet under t without touching App.Theme.
// The caller content-addresses the result.
func (ds *UIHost) AppCSSFor(t style.Theme) string {
	out := t.CSSCustomProperties() + "\n"
	out += registry.CSSLayerOrder + "\n" + frameworkResetCSS + "\n@layer gofastr-kit {\n" + ds.frameworkCSS()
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
/* Border-box everywhere: padding/borders count toward declared widths, so
   padded full-width bars don't overflow the viewport. The single most common
   reset every app needs — shipping it here means no app re-declares it. */
*, *::before, *::after { box-sizing: border-box; }
/* The hidden attribute wins over every component's own display rule.
   ui.Button sets display: inline-flex on its element, which beat the
   UA's [hidden] { display: none } and left a server-rendered
   hidden="" button visible (a pixel check of desktop-focus caught all
   four timer buttons on screen at once). One reset here, so no
   component needs its own [hidden] rule. hidden="until-found" is
   exempt: the browser hides it with content-visibility so find-in-page
   and fragment links can reveal it, and display: none would stop both
   (a tab strip's inactive panels). */
[hidden]:not([hidden="until-found" i]) { display: none !important; }
}`

const frameworkBuiltinCSS = `
/* Base surface + typography floor. The page picks up the theme background/text
   tokens (so it's readable on any OS canvas, light or dark) and the --font-body
   family. Headings use --font-heading (falls back to body). Without an explicit
   body font-family the UA default (Times/serif) renders, which reads as
   unstyled. Apps override via their own WithCustomCSS (appended after this
   block — last rule wins). */
html {
  --fui-safe-inline-start: env(safe-area-inset-left, 0px);
  --fui-safe-inline-end: env(safe-area-inset-right, 0px);
  --fui-safe-block-start: env(safe-area-inset-top, 0px);
  --fui-safe-block-end: env(safe-area-inset-bottom, 0px);
  background-color: var(--color-background, #fff);
}
html:dir(rtl) {
  --fui-safe-inline-start: env(safe-area-inset-right, 0px);
  --fui-safe-inline-end: env(safe-area-inset-left, 0px);
}
body {
  margin: 0;
  padding-inline: var(--fui-safe-inline-start) var(--fui-safe-inline-end);
  padding-block: var(--fui-safe-block-start) var(--fui-safe-block-end);
  min-block-size: 100vh;
  min-block-size: 100dvh;
  background-color: var(--color-background, #fff);
  color: var(--color-text, #09090B);
  font-family: var(--font-body, sans-serif);
  line-height: var(--leading-normal, 1.5);
  -webkit-text-size-adjust: 100%;
  -webkit-font-smoothing: antialiased;
}
body:has([data-cui-comp="ui-step-rail"]) { container: gofastr-page / inline-size; }
h1, h2, h3, h4 { font-family: var(--font-heading, var(--font-body, inherit)); }
/* Semantic <kbd> elements (html.Kbd, markdown) read as inline keycaps
   out of the box; zero specificity lets ShortcutHint and component
   classes override every property, and :not(:has(kbd)) keeps nested
   chord wrappers (<kbd><kbd>Ctrl</kbd>+<kbd>C</kbd></kbd>) unboxed. */
:where(kbd:not(:has(kbd))) {
  font-family: var(--font-mono, monospace);
  font-size: 0.85em;
  font-weight: var(--font-weight-semibold, 600);
  padding: 0.05em var(--spacing-sm, 4px);
  border: var(--stroke-thin, 1px) solid var(--color-border, #E4E4E7);
  border-bottom-width: var(--stroke-thick, 2px);
  border-radius: var(--radii-sm, 6px);
  background: var(--color-surface-soft, #F4F4F5);
  color: var(--color-text, #09090B);
  white-space: nowrap;
}
/* Native checkboxes, radios, ranges and progress bars take the brand
   colour instead of the browser's blue, and selected text a tint of it. */
:root { accent-color: var(--color-primary, #18181B); }
::selection { background-color: color-mix(in oklab, var(--color-primary, #18181B) 22%, transparent); }
/* Columns of numbers (money, counts) align when figures are tabular. */
[data-cui-comp="ui-data-table"] td,
[data-cui-comp="ui-stat-card"],
[data-cui-comp="ui-bar-chart"],
[data-cui-comp="ui-detail-list"] .fui-detail-list__value,
.ui-money,
td[data-align="end"] {
  font-variant-numeric: tabular-nums;
  font-feature-settings: "tnum" 1, "lnum" 1;
}
/* The SPA runtime focuses the swap target (<main id="main-content"> or
   a nested .layout-content cell, both tabindex="-1") after a
   client-side nav so screen readers announce the new content. It is a
   programmatic focus target, not a tabbable control, so the focus ring
   is noise there — EXCEPT when focus is keyboard-visible, where the
   ring is the only signal of where focus went. The runtime also passes
   focusVisible:false for pointer-initiated navigations; this rule is
   the cross-browser belt for engines without the FocusOptions member
   and for any host CSS that keys a ring on bare :focus. */
#main-content:focus:not(:focus-visible),
main[tabindex="-1"]:focus:not(:focus-visible),
article[tabindex="-1"]:focus:not(:focus-visible),
.layout-content[tabindex="-1"]:focus:not(:focus-visible) { outline: none; }
/* Manual popovers (headless.Tooltip, headless.Menu, headless.Disclosure,
   toast stacks, anchored popovers) never dim the page. Hiding their
   unused default ::backdrop keeps iOS 26 Safari's top-layer compositor
   from clipping page content above the collapsed bottom URL pill — for
   both styled and unstyled headless pages. */
:where([popover="manual"])::backdrop { display: none; }
/* Visually-hidden helper, one recipe under two names: .cui-visually-hidden
   is the kernel's (the SPA route-announce region core-ui/app renders),
   .fui-visually-hidden is framework/ui's (CommandPalette's SR-only
   trigger, CopyButton's status region, the toast tone word). Apps never
   call ui.BaseCSS() to opt in; the helper is part of the built-in
   auto-emitted app.css floor. An app that wants its own recipe
   overrides either class from its own sheet — last rule wins. */
.cui-visually-hidden, .fui-visually-hidden {
  position: absolute !important;
  width: 1px; height: 1px;
  padding: 0; margin: -1px;
  overflow: clip;
  clip-path: inset(50%);
  white-space: nowrap;
  border: 0;
}
/* Skip-link: visually hidden until focused, then revealed as a
   visible overlay so keyboard users can jump to #main-content.
   Apps can override via their own .skip-link / .skip-link:focus
   rules. */
.skip-link {
  position: absolute !important;
  width: 1px; height: 1px;
  padding: 0; margin: -1px;
  overflow: clip;
  clip-path: inset(50%);
  white-space: nowrap;
  border: 0;
}
.skip-link:focus {
  position: fixed !important;
  inset-block-start: calc(var(--spacing-md, 8px) + var(--fui-safe-block-start));
  inset-inline-start: calc(var(--spacing-md, 8px) + var(--fui-safe-inline-start));
  width: auto; height: auto;
  padding: var(--spacing-md, 8px) var(--spacing-lg, 16px);
  margin: 0;
  overflow: visible;
  clip-path: none;
  white-space: normal;
  z-index: calc(var(--z-toast, 500) + 1);
  background: var(--color-text, #09090B);
  color: var(--color-background, #FFFFFF);
  border-radius: var(--radii-sm, 6px);
  font: var(--text-sm, 0.875rem) var(--font-body, sans-serif);
  text-decoration: none;
}
/* SPA-nav failure toast — shown when loadPage can't fetch the new
   page (offline, server error). Positioned bottom-right; auto-hides after 8s via the runtime. Strict-CSP-clean (no inline styles). */
.cui-nav-toast {
  position: fixed;
  inset-inline-end: calc(var(--spacing-lg, 16px) + var(--fui-safe-inline-end));
  inset-block-end: calc(var(--spacing-lg, 16px) + var(--fui-safe-block-end));
  z-index: var(--z-toast, 500);
  max-width: calc(100vi - var(--spacing-2xl, 32px));
  padding: calc(var(--spacing-sm, 4px) * 3) var(--spacing-lg, 16px);
  /* Reuses the theme's always-dark inkwell pair rather than hardcoding a
     palette or inventing an inverse-surface token. CodeSurface/CodeText are
     deliberately non-inverting and contrast-tuned in both schemes, which is
     exactly what a transient overlay wants — and unlike literal hex, a themed
     app's toast now tracks its palette. */
  background: var(--color-code-surface, #18181B);
  color: var(--color-code-text, #E4E4E7);
  border-radius: var(--radii-md, 8px);
  font: var(--text-sm, 0.875rem) var(--font-body, sans-serif);
  box-shadow: var(--shadow-lg);
  opacity: 0;
  transform: translateY(8px);
  transition: opacity var(--duration-fast, 150ms), transform var(--duration-fast, 150ms);
  pointer-events: none;
}
.cui-nav-toast.is-visible {
  opacity: 1;
  transform: translateY(0);
}
/* data-cui-flash-on-update: the runtime adds .cui-flash to a
   signal-bound element after each update and removes it after
   data-cui-flash-duration-ms. The highlight fades from a primary tint
   back to the element's own background. Motion-averse users get no
   animation (the runtime also skips the class for them). */
@media (prefers-reduced-motion: no-preference) {
  .cui-flash {
    animation: cui-flash var(--duration-slow, 400ms) var(--easing-ease-out, ease-out);
  }
}
@keyframes cui-flash {
  from { background-color: color-mix(in oklab, var(--color-primary, #18181B) 25%, transparent); }
}
/* Progress indicator on slow SPA navigation. The bar tracks the theme's
   primary color via the token — a literal hex here would keep the bar
   indigo in a teal app, and would ignore a per-request theme variant
   entirely (the whole point of app.css being theme-addressed). The
   fallback only applies if a host serves this CSS with no :root tokens. */
html[aria-busy="true"] {
  cursor: progress;
}
`

const frameworkProgressStripCSS = `html[aria-busy="true"]::after {
  content: '';
  position: fixed;
  inset: 0 0 auto 0;
  height: var(--ui-nav-progress-height, 2px);
  background: linear-gradient(90deg, transparent, currentColor 50%, transparent);
  animation: fui-nav-progress 1s linear infinite;
  z-index: calc(var(--z-toast, 500) + 1);
  pointer-events: none;
  color: var(--color-primary, #18181B);
}
/* The sweep runs in the reading direction. */
html[aria-busy="true"]:dir(rtl)::after { animation-direction: reverse; }
@keyframes fui-nav-progress {
  0% { transform: translateX(-100%); }
  100% { transform: translateX(100%); }
}`

const frameworkPageLoadingCSS = `[data-fui-page-loading] {
  visibility: hidden;
  opacity: 0;
  transition: opacity var(--duration-fast, 150ms) var(--easing-ease-in-out, ease), visibility var(--duration-fast, 150ms);
  pointer-events: none;
}
html[aria-busy="true"] [data-fui-page-loading] {
  visibility: visible;
  opacity: 1;
  pointer-events: auto;
}`

const frameworkDimCSS = `
/* the navigator also marks every outlet,
   area and swap slot the in-flight navigation will change with
   aria-busy="true"; dim those regions so the user sees WHICH parts of
   the kept layout are about to change. The delay lives here, not in
   JS: a response that lands before the delay elapses cancels the
   transition before a single dimmed frame paints, so fast (<100ms)
   navigations never flicker, while the clear restores opacity with no
   delay (the busy rule stops matching). 
   a region holding cloned loading content (data-cui-loadstate) is
   NOT dimmed — the loading content replaces the old content, dimming
   it would double the signal. */
[data-cui-outlet], [data-cui-area], [data-cui-layout-slot] {
  transition: opacity var(--duration-fast, 150ms) var(--easing-ease-in-out, ease);
}
[data-cui-outlet][aria-busy="true"],
[data-cui-area][aria-busy="true"],
[data-cui-layout-slot][aria-busy="true"] {
  opacity: var(--opacity-muted, 0.6);
  transition-delay: var(--duration-fast, 150ms);
}
[data-cui-outlet][data-cui-loadstate],
[data-cui-area][data-cui-loadstate],
[data-cui-layout-slot][data-cui-loadstate] {
  opacity: 1;
  transition-delay: 0s;
}
/* the loading content's default enter
   and exit — a fade. Author CSS overrides either side by keying the
   same state attributes from a component's registered style; the
   runtime waits for the region's own animationend (capped at 400ms)
   before replacing exit content, so a longer exit delays the swap and
   an absent one costs nothing. */
[data-cui-outlet][data-cui-loadstate="shown"],
[data-cui-area][data-cui-loadstate="shown"],
[data-cui-layout-slot][data-cui-loadstate="shown"] {
  animation: fui-load-in var(--duration-fast, 150ms) var(--easing-ease-in-out, ease) both;
}
[data-cui-outlet][data-cui-loadstate="exit"],
[data-cui-area][data-cui-loadstate="exit"],
[data-cui-layout-slot][data-cui-loadstate="exit"] {
  animation: fui-load-out var(--duration-fast, 150ms) var(--easing-ease-in-out, ease) both;
}
@keyframes fui-load-in { from { opacity: 0; } }
@keyframes fui-load-out { to { opacity: 0; } }
`

// ActiveTheme returns App.Theme, or the default theme when it is unset.
func (ds *UIHost) ActiveTheme() style.Theme {
	return ds.activeTheme()
}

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
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		if t, ok := ds.themeVariant(hash); ok {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			fmt.Fprint(w, minify.ServedCSS(ds.AppCSSFor(t)))
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		body, _ := ds.appCSSCached()
		fmt.Fprint(w, body)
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
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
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

func (ds *UIHost) componentCSSTags(page string, bundle bool, always ...string) string {
	return ds.componentCSSTagsWithTemplate(page, "", bundle, always...)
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

func pageSheetNames(page string, always ...string) (names, held []string) {
	return pageSheetNamesWithTemplate(page, "", always...)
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
	eager := registry.EagerNames()
	seen := setOf(used)
	for _, n := range eager {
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
			if !ok {
				continue
			}
			if !safeComponentName(n) {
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
		e, ok := registry.Lookup(n)
		if !ok {
			continue
		}
		versions = append(versions, e.VersionForHash(theme, th))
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
	name := strings.TrimPrefix(r.URL.Path, "/__gofastr/comp/")
	name = strings.TrimSuffix(name, ".css")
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
	css := e.ServedCSSFor(theme)
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	if v := r.URL.Query().Get("v"); v != "" && v == e.VersionFor(theme) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	fmt.Fprint(w, css)
}

func (ds *UIHost) handleCompBundleCSS(w http.ResponseWriter, r *http.Request) {
	namesParam := r.URL.Query().Get("names")
	if namesParam == "" {
		http.NotFound(w, r)
		return
	}
	strict := r.URL.Query().Get("strict") == "1"
	theme := ds.requestTheme(r)
	th := style.ThemeHash(theme)
	versions, bodies, skipped, ok := collectBundleSheets(strings.Split(namesParam, ","), strict, theme, th)
	if !ok || len(bodies) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	wantV := hashStrings(versions...)
	if v := r.URL.Query().Get("v"); v != "" && v == wantV && !skipped {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	for _, body := range bodies {
		fmt.Fprint(w, body)
		fmt.Fprint(w, "\n")
	}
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
	ds.themeHashPtr = ptr
	ds.themeHashVal = th
	ds.themeHashSet = true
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
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:6])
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
