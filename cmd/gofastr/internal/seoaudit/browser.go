// Package seoaudit gathers public page evidence with the same headless
// Chrome and readiness checks as the accessibility audit.
package seoaudit

import (
	"context"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"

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
	tab, closeTab := chromedp.NewContext(browser, chromedp.WithNewBrowserContext())
	defer closeTab()
	ctx, cancel := context.WithTimeout(tab, 30*time.Second)
	defer cancel()
	if err := s.prepareTab(ctx); err != nil {
		return contracts.SEOPage{Path: path}, document{}, err
	}
	page, doc, err := s.load(ctx, path, required)
	if err == nil || browser.Err() != nil {
		return page, doc, err
	}
	return contracts.SEOPage{Path: path, Problem: err.Error()}, document{}, nil
}

func (s *site) load(ctx context.Context, path string, required bool) (contracts.SEOPage, document, error) {
	var doc document
	res, page, err := s.navigate(ctx, path, required)
	if res == nil {
		return page, doc, err
	}
	if err := chromedp.Do(ctx, axetest.WaitReady(), waitForPaint()); err != nil {
		return page, doc, err
	}
	location, err := chromedp.Run(ctx, chromedp.Location())
	if err != nil {
		return page, doc, err
	}
	doc, err = chromedp.Run(ctx, chromedp.Evaluate[document](readDocument))
	if err != nil {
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
	if err := s.scanAxe(ctx, &page); err != nil {
		return page, doc, err
	}
	s.checkDocument(&page, doc, res.Headers)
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

func (s *site) prepareTab(ctx context.Context) error {
	// A public page may redirect to an external login provider. Keep
	// document navigation on the requested origin, including redirects.
	if err := observeVitals(ctx); err != nil {
		return err
	}
	if _, err := chromedp.Call(ctx, fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{{ResourceType: network.ResourceTypeDocument}}}); err != nil {
		return err
	}
	if err := chromedp.Listen(ctx, func(event any) {
		req, ok := event.(*fetch.EventRequestPaused)
		if !ok || req.Request == nil {
			return
		}
		go func() {
			if strings.HasPrefix(req.Request.URL, s.base+"/") {
				_, _ = chromedp.Call(ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: req.RequestID})
			} else {
				_, _ = chromedp.Call(ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: req.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
			}
		}()
	}); err != nil {
		return err
	}
	return nil
}

func (s *site) attachment(ctx context.Context, path string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path, nil)
	if err != nil {
		return false
	}
	response, err := s.client.Do(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	disposition, _, _ := mime.ParseMediaType(response.Header.Get("Content-Disposition"))
	return response.StatusCode == http.StatusOK && disposition == "attachment"
}

func (s *site) navigate(ctx context.Context, path string, required bool) (*network.Response, contracts.SEOPage, error) {
	page := contracts.SEOPage{Path: path}
	res, err := chromedp.RunResponse(ctx, chromedp.Navigate(s.base+path))
	if !required && err != nil && strings.Contains(err.Error(), "ERR_ABORTED") && s.attachment(ctx, path) {
		return nil, contracts.SEOPage{}, nil
	}
	if err != nil && strings.Contains(err.Error(), "ERR_BLOCKED_BY_CLIENT") {
		if !required {
			return nil, contracts.SEOPage{}, nil
		}
		page.Problem = "redirected outside the audit origin"
		return nil, page, nil
	}
	if err != nil || res == nil {
		return nil, page, fmt.Errorf("could not navigate to %s: %v", path, err)
	}
	if res.Status != 200 || res.URL != s.base+path || res.MimeType != "text/html" {
		if !required && (res.Status == 401 || res.Status == 403 || res.URL != s.base+path || res.Status == 200 && res.MimeType != "text/html") {
			return nil, contracts.SEOPage{}, nil
		}
		page.Problem = fmt.Sprintf("expected direct HTML response, got HTTP %d (%s)", res.Status, res.MimeType)
		return nil, page, nil
	}
	return res, page, nil
}

func (s *site) checkDocument(page *contracts.SEOPage, doc document, headers network.Headers) {
	path := page.Path
	for k, v := range headers {
		if strings.EqualFold(k, "X-Robots-Tag") {
			doc.Robots = append(doc.Robots, fmt.Sprint(v))
		}
	}
	indexable := !noIndex(doc.Robots) && s.allowed(path)
	if len(doc.Canonicals) == 1 {
		if u, err := url.Parse(strings.TrimSpace(doc.Canonicals[0])); err == nil {
			page.LocalCanonical = netguard.IsLoopbackAuthority(u.Host)
		}
	}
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
}

func (s *site) scanAxe(ctx context.Context, page *contracts.SEOPage) error {
	path := page.Path
	violations, err := axetest.ScanSchemes(ctx, axetest.Schemes, nil, axetest.WithCoverageDir(s.coverageDir))
	if err != nil {
		return fmt.Errorf("accessibility on %s: %w", path, err)
	}
	for _, v := range violations {
		page.Axe = append(page.Axe, fmt.Sprintf("%s (%s): %s", v.ID, v.Scheme, v.Help))
	}
	return nil
}
