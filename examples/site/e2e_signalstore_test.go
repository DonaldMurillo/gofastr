package main

// Browser-level e2e for the client-side interactivity components and the
// signal-store primitive. These assert RENDERED BEHAVIOR (computed styles,
// fan-out), not just DOM attributes, and a console/CSP-error guard that
// catches the class of breakage where a demo used inline style="…" that
// strict CSP silently strips.

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// consoleErrSink collects browser-level errors: console.error calls,
// uncaught exceptions, AND Log-domain entries (where CSP violations
// AND network-resource failures land). Log entries keep their source,
// text, and URL so the test can tell an EXPECTED 4xx (a demo's reject
// endpoint) from an unrelated 404/500, the former is tolerated, the
// latter stays fatal.
type consoleErrSink struct {
	mu   sync.Mutex
	errs []consoleErr
}

// consoleErr is one collected error entry. URL is empty for
// console.error / uncaught-exception entries (Chrome does not attach
// a URL to those); it is populated for Log entries that name a
// resource (network errors, CSP violation sources).
type consoleErr struct {
	msg    string // human-readable line, surfaced in test output
	source string // cdplog.Source* value ("network", "violation", …), "" for non-Log entries
	text   string // raw entry text
	url    string // resource URL, "" when Chrome did not attach one
}

func (s *consoleErrSink) add(msg string) {
	s.mu.Lock()
	s.errs = append(s.errs, consoleErr{msg: msg})
	s.mu.Unlock()
}

func (s *consoleErrSink) addEntry(source, text, url string) {
	s.mu.Lock()
	s.errs = append(s.errs, consoleErr{
		msg:    "log[" + source + "]: " + text,
		source: source,
		text:   text,
		url:    url,
	})
	s.mu.Unlock()
}

func (s *consoleErrSink) listen(ctx context.Context) {
	chromedp.Listen(ctx, s.record)
}

func (sink *consoleErrSink) record(event any) {
	switch details := event.(type) {
	case *runtime.EventConsoleAPICalled:
		if details.Type == "error" {
			sink.add("console.error")
		} else if details.Type == runtime.ConsoleAPICalledTypeWarning {
			var words []string
			for _, argument := range details.Args {
				var text string
				if argument != nil && json.Unmarshal(argument.Value, &text) == nil {
					words = append(words, text)
				}
			}
			if message := strings.Join(words, " "); strings.HasPrefix(message, "[gofastr]") {
				sink.add("console.warn: " + message)
			}
		}
	case *runtime.EventExceptionThrown:
		if details.ExceptionDetails != nil {
			sink.add("exception: " + details.ExceptionDetails.Text)
		}
	case *cdplog.EventEntryAdded:
		if details.Entry != nil && (details.Entry.Level == cdplog.EntryLevelError ||
			details.Entry.Level == cdplog.EntryLevelWarning && strings.HasPrefix(details.Entry.Text, "[gofastr]")) {
			sink.addEntry(string(details.Entry.Source), details.Entry.Text, details.Entry.URL)
		}
	}
}

func (s *consoleErrSink) errors() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.errs))
	for i, e := range s.errs {
		out[i] = e.msg
	}
	return out
}

// matchesReject reports whether the entry is a network-resource error
// for one of the supplied reject path substrings, the demo endpoints
// that intentionally return 4xx (e.g. "/__site/optimistic/edit/fail").
// Source MUST be "network" so a same-path CSP or script error stays
// fatal; the URL/text must mention one of the paths so an UNRELATED
// 404/500 (different URL) is not silently swallowed.
func (e consoleErr) matchesReject(paths []string) bool {
	if e.source != string(cdplog.EntrySourceNetwork) {
		return false
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		if strings.Contains(e.url, p) || strings.Contains(e.text, p) {
			return true
		}
	}
	return false
}

// errorsExcludingExpectedReject returns the collected errors minus
// network-resource errors whose URL or text matches one of the
// expected reject path substrings. Those entries are Chrome's
// automatic record of an HTTP non-2xx, they fire whenever a test
// exercises a demo's intentional reject path (e.g. Save (reject) →
// 422 → rollback, or Delete (will fail) → 422 → list unchanged).
//
// Pair with rejectSeen (same paths) to also ASSERT the intended 4xx
// actually fired. UNRELATED network errors (any other URL) and every
// non-network entry (console.error, CSP violation, uncaught exception)
// still surface here and fail the test.
func (s *consoleErrSink) errorsExcludingExpectedReject(paths ...string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.errs))
	for _, e := range s.errs {
		if e.matchesReject(paths) {
			continue
		}
		out = append(out, e.msg)
	}
	return out
}

