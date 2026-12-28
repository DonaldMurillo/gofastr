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
	file, err := beginAudit(pass.Root)
	if err != nil {
		return nil, err
	}
	inv, err := s.inventory()
	if err != nil {
		return nil, err
	}
	result := &contracts.SEOAudit{Version: contracts.SEOAuditVersion, Source: pass.SEOSource(), Pages: []contracts.SEOPage{}, Unexpanded: inv.Unexpanded}
	q := pageQueue{required: map[string]bool{}}
	if err := q.seed(pass, inv, s.listed, extra); err != nil {
		return nil, err
	}
	if len(q.queue) > 0 {
		if err := s.crawl(&q, inv.Pages != nil, result); err != nil {
			return nil, err
		}
	}
	if len(result.Pages) == 0 && inv.Pages == nil {
		return nil, fmt.Errorf("no public HTML pages reached at %s", s.base)
	}
	data, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if err := atomicfile.WriteFile(file, data, atomicfile.Mode(0600)); err != nil {
		return nil, err
	}
	return result, nil
}

func beginAudit(root string) (string, error) {
	file := filepath.Join(root, contracts.SEOFile)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return "", err
	}
	for _, name := range []string{filepath.Dir(file), file} {
		if fi, err := os.Lstat(name); err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing to write SEO audit through symlink %s", name)
		} else if err != nil && !os.IsNotExist(err) {
			return "", err
		}
	}

	if err := atomicfile.WriteFile(file, []byte(`{"incomplete":true}`), atomicfile.Mode(0600)); err != nil {
		return "", err
	}
	return file, nil
}

func (s *site) inventory() (inventory, error) {
	var inv inventory
	if b, err := s.get("/__gofastr/audit/pages", 16<<20); err == nil {
		if json.Unmarshal(b, &inv) != nil {
			inv = inventory{}
		}
	}
	if inv.BasePath != "" {
		var err error
		s.prefix, err = cleanPath(inv.BasePath)
		if err != nil {
			return inv, err
		}
	}
	s.sitemapOK = s.sitemap()
	s.robotsOK = s.robots()
	return inv, nil
}

type pageQueue struct {
	queue    []string
	required map[string]bool
}

func (q *pageQueue) add(raw string, must bool) error {
	path, err := cleanPath(raw)
	if err != nil {
		return err
	}
	if _, seen := q.required[path]; !seen {
		q.queue = append(q.queue, path)
	}
	q.required[path] = q.required[path] || must
	return nil
}

func (q *pageQueue) seed(pass *contracts.Pass, inv inventory, listed map[string]bool, extra []string) error {
	for _, paths := range [][]string{inv.Pages, slices.Sorted(maps.Keys(listed)), extra} {
		for _, p := range paths {
			if err := q.add(p, true); err != nil {
				return err
			}
		}
	}
	if inv.Pages == nil {
		q.hint("/")
		for _, r := range analyzers.Routes(pass).Routes {
			if r.Screen {
				q.hint(r.Pattern)
			}
		}
	}
	return q.addDeferred(pass)
}

func (q *pageQueue) addDeferred(pass *contracts.Pass) error {
	for _, d := range pass.Config.Deferrals {
		if rule, ok := contracts.LookupRule(d.RuleID); ok && rule.Capability == contracts.CapSEO {
			if err := q.add(d.Target, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// Candidate URLs discovered outside the public inventory still need
// an anonymous response. Do not publish or credit login redirects.
func (q *pageQueue) hint(p string) {
	if strings.ContainsAny(p, ":{}*") || strings.HasPrefix(p, "/__") {
		return
	}
	_ = q.add(p, false)
}

func (q *pageQueue) follow(doc document, hasInventory bool) {
	if !hasInventory {
		for _, route := range doc.Routes {
			q.hint(route)
		}
	}
	for _, link := range doc.Links {
		if u, err := url.Parse(link); err == nil && u.Host == "" && !u.IsAbs() {
			q.hint(link)
		}
	}
}

func (s *site) crawl(q *pageQueue, hasInventory bool, result *contracts.SEOAudit) error {
	browser, cancel, err := axetest.NewBrowserContext(context.Background())
	if err != nil {
		return err
	}
	defer cancel()
	for i := 0; i < len(q.queue); i++ {
		if len(q.queue) > 100000 {
			return fmt.Errorf("SEO discovery exceeded 100000 paths, check for a link loop")
		}
		path := q.queue[i]
		page, doc, err := s.visit(browser, path, q.required[path])
		if err != nil {
			return err
		}
		if page.Path == "" {
			continue
		}
		result.Pages = append(result.Pages, page)
		if page.Problem != "" {
			continue
		}
		q.follow(doc, hasInventory)
	}
	return nil
}
