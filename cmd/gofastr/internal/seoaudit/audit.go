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

	"github.com/DonaldMurillo/gofastr/framework/axecov"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
)

// Origin returns the optional running app URL shared by audit, build and verify.
func Origin() string { return os.Getenv("GOFASTR_SEO_URL") }

// Refresh runs against an explicitly supplied, running app. Building a
// package must not start its main function or run its database migrations.
func Refresh(pass *contracts.Pass) error {
	if base := Origin(); base != "" {
		_, err := Audit(pass, base, nil)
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
	return AuditInto(pass, base, extra, axecov.DirFor(pass.Root))
}

// AuditInto stages browser coverage alongside a full verification's test scans.
func AuditInto(pass *contracts.Pass, base string, extra []string, dir string) (*contracts.SEOAudit, error) {
	s, err := newSite(base)
	if err != nil {
		return nil, err
	}
	s.coverageDir = dir
	for _, path := range extra {
		if _, err := contracts.SEOPagePath(path); err != nil {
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
	result := &contracts.SEOAudit{Version: contracts.SEOAuditVersion, Source: pass.SEOSource(), Package: pass.SEOPackage, Pages: []contracts.SEOPage{}, Unexpanded: inv.Unexpanded}
	if result.Source == "" {
		return nil, fmt.Errorf("cannot record browser evidence: check source and asset access in %s", pass.Root)
	}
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
		s.prefix, err = contracts.SEOPagePath(inv.BasePath)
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
	path, err := contracts.SEOPagePath(raw)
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
		q.hint("/", false)
		for _, r := range analyzers.Routes(pass).Routes {
			if r.Screen && pass.IncludesSEOFile(r.File) {
				q.hint(r.Pattern, true)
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
func (q *pageQueue) hint(p string, pattern bool) {
	if strings.HasPrefix(p, "/__") || pattern && (strings.Contains(p, "/:") || strings.ContainsAny(p, "{}*")) {
		return
	}
	_ = q.add(p, false)
}

func (q *pageQueue) follow(doc document, hasInventory bool) {
	if !hasInventory {
		for _, route := range doc.Routes {
			q.hint(route, true)
		}
	}
	for _, link := range doc.Links {
		if u, err := url.Parse(link); err == nil && u.Host == "" && !u.IsAbs() {
			q.hint(link, false)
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