// rejectSeen reports whether the browser observed at least one
// network-resource error matching one of the expected reject path
// substrings. Used to positively ASSERT that a demo's intended 4xx
// actually fired (defends against a silently-passing test where the
// reject endpoint was unreachable or returned 2xx by mistake).
func (s *consoleErrSink) rejectSeen(paths ...string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.errs {
		if e.matchesReject(paths) {
			return true
		}
	}
	return false
}

// interactiveSlugs are the client-side interactivity demos. Every one must
// load and run with ZERO console/CSP errors.
var interactiveSlugs = []string{
	"counter", "tabs", "toggle", "collapsible",
	"dropdown", "scroll-reveal", "signal-animate", "signal-store",
	"section-menu",
}

// TestE2E_InteractiveComponents_NoConsoleErrors is the keystone guard: an
// inline style="…" that strict CSP strips shows up as a console/CSP error.
// This is exactly what made signal-animate / scroll-reveal "completely
// broken" while the DOM-only assertions still passed.
func TestE2E_InteractiveComponents_NoConsoleErrors(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	for _, slug := range interactiveSlugs {
		t.Run(slug, func(t *testing.T) {
			ctx := siteBrowserCtx(t)
			sink := &consoleErrSink{}
			sink.listen(ctx)
			if err := chromedp.Do(ctx,
				chromedptest.Send(runtime.Enable, cdp.Empty{}),
				chromedptest.Send(cdplog.Enable, cdp.Empty{}),
				chromedp.Navigate(base+"/components/"+slug),
				pageReady(), // demand-loaded modules registered
				// A negative check: no console/CSP error may land. Idle-time
				// modules, widgets mounted after the catalog fetch, timers and
				// observers can log after the page reads ready, so give them
				// a fixed window before reading the sink.
				chromedp.Sleep(700*time.Millisecond),
			); err != nil {
				t.Fatalf("navigate %s: %v", slug, err)
			}
			if errs := sink.errors(); len(errs) > 0 {
				t.Errorf("/components/%s produced %d console/CSP error(s):\n  %s",
					slug, len(errs), strings.Join(errs, "\n  "))
			}
		})
	}
}

// dropdownPanelSettled is true once the dropdown panel is rendered and
// its open transition (if any) has finished.
const dropdownPanelSettled = `(p=>!!p&&p.getClientRects().length>0&&p.getAnimations().every(a=>a.playState!=='running'))(document.querySelector('[data-cui-dropdown-panel]'))`

