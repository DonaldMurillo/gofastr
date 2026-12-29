package contracts

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// SEOFile holds the last complete anonymous audit. Tests and settings edits
// (including recording a deferral) do not change the app source fingerprint.
const SEOFile = ".gofastr/seo-coverage.json"

// SEOAuditVersion 3 requires browser timings and axe scans for reachable pages.
const SEOAuditVersion = 3

// CoreWebVitals records a single lab visit. A nil measurement means Chrome
// provided no sample. Zero is a valid score for a stable layout.
type CoreWebVitals struct {
	LCPMillis *float64 `json:"lcpMs"`
	CLS       *float64 `json:"cls"`
	INPMillis *float64 `json:"inpMs"`
}

type SEOAudit struct {
	Version    int       `json:"version"`
	Source     string    `json:"source"`
	Pages      []SEOPage `json:"pages"`
	Unexpanded int       `json:"unexpanded,omitempty"`
}

// SEOPage stores only the checked path and results, never response bodies,
// cookies, metadata contents or browser credentials.
type SEOPage struct {
	Axe      []string        `json:"axe,omitempty"`
	Path     string          `json:"path"`
	Problem  string          `json:"problem,omitempty"`
	Excluded bool            `json:"excluded,omitempty"`
	Checks   map[string]bool `json:"checks,omitempty"`
	Vitals   *CoreWebVitals  `json:"vitals,omitempty"`
}

