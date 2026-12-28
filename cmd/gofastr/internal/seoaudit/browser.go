// Package seoaudit gathers public page evidence with the same headless
// Chrome and readiness checks as the accessibility audit.
package seoaudit

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

type document struct {
	Title       bool
	Description bool
	Canonicals  []string
	Robots      []string
	Links       []string
	Routes      []string
}

const readDocument = `(() => {
 const all = selector => [...document.head.querySelectorAll(selector)];
 const titles = all("title"), descriptions = all('meta[name="description" i]');
 return {
  title: titles.length === 1 && !!titles[0].textContent.trim(),
  description: descriptions.some(el => !!el.content.trim()),
  canonicals: all('link[rel~="canonical" i]').map(el => el.getAttribute("href") || ""),
  robots: all('meta[name="robots" i],meta[name="googlebot" i]').map(el => el.content),
  links: [...new Set([...document.links].filter(a => a.origin === location.origin &&
    !a.hasAttribute("download") && !a.search).map(a => a.pathname))],
  routes: (window.__gofastr_routes || []).filter(r => r.path && !r.redirect).map(r => r.path)
 };
})()`

// Hints from ordinary links or route manifests may point to downloads,
// login-protected screens or route aliases. A URL advertised as public by
// the site or explicitly requested must instead produce auditable HTML.
func (s *site) visit(browser context.Context, path string, required bool) (contracts.SEOPage, document, error) {
	ctx, cancel := axetest.NewTabContext(browser, 30*time.Second)
	defer cancel()
	var doc document
	page := contracts.SEOPage{Path: path}
	// A public page may redirect to an external login provider. Keep
	// document navigation on the requested origin, including redirects.
	if err := chromedp.Run(ctx, observeVitals(), fetch.Enable().WithPatterns([]*fetch.RequestPattern{{ResourceType: network.ResourceTypeDocument}})); err != nil {
		return page, doc, err
	}
	chromedp.ListenTarget(ctx, func(event any) {
		req, ok := event.(*fetch.EventRequestPaused)
		if !ok || req.Request == nil {
			return
		}
		go func() {
			target := chromedp.FromContext(ctx).Target
			if target == nil {
				return
			}
			exec := cdp.WithExecutor(ctx, target)
			if strings.HasPrefix(req.Request.URL, s.base+"/") {
				_ = fetch.ContinueRequest(req.RequestID).Do(exec)
			} else {
				_ = fetch.FailRequest(req.RequestID, network.ErrorReasonBlockedByClient).Do(exec)
			}
		}()
	})
	res, err := chromedp.RunResponse(ctx, chromedp.Navigate(s.base+path))
	if err != nil && strings.Contains(err.Error(), "ERR_BLOCKED_BY_CLIENT") {
		if !required {
			return contracts.SEOPage{}, doc, nil
		}
		page.Problem = "redirected outside the audit origin"
		return page, doc, nil
	}
	if err != nil || res == nil {
		return page, doc, fmt.Errorf("could not navigate to %s: %v", path, err)
	}
	if res.Status != 200 || res.URL != s.base+path || res.MimeType != "text/html" {
		if !required && (res.Status == 401 || res.Status == 403 || res.URL != s.base+path || res.Status == 200 && res.MimeType != "text/html") {
			return contracts.SEOPage{}, doc, nil
		}
		page.Problem = fmt.Sprintf("expected direct HTML response, got HTTP %d (%s)", res.Status, res.MimeType)
		return page, doc, nil
	}
	var location string
	if err := chromedp.Run(ctx, axetest.WaitReady(), waitForPaint(), chromedp.Location(&location), chromedp.Evaluate(readDocument, &doc)); err != nil {
		return page, doc, fmt.Errorf("inspect %s: %w", path, err)
	}
	if location != s.base+path {
		page.Problem = "page redirected during rendering"
		return page, doc, nil
	}
	page.Vitals, err = measureVitals(ctx)
	if err != nil {
		return page, doc, fmt.Errorf("measure Core Web Vitals on %s: %w", path, err)
	}
	if s.axe {
		violations, err := axetest.ScanSchemes(ctx, axetest.Schemes, nil, axetest.WithCoverageDir(s.coverageDir))
		if err != nil {
			return page, doc, fmt.Errorf("accessibility on %s: %w", path, err)
		}
		for _, v := range violations {
			page.Axe = append(page.Axe, fmt.Sprintf("%s (%s): %s", v.ID, v.Scheme, v.Help))
		}
	}
	for k, v := range res.Headers {
		if strings.EqualFold(k, "X-Robots-Tag") {
			doc.Robots = append(doc.Robots, fmt.Sprint(v))
		}
	}
	indexable := !noIndex(doc.Robots) && s.allowed(path)
	page.Checks = map[string]bool{
		contracts.RuleSEOTitle:       doc.Title,
		contracts.RuleSEODescription: doc.Description,
		contracts.RuleSEOCanonical:   s.canonical(path, doc.Canonicals),
		contracts.RuleSEOSitemap:     s.sitemapOK && s.listed[path],
		contracts.RuleSEORobots:      s.robotsOK,
		contracts.RuleSEOIndexing:    indexable || !s.listed[path],
	}
	// A deliberately non-indexable screen outside the sitemap (e.g. sign-in)
	// must never be told to advertise itself to crawlers.
	page.Excluded = !indexable && !s.listed[path]
	return page, doc, nil
}

func cleanPath(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") ||
		strings.ContainsAny(raw, "?#\\") || u.Host != "" || strings.Contains(u.Path, "\\") {
		return "", fmt.Errorf("expected a page path, got %q", raw)
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if segment == ".." || segment == "." {
			return "", fmt.Errorf("invalid path %q", raw)
		}
	}
	return pathOf(u), nil
}