// TestE2E_InteractiveComponents_RenderCorrectly asserts the components
// actually RENDER as UI, not just that the elements exist. It catches
// unstyled controls (transparent bg + no border = bare text), dropdowns
// that aren't floating menus, switches whose thumb doesn't move, and
// pages that overflow horizontally. These are the failures DOM-presence
// and single-computed-value assertions miss.
func TestE2E_InteractiveComponents_RenderCorrectly(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)

	t.Run("no-horizontal-overflow", func(t *testing.T) {
		ctx := siteBrowserCtx(t)
		for _, slug := range interactiveSlugs {
			var overflow bool
			if err := chromedp.Do(ctx,
				chromedp.Navigate(base+"/components/"+slug),
				chromedp.WaitReady(chromedp.CSS("body")),
				chromedptest.EvalInto(`document.documentElement.scrollWidth > window.innerWidth + 1`, &overflow),
			); err != nil {
				t.Fatalf("%s: %v", slug, err)
			}
			if overflow {
				t.Errorf("/components/%s overflows horizontally (broken layout)", slug)
			}
		}
	})

	t.Run("store-producers-are-styled-buttons", func(t *testing.T) {
		ctx := siteBrowserCtx(t)
		var styled bool
		var h float64
		if err := chromedp.Do(ctx,
			chromedp.Navigate(base+"/components/signal-store"),
			chromedp.WaitReady(chromedp.CSS(`button[data-cui-signal-set]`)),
			// a real button: sized + (filled OR bordered), not bare text
			chromedptest.EvalInto(`(()=>{const b=document.querySelector('button[data-cui-signal-set]');const c=getComputedStyle(b);return (c.backgroundColor!=='rgba(0, 0, 0, 0)'||c.borderStyle!=='none')})()`, &styled),
			chromedptest.EvalInto(`document.querySelector('button[data-cui-signal-set]').getBoundingClientRect().height`, &h),
		); err != nil {
			t.Fatal(err)
		}
		if !styled {
			t.Error("store producer buttons render unstyled (transparent + no border = bare text)")
		}
		if h < 36 {
			t.Errorf("store producer button too short (%.0fpx) — unstyled control", h)
		}
	})

	t.Run("dropdown-renders-as-floating-menu", func(t *testing.T) {
		ctx := siteBrowserCtx(t)
		var pos, shadow, bg string
		var triggerStyled bool
		if err := chromedp.Do(ctx,
			chromedp.Navigate(base+"/components/dropdown"),
			chromedp.WaitReady(chromedp.CSS(`[data-cui-dropdown]`)),
			pageReady(),
			chromedptest.EvalInto(`(()=>{const c=getComputedStyle(document.querySelector('[data-cui-dropdown]'));return c.backgroundColor!=='rgba(0, 0, 0, 0)'||c.borderStyle!=='none'})()`, &triggerStyled),
			chromedp.Click(chromedp.CSS(`[data-cui-dropdown]`)),
			waitFor(dropdownPanelSettled),
			chromedptest.EvalInto(`getComputedStyle(document.querySelector('[data-cui-dropdown-panel]')).position`, &pos),
			chromedptest.EvalInto(`getComputedStyle(document.querySelector('[data-cui-dropdown-panel]')).boxShadow`, &shadow),
			chromedptest.EvalInto(`getComputedStyle(document.querySelector('[data-cui-dropdown-panel]')).backgroundColor`, &bg),
		); err != nil {
			t.Fatal(err)
		}
		if !triggerStyled {
			t.Error("dropdown trigger renders unstyled (bare text, not a button)")
		}
		if pos != "absolute" {
			t.Errorf("dropdown panel not floating: position=%q, want absolute", pos)
		}
		if shadow == "none" {
			t.Error("dropdown panel has no shadow — renders flat, not as a menu surface")
		}
		if bg == "rgba(0, 0, 0, 0)" {
			t.Error("dropdown panel is transparent — not a real menu surface")
		}
		// Not clipped: the last menu item must be the topmost element at
		// its own center (a frame with overflow:hidden would clip it).
		var lastItemVisible bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`(()=>{
			const items=[...document.querySelectorAll('[data-cui-dropdown-panel] a')];
			const el=items[items.length-1]; const r=el.getBoundingClientRect();
			const top=document.elementFromPoint(r.left+r.width/2, r.top+r.height/2);
			return top===el||el.contains(top);
		})()`, &lastItemVisible)); err != nil {
			t.Fatal(err)
		}
		if !lastItemVisible {
			t.Error("last dropdown item is clipped/covered — menu overflows its frame")
		}
	})

	// dropdown-themes-with-the-page catches the white-menu-on-dark-theme
	// bug: framework components must use the host's theme tokens, so the
	// panel surface lands on the SAME light/dark side as the page, never
	// a hardcoded white on a dark theme.
	t.Run("dropdown-themes-with-page", func(t *testing.T) {
		ctx := siteBrowserCtx(t)
		var sameMode bool
		var panelBg string
		if err := chromedp.Do(ctx,
			chromedp.Navigate(base+"/components/dropdown"),
			chromedp.WaitReady(chromedp.CSS(`[data-cui-dropdown]`)),
			pageReady(),
			chromedp.Evaluate[chromedp.Void](`document.documentElement.setAttribute('data-color-scheme','dark')`),
			chromedp.Click(chromedp.CSS(`[data-cui-dropdown]`)),
			waitFor(dropdownPanelSettled+`&&document.body.getAnimations().every(a=>a.playState!=='running')`),
			chromedptest.EvalInto(`getComputedStyle(document.querySelector('[data-cui-dropdown-panel]')).backgroundColor`, &panelBg),
			chromedptest.EvalInto(`(()=>{
				const L=s=>{const m=/oklch\(([\d.]+)/.exec(s);if(m)return parseFloat(m[1]);
					const n=/rgb[a]?\((\d+), (\d+), (\d+)/.exec(s);return n?(+n[1]+ +n[2]+ +n[3])/765:null;};
				const pg=L(getComputedStyle(document.body).backgroundColor);
				const pn=L(getComputedStyle(document.querySelector('[data-cui-dropdown-panel]')).backgroundColor);
				if(pg==null||pn==null)return false;
				return (pg<0.5)===(pn<0.5); // same light/dark mode
			})()`, &sameMode),
		); err != nil {
			t.Fatal(err)
		}
		if !sameMode {
			t.Errorf("dropdown panel does not follow the dark theme (panelBg=%s) — uses hardcoded light fallback instead of host --fui-* tokens", panelBg)
		}
	})

	t.Run("interactive-pages-show-example-code", func(t *testing.T) {
		ctx := siteBrowserCtx(t)
		for _, slug := range interactiveSlugs {
			var hasCode bool
			if err := chromedp.Do(ctx,
				chromedp.Navigate(base+"/components/"+slug),
				chromedp.WaitReady(chromedp.CSS("body")),
				chromedptest.EvalInto(`!!document.querySelector('#example pre')`, &hasCode),
			); err != nil {
				t.Fatalf("%s: %v", slug, err)
			}
			if !hasCode {
				t.Errorf("/components/%s shows no example code (#example section missing)", slug)
			}
		}
	})

	t.Run("toggle-thumb-moves-on-flip", func(t *testing.T) {
		ctx := siteBrowserCtx(t)
		var onT, offT string
		if err := chromedp.Do(ctx,
			chromedp.Navigate(base+"/components/toggle"),
			chromedp.WaitReady(chromedp.CSS(`.fui-toggle__thumb`)),
			pageReady(),
			chromedptest.EvalInto(`getComputedStyle(document.querySelector('.fui-toggle__thumb')).transform`, &offT),
			chromedp.Click(chromedp.CSS(`[data-cui-comp="fui-toggle"]`)),
			// The thumb has moved off its resting transform and its
			// transition has finished.
			chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
				return chromedp.Do(ctx, waitFor(`(t=>getComputedStyle(t).transform!==`+strconv.Quote(offT)+`&&t.getAnimations().every(a=>a.playState!=='running'))(document.querySelector('.fui-toggle__thumb'))`))
			}),
			chromedptest.EvalInto(`getComputedStyle(document.querySelector('.fui-toggle__thumb')).transform`, &onT),
		); err != nil {
			t.Fatal(err)
		}
		if onT == offT {
			t.Errorf("toggle thumb did not move on flip: transform stayed %q — switch is visually static", offT)
		}
	})
}