func (p *Pass) SEOSource() string {
	h := sha256.New()
	for _, f := range p.files {
		if !f.IsTest {
			body, _ := p.Source(f.Rel)
			fmt.Fprintf(h, "%d:%s%d:", len(f.Rel), f.Rel, len(body))
			h.Write(body)
		}
	}
	for _, rel := range p.seoAssets {
		body, err := os.ReadFile(filepath.Join(p.Root, rel))
		if err != nil {
			return ""
		}
		fmt.Fprintf(h, "%d:%s%d:", len(rel), rel, len(body))
		h.Write(body)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func seoRules() []Rule {
	return []Rule{
		{ID: RuleSEOTitle, Slug: "seo/missing-title", Title: "Missing or ambiguous page title", Capability: CapSEO, Severity: SeverityError,
			Summary: "Missing or ambiguous page title during the public page audit.", Why: "A title identifies the result in search and in browser tabs.", Fix: "Set one descriptive title with WithTitle or ScreenTitle.", Doc: "seo",
			Examples: []Example{{Bad: "<title></title>", Good: "<title>Shipping prices</title>"}}},
		{ID: RuleSEODescription, Slug: "seo/missing-description", Title: "Missing page description", Capability: CapSEO, Severity: SeverityError,
			Summary: "No non-empty description was found in the rendered head.", Why: "A meaningful description helps searchers choose the right result.", Fix: "Supply one non-empty meta description with ScreenDescription or WithDescription.", Doc: "seo",
			Examples: []Example{{Bad: "<meta name=\"description\" content=\"\">", Good: "<meta name=\"description\" content=\"Compare shipping rates.\">"}}},
		{ID: RuleSEOCanonical, Slug: "seo/missing-canonical", Title: "Missing or inconsistent canonical link", Capability: CapSEO, Severity: SeverityError,
			Summary: "Missing or inconsistent canonical link during the public page audit.", Why: "Conflicting URL signals can consolidate the page under the wrong search result.", Fix: "Set one absolute ScreenCanonical URL matching the public sitemap entry.", Doc: "seo",
			Examples: []Example{{Bad: "<link rel=\"canonical\" href=\"/\">", Good: "<link rel=\"canonical\" href=\"https://example.com/pricing\">"}}},
		{ID: RuleSEOSitemap, Slug: "seo/missing-sitemap", Title: "Public page missing from a valid sitemap", Capability: CapSEO, Severity: SeverityError,
			Summary: "Public page missing from a valid sitemap during the public page audit.", Why: "Crawlers cannot rely on an invalid or incomplete public URL inventory.", Fix: "Configure WithSitemap with the public origin and enumerate dynamic pages via StaticPaths.", Doc: "seo",
			Examples: []Example{{Bad: "<urlset/>", Good: "<urlset><url><loc>https://example.com/pricing</loc></url></urlset>"}}},
		{ID: RuleSEORobots, Slug: "seo/missing-robots", Title: "Missing or invalid robots.txt", Capability: CapSEO, Severity: SeverityError,
			Summary: "Missing or invalid robots.txt during the public page audit.", Why: "Crawlers need a readable crawl policy consistent with the published sitemap.", Fix: "Serve robots.txt with WithRobots and check any Sitemap directive.", Doc: "seo",
			Examples: []Example{{Bad: "<html>Missing</html>", Good: "User-agent: *\nAllow: /"}}},
		{ID: RuleSEOIndexing, Slug: "seo/indexing-conflict", Title: "Conflicting indexing directives", Capability: CapSEO, Severity: SeverityError,
			Summary: "Conflicting indexing directives during the public page audit.", Why: "A sitemap entry marked noindex or blocked by robots.txt sends conflicting signals.", Fix: "Remove the crawl block or noindex directive, or exclude this page from the sitemap.", Doc: "seo",
			Examples: []Example{{Bad: "<meta name=\"robots\" content=\"noindex\">", Good: "<meta name=\"robots\" content=\"index\">"}}},
		{ID: RuleSEOUnreachable, Slug: "seo/unreachable", Title: "Public URL could not be audited", Capability: CapSEO, Severity: SeverityError,
			Summary: "Public URL could not be audited during the public page audit.", Why: "A redirect, failed request or private page cannot prove that a public URL works.", Fix: "Serve the advertised HTML page directly to anonymous visitors or correct its public URL.", Doc: "seo",
			Examples: []Example{{Bad: "HTTP 403", Good: "HTTP 200 text/html"}}},
		{ID: RuleSEOLCP, Slug: "seo/slow-lcp", Title: "Largest Contentful Paint exceeds the public page budget", Capability: CapSEO, Severity: SeverityError,
			Summary: "Chrome measured LCP above 2500 ms or could not record the largest paint.", Why: "Visitors wait to see the main image or text even after the page starts to load.", Fix: "Render the main content early, prioritize its image and avoid lazy-loading the hero.", Doc: "seo",
			Examples: []Example{{Bad: "LCP 3200 ms", Good: "LCP 2200 ms"}}},
		{ID: RuleSEOCLS, Slug: "seo/high-cls", Title: "Cumulative Layout Shift exceeds the public page budget", Capability: CapSEO, Severity: SeverityError,
			Summary: "Chrome measured CLS above 0.1 or could not observe layout shifts.", Why: "A jumping page can move a button under a visitor's pointer and cause unintended actions.", Fix: "Reserve image and embed dimensions and keep space for asynchronously loaded content.", Doc: "seo",
			Examples: []Example{{Bad: "CLS 0.18", Good: "CLS 0.05"}}},
		{ID: RuleSEOINP, Slug: "seo/slow-inp", Title: "Interaction to Next Paint exceeds the public page budget", Capability: CapSEO, Severity: SeverityError,
			Summary: "A lab keyboard interaction took over 200 ms to paint or had no Event Timing sample.", Why: "Long main-thread tasks can make navigation appear frozen after keyboard input.", Fix: "Shorten event handlers, split long tasks and defer nonessential rendering until after the next paint.", Doc: "seo",
			Examples: []Example{{Bad: "INP sample 280 ms", Good: "INP sample 120 ms"}}},
		{ID: RuleSEOCoverage, Slug: "seo/audit-required", Title: "Public pages need a current browser audit", Capability: CapSEO, Severity: SeverityInfo,
			Summary: "The browser audit is missing or no longer matches the source tree.", Why: "Source alone cannot prove what a search crawler can read on a deployed page.", Fix: "Run gofastr verify from the app directory. Set GOFASTR_SEO_URL to select a running server.", Doc: "seo",
			Examples: []Example{{Bad: "No browser audit", Good: "gofastr verify"}}},
	}
}
