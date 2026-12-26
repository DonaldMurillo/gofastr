package main

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// ---------------------------------------------------------------------------
// E2E tests for the head injection API.
//
// These tests verify that ALL tiers of head injection actually render in a
// real browser, not just in unit-test string checks.
//
// Tier 1: WithHeadHTML escape hatch (tested via site integration)
// Tier 2: Typed helpers, favicon, og, twitter, description
// Tier 3: Per-page SEO interfaces (ScreenCanonical etc.), tested on /seo
//
// NOTE: The site has no global WithCanonicalURL, that is intentional (a
// fixed global canonical would declare the homepage canonical on every page).
// Only /seo and /seo-bundle emit a canonical; sub-tests that check for it
// target /seo rather than /.
// ---------------------------------------------------------------------------

// collectHeadHTML navigates to url and returns document.head.innerHTML.
func collectHeadHTML(t *testing.T, ctx context.Context, url string) string {
	t.Helper()
	var headHTML string
	err := chromedp.Do(ctx,
		chromedp.Navigate(url),
		pageReady(),
		chromedptest.EvalInto(`document.head.innerHTML`, &headHTML),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	return headHTML
}

// TestE2E_HeadInjection_AllGlobalTagsPresent verifies that every typed
// helper option configured on the site host produces real DOM elements.
// This is the E2E proof that the full typed helper tier works end-to-end.
func TestE2E_HeadInjection_AllGlobalTagsPresent(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	headHTML := collectHeadHTML(t, ctx, base+"/")

	// Every typed helper configured in main.go must appear in the DOM.
	headDoc := "<head>" + headHTML + "</head>"
	checks := []struct {
		label string
		attrs map[string]string
	}{
		// WithOpenGraph (3 fields set) and WithTwitterCard
		{"og:title", map[string]string{"property": "og:title"}},
		{"og:image", map[string]string{"property": "og:image", "content": publicURL() + shareImagePath}},
		{"og:type", map[string]string{"property": "og:type", "content": "website"}},
		{"og:description", map[string]string{"property": "og:description"}},
		{"twitter:card", map[string]string{"name": "twitter:card", "content": "summary_large_image"}},
		// WithDescription
		{"description", map[string]string{"name": "description"}},
	}

	for _, tc := range checks {
		t.Run(tc.label, func(t *testing.T) {
			if !hasHeadElement(t, headDoc, "meta", tc.attrs) {
				t.Errorf("head missing %s tag:\n  want attrs: %v\n  head:\n%s", tc.label, tc.attrs, headHTML)
			}
		})
	}
}

// TestE2E_HeadInjection_CanonicalOnSEOPage verifies that /seo emits a
// canonical <link> while the home page (which has no canonical configured)
// does not. The site intentionally omits a global canonical.
func TestE2E_HeadInjection_CanonicalOnSEOPage(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	// /seo implements ScreenCanonical, must emit a canonical link.
	seoHead := collectHeadHTML(t, ctx, base+"/seo")
	var canonical string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.head.querySelector('link[rel="canonical"]')?.href || ""`, &canonical)); err != nil {
		t.Fatal(err)
	}
	if canonical != publicURL()+"/seo" {
		t.Errorf("/seo should emit a canonical link; head:\n%s", seoHead)
	}

	// Home page has no canonical configured, must NOT emit one.
	homeHead := collectHeadHTML(t, ctx, base+"/")
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.head.querySelector('link[rel="canonical"]')?.href || ""`, &canonical)); err != nil {
		t.Fatal(err)
	}
	if canonical != "" {
		t.Errorf("home page should NOT emit a canonical link (no global canonical configured); head:\n%s", homeHead)
	}
}

// TestE2E_HeadInjection_NoSEOLeakageAcrossPages verifies that per-page SEO
// tags from /seo are not present on unrelated pages.
func TestE2E_HeadInjection_NoSEOLeakageAcrossPages(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	// /components/collapsible page should not carry /seo-specific tags.
	headHTML := collectHeadHTML(t, ctx, base+"/components/collapsible")

	// Global og:title is fine; but /seo-specific per-page og:description
	// with "SEO" context should not bleed onto collapsible.
	ogTitleCount := strings.Count(headHTML, `property="og:title"`)
	if ogTitleCount != 1 {
		t.Errorf("expected 1 og:title on /components/collapsible (global only), got %d", ogTitleCount)
	}
}

// TestE2E_HeadInjection_MultiplePagesAllGetGlobalTags verifies that
// several different pages all receive the global head tags, proving
// the injection isn't accidentally scoped to a single route.
func TestE2E_HeadInjection_MultiplePagesAllGetGlobalTags(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	// A shared link names its page: og:title is the page's <title>, on a
	// fresh load and after a client navigation swaps the head.
	ogTitle := `[document.head.querySelector('meta[property="og:title"]')?.content || '', document.title]`
	for _, path := range []string{"/", "/components/collapsible", "/components/tabs"} {
		t.Run(path, func(t *testing.T) {
			headHTML := collectHeadHTML(t, ctx, base+path)
			var got []string
			if err := chromedp.Do(ctx, chromedptest.EvalInto(ogTitle, &got)); err != nil {
				t.Fatal(err)
			}
			if len(got) != 2 || got[0] == "" || got[0] != got[1] {
				t.Errorf("%s: og:title %q, document title %q; head:\n%s", path, got[0], got[1], headHTML)
			}
		})
	}
	var got []string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		pageReady(),
		sectionLayerClick(`[data-cui-scope="docsite-footer"] a[href="/philosophy"]`),
		chromedptest.EvalInto(ogTitle, &got),
	); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] == "" || got[0] != got[1] {
		t.Errorf("after a client navigation: og:title %q, document title %q", got[0], got[1])
	}
}

// TestE2E_HeadInjection_TitleTag verifies that the <title> element
// renders correctly in the browser's document.title, proving the
// SSR title generation works end-to-end through the full rendering
// pipeline (app.RenderPage → injectChrome → browser).
func TestE2E_HeadInjection_TitleTag(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var title string
	err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		pageReady(),
		chromedptest.EvalInto(`document.title`, &title),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !strings.Contains(title, "GoFastr") {
		t.Errorf("home page title should contain 'GoFastr', got %q", title)
	}

	// Verify the components/collapsible page title too.
	var collapsibleTitle string
	err = chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/collapsible"),
		pageReady(),
		chromedptest.EvalInto(`document.title`, &collapsibleTitle),
	)
	if err != nil {
		t.Fatalf("chromedp collapsible: %v", err)
	}
	if !strings.Contains(collapsibleTitle, "Collapsible") {
		t.Errorf("collapsible page title should contain 'Accordion', got %q", collapsibleTitle)
	}
}

func assertContains(t *testing.T, haystack, needle string) {
	t.Helper()
	if !strings.Contains(haystack, needle) {
		t.Errorf("expected to find %q in output", needle)
	}
}

func assertNotContains(t *testing.T, haystack, needle string) {
	t.Helper()
	if strings.Contains(haystack, needle) {
		t.Errorf("expected NOT to find %q in output, but it was present", needle)
	}
}