// TestE2E_BreadcrumbCategoryScrollsToSection proves the fragment-nav fix:
// clicking the category crumb (href="/components/#<category>") must
// navigate to the index AND scroll to that category section, not land at
// the top. Exercises both the section id and the SPA router preserving +
// honoring the hash on client-side navigation.
func TestE2E_BreadcrumbCategoryScrollsToSection(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var hash string
	var scrollY, sectionTop, headerBottom, innerH float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/signal-store"),
		chromedp.WaitReady(chromedp.CSS(`[data-cui-scope="docsite-docpage"] .crumbs`)),
		pageReady(),
		// The category crumb is the breadcrumb link whose href has a #.
		chromedp.Click(chromedp.CSS(`[data-cui-scope="docsite-docpage"] .crumbs a[href*="#"]`)),
		// SPA nav + scroll + rAF re-correct: wait for the section to land
		// in view below the sticky header.
		waitFor(`location.hash==='#clientside-interactivity'`),
		pageReady(),
		waitFor(`(()=>{const el=document.getElementById('clientside-interactivity');if(!el)return false;
			const top=el.getBoundingClientRect().top;const h=document.querySelector('header[role="banner"]');
			const hb=h?h.getBoundingClientRect().bottom:0;
			return scrollY>=50&&top<innerHeight&&top>=-20&&top>=hb-2})()`),
		chromedptest.EvalInto(`location.hash`, &hash),
		chromedptest.EvalInto(`window.scrollY`, &scrollY),
		chromedptest.EvalInto(`(()=>{const el=document.getElementById(location.hash.slice(1));return el?el.getBoundingClientRect().top:-9999})()`, &sectionTop),
		// The sticky site header that the section heading must clear.
		chromedptest.EvalInto(`(()=>{const h=document.querySelector('header[role="banner"]');return h?h.getBoundingClientRect().bottom:0})()`, &headerBottom),
		chromedptest.EvalInto(`window.innerHeight`, &innerH),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if hash != "#clientside-interactivity" {
		t.Errorf("URL hash = %q, want #clientside-interactivity (router dropped the fragment)", hash)
	}
	if scrollY < 50 {
		t.Errorf("page did not scroll to the section (scrollY=%.0f) — landed at the top", scrollY)
	}
	if sectionTop >= innerH || sectionTop < -20 {
		t.Errorf("section not scrolled into view (top=%.0f, viewport=%.0f)", sectionTop, innerH)
	}
	// The heading must clear the sticky header, otherwise the fragment
	// lands the section *under* the header and the title is covered.
	if sectionTop < headerBottom-2 {
		t.Errorf("section heading is covered by the sticky header: section top=%.0f but header bottom=%.0f — needs scroll-margin-top", sectionTop, headerBottom)
	}
}

