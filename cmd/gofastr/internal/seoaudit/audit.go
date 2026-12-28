package seoaudit

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

// Refresh runs against an explicitly supplied, running app. Building a
// package must not start its main function or run its database migrations.
func Refresh(pass *contracts.Pass) error {
	if base := os.Getenv("GOFASTR_SEO_URL"); base != "" {
		_, err := Verify(pass, base)
		return err
	}
	return nil
}

type inventory struct {
	BasePath   string   `json:"basePath"`
	Pages      []string `json:"pages"`
	Unexpanded int      `json:"unexpanded"`
}

// Audit replaces the previous result. Invalidate it before navigation so
// an interrupted Chrome session cannot leave a prior green run in effect.
func Audit(pass *contracts.Pass, base string, extra []string) (*contracts.SEOAudit, error) {
	return audit(pass, base, extra, false)
}

// Verify shares the signed-out page visit with axe after the timing probe.
func Verify(pass *contracts.Pass, base string) (*contracts.SEOAudit, error) {
	return audit(pass, base, nil, true)
}

func audit(pass *contracts.Pass, base string, extra []string, axe bool) (*contracts.SEOAudit, error) {
	s, err := newSite(base)
	if err != nil {
		return nil, err
	}
	s.axe = axe
	s.coverageDir = os.Getenv("GOFASTR_AXE_COVERAGE_DIR")
	if s.coverageDir == "" {
		s.coverageDir = pass.Root
	}
	for _, path := range extra {
		if _, err := cleanPath(path); err != nil {
			return nil, err
		}
	}
	file := filepath.Join(pass.Root, contracts.SEOFile)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return nil, err
	}
	for _, name := range []string{filepath.Dir(file), file} {
		if fi, err := os.Lstat(name); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing to write SEO audit through symlink %s", name)
		} else if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	save := func(data []byte) error { return atomicfile.WriteFile(file, data, atomicfile.Mode(0600)) }
	if err := save([]byte(`{"incomplete":true}`)); err != nil {
		return nil, err
	}
	result := &contracts.SEOAudit{Version: contracts.SEOAuditVersion, Source: pass.SEOSource(), Pages: []contracts.SEOPage{}}
	var inv inventory
	if b, err := s.get("/__gofastr/audit/pages", 16<<20); err == nil {
		if json.Unmarshal(b, &inv) != nil {
			inv = inventory{}
		}
	}
	if inv.BasePath != "" {
		s.prefix, err = cleanPath(inv.BasePath)
		if err != nil {
			return nil, err
		}
	}
	s.sitemapOK = s.sitemap()
	s.robotsOK = s.robots()
	result.Unexpanded = inv.Unexpanded
	var queue []string
	required := map[string]bool{}
	add := func(raw string, must bool) error {
		path, err := cleanPath(raw)
		if err != nil {
			return err
		}
		if _, seen := required[path]; !seen {
			queue = append(queue, path)
		}
		required[path] = required[path] || must
		return nil
	}
	for _, paths := range [][]string{inv.Pages, slices.Sorted(maps.Keys(s.listed)), extra} {
		for _, p := range paths {
			if err := add(p, true); err != nil {
				return nil, err
			}
		}
	}
	// Candidate URLs discovered outside the public inventory still need
	// an anonymous response. Do not publish or credit login redirects.
	hint := func(p string) {
		if strings.ContainsAny(p, ":{}*") || strings.HasPrefix(p, "/__") {
			return
		}
		_ = add(p, false)
	}
	if inv.Pages == nil {
		hint("/")
		for _, r := range analyzers.Routes(pass).Routes {
			if r.Screen {
				hint(r.Pattern)
			}
		}
	}
	for _, d := range pass.Config.Deferrals {
		if rule, ok := contracts.LookupRule(d.RuleID); ok && rule.Capability == contracts.CapSEO {
			if err := add(d.Target, true); err != nil {
				return nil, err
			}
		}
	}
	if len(queue) > 0 {
		browser, cancel, err := axetest.NewBrowserContext(context.Background())
		if err != nil {
			return nil, err
		}
		defer cancel()
		for i := 0; i < len(queue); i++ {
			if len(queue) > 100000 {
				return nil, fmt.Errorf("SEO discovery exceeded 100000 paths, check for a link loop")
			}
			path := queue[i]
			page, doc, err := s.visit(browser, path, required[path])
			if err != nil {
				return nil, err
			}
			if page.Path == "" {
				continue
			}
			result.Pages = append(result.Pages, page)
			if page.Problem != "" {
				continue
			}
			if inv.Pages == nil {
				for _, route := range doc.Routes {
					hint(route)
				}
			}
			for _, link := range doc.Links {
				if u, err := url.Parse(link); err == nil && u.Host == "" && !u.IsAbs() {
					hint(link)
				}
			}
		}
	}
	if len(result.Pages) == 0 && inv.Pages == nil {
		return nil, fmt.Errorf("no public HTML pages reached at %s", s.base)
	}
	data, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if err := save(data); err != nil {
		return nil, err
	}
	return result, nil
}