// TestE2E_ScrollRevealAnimates proves the framework Reveal CSS: the box is
// opacity:0 (hidden) on load and animates to opacity:1 after it scrolls
// into view. Without the registered cui-reveal CSS the box never hides and
// the reveal does nothing.
func TestE2E_ScrollRevealAnimates(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var hiddenOpacity, revealedOpacity string
	var revealedClasses string
	const belowFoldReveal = `#guide-reveal-resilient`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/scroll-reveal"),
		chromedp.WaitReady(chromedp.CSS(belowFoldReveal)),
		waitFor(`(el=>el.classList.contains('cui-hidden')&&getComputedStyle(el).opacity==='0')(document.querySelector('`+belowFoldReveal+`'))`), // reveal.js adds cui-hidden to below-the-fold elements
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('`+belowFoldReveal+`')).opacity`, &hiddenOpacity),
		chromedp.Evaluate[chromedp.Void](`(()=>{document.querySelector('`+belowFoldReveal+`').scrollIntoView({block:'center'});return true})()`),
		waitFor(`(el=>el.classList.contains('cui-revealed')&&getComputedStyle(el).opacity==='1')(document.querySelector('`+belowFoldReveal+`'))`), // IntersectionObserver + transition
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('`+belowFoldReveal+`')).opacity`, &revealedOpacity),
		chromedptest.EvalInto(`document.querySelector('`+belowFoldReveal+`').className`, &revealedClasses),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if hiddenOpacity != "0" {
		t.Errorf("reveal box should start hidden (opacity 0), got %q — cui-reveal CSS missing?", hiddenOpacity)
	}
	if revealedOpacity != "1" {
		t.Errorf("reveal box should be opacity 1 after scroll, got %q", revealedOpacity)
	}
	if !strings.Contains(revealedClasses, "cui-revealed") {
		t.Errorf("reveal box missing cui-revealed class after scroll: %q", revealedClasses)
	}
}

// TestE2E_SignalAnimateExpands proves the signal→class contract of
// interactive.AnimateOnSignal: toggling the signal adds the named class to
// the panel, and toggling again removes it. The transition itself is the
// app's own CSS keyed on that class; the site ships no CSS, so the test
// pins the class the runtime owns rather than a max-height the site drew.
func TestE2E_SignalAnimateExpands(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	const hasOpen = `document.getElementById('guide-anim-target-a').classList.contains('is-open')`
	var before, on, off bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/signal-animate"),
		chromedp.WaitReady(chromedp.CSS(`#guide-anim-target-a`)),
		pageReady(),
		chromedptest.EvalInto(hasOpen, &before),
		chromedp.Click(chromedp.CSS(`#guide-anim-toggle-btn`)),
		waitFor(hasOpen),
		chromedptest.EvalInto(hasOpen, &on),
		chromedp.Click(chromedp.CSS(`#guide-anim-toggle-btn`)),
		waitFor(`!`+hasOpen),
		chromedptest.EvalInto(hasOpen, &off),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if before {
		t.Error("panel carries is-open before the signal is set")
	}
	if !on {
		t.Error("toggling the signal did not add is-open to the panel")
	}
	if off {
		t.Error("toggling the signal off did not remove is-open")
	}
}

// TestE2E_SignalStoreFanout dogfoods the store primitive end-to-end in the
// live site: the value is seeded before interaction, and one producer click
// updates every bound consumer client-side.
func TestE2E_SignalStoreFanout(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)

	var seeded, h0, h1, summary1 string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/signal-store"),
		chromedp.WaitReady(chromedp.CSS(`#guide-store-consumer-header`)),
		pageReady(),
		// seeded value present before any interaction (gap #1)
		chromedptest.EvalInto(`String(window.__gofastr.getSignal('guide.workspace'))`, &seeded),
		chromedptest.Into(&h0, chromedp.Text(chromedp.CSS(`#guide-store-consumer-header`))),
		// producer click → fan-out
		chromedp.Click(chromedp.CSS(`#guide-store-contoso`)),
		waitFor(`['#guide-store-consumer-header','#guide-store-consumer-summary'].every(s=>document.querySelector(s).innerText.trim()==='Contoso')`),
		chromedptest.Into(&h1, chromedp.Text(chromedp.CSS(`#guide-store-consumer-header`))),
		chromedptest.Into(&summary1, chromedp.Text(chromedp.CSS(`#guide-store-consumer-summary`))),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if seeded != "Northwind" {
		t.Errorf("getSignal before interaction = %q, want seeded \"Northwind\"", seeded)
	}
	if h0 != "Northwind" {
		t.Errorf("consumer initial = %q, want Northwind", h0)
	}
	if h1 != "Contoso" || summary1 != "Contoso" {
		t.Errorf("fan-out failed: header=%q summary=%q, want all Contoso", h1, summary1)
	}
}
