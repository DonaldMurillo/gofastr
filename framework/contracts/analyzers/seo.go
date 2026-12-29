package analyzers

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

var seoChecks = []string{contracts.RuleSEOTitle, contracts.RuleSEODescription, contracts.RuleSEOCanonical,
	contracts.RuleSEOSitemap, contracts.RuleSEORobots, contracts.RuleSEOIndexing}

func init() {
	contracts.Register(&contracts.Analyzer{
		Name: "seo", Doc: "Public page metadata, crawl policy, sitemap coverage and Core Web Vitals from a signed-out browser audit.",
		Rules: append([]string{contracts.RuleSEOUnreachable, contracts.RuleSEOCoverage, contracts.RuleSEOLCP, contracts.RuleSEOCLS, contracts.RuleSEOINP}, seoChecks...),
		Run:   runSEO,
	})
}

// HasScreens reports whether the application serves UI pages.
// A UIHost can mount legacy App.Register screens or use registrations
// whose patterns are computed at runtime and absent from the route table.
func HasScreens(p *contracts.Pass) bool {
	if nativeDesktop(p) {
		return false
	}
	for _, r := range Routes(p).Routes {
		if r.Screen && p.IncludesSEOFile(r.File) {
			return true
		}
	}
	for _, src := range p.AppFiles() {
		if f, ok := p.AST(src.Rel); ok && p.IncludesSEOFile(src.Rel) && hostsPages(p.Root, f) {
			return true
		}
	}
	return false
}

type startupFunction struct {
	body    *ast.BlockStmt
	aliases map[string]string
}

// A native desktop window uses UIHost internally but has no public browser origin.
func nativeDesktop(p *contracts.Pass) bool {
	funcs := map[string]startupFunction{}
	for _, src := range p.AppFiles() {
		if filepath.ToSlash(filepath.Dir(src.Rel)) != cmp.Or(p.SEOPackage, ".") || !p.IncludesSEOFile(src.Rel) {
			continue
		}
		f, ok := p.AST(src.Rel)
		if !ok || f.Name.Name != "main" {
			continue
		}
		aliases := importAliases(f)
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil {
				funcs[fn.Name.Name] = startupFunction{fn.Body, aliases}
			}
		}
	}
	return startsNative(funcs, "main")
}

func startsNative(funcs map[string]startupFunction, name string) bool {
	fn, ok := funcs[name]
	if !ok {
		return false
	}
	delete(funcs, name)
	if callsNew(fn.body, fn.aliases, "battery/desktop/native") {
		return true
	}
	found := false
	ast.Inspect(fn.body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && !found {
			if id, ok := call.Fun.(*ast.Ident); ok {
				found = startsNative(funcs, id.Name)
			}
		}
		return !found
	})
	return found
}

func hostsPages(root string, f *ast.File) bool {
	if importsAny(f, "core/static") {
		for _, entry := range []string{"static/index.html", "pages/index.html", "public/index.html"} {
			if _, err := os.Stat(filepath.Join(root, entry)); err == nil {
				return true
			}
		}
	}
	return importsAny(f, "framework/uihost") && callsNew(f, importAliases(f), "framework/uihost")
}

func callsNew(node ast.Node, aliases map[string]string, pkg string) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if _, ok := qualifiedCall(n, aliases, pkg, "New"); ok {
			found = true
		}
		return !found
	})
	return found
}

func auditMatchesPackage(p *contracts.Pass, audit *contracts.SEOAudit) bool {
	return p.SEOPackage == "" || p.SEOPackage == cmp.Or(audit.Package, ".")
}

func runSEO(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	data, err := os.ReadFile(filepath.Join(p.Root, contracts.SEOFile))
	if errors.Is(err, os.ErrNotExist) {
		if HasScreens(p) {
			return missingSEO(p, "no public page audit")
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var audit contracts.SEOAudit
	if err := json.Unmarshal(data, &audit); err != nil {
		return nil, fmt.Errorf("read %s: %w", contracts.SEOFile, err)
	}
	if audit.Incomplete {
		return missingSEO(p, "the last browser audit did not finish")
	}
	if audit.Version == 1 {
		return missingSEO(p, "browser audit predates Core Web Vitals checks")
	}
	if audit.Version == 2 {
		return missingSEO(p, "browser audit lacks proof of accessibility scans")
	}
	if audit.Version == 3 {
		return missingSEO(p, "browser audit predates isolated anonymous visits")
	}
	if audit.Version != contracts.SEOAuditVersion || audit.Source == "" || audit.Pages == nil {
		return nil, fmt.Errorf("invalid %s, rerun gofastr verify", contracts.SEOFile)
	}
	if !auditMatchesPackage(p, &audit) {
		if !HasScreens(p) {
			return nil, nil
		}
		return missingSEO(p, "the public page audit covers a different main package")
	}
	if audit.Source != p.SEOSource() {
		return missingSEO(p, "app source changed after the public page audit")
	}
	return auditFindings(p, audit)
}

func auditFindings(p *contracts.Pass, audit contracts.SEOAudit) ([]contracts.Diagnostic, error) {
	var out []contracts.Diagnostic
	if audit.Unexpanded > 0 {
		out = append(out, contracts.Diagnostic{RuleID: contracts.RuleSEOCoverage, File: contracts.SEOFile,
			Message:    fmt.Sprintf("%d dynamic routes did not enumerate instances", audit.Unexpanded),
			Suggestion: "Provide StaticPaths or add concrete public paths to gofastr audit seo --pages."})
	}
	seen := map[string]bool{}
	for _, page := range audit.Pages {
		if !strings.HasPrefix(page.Path, "/") || seen[page.Path] {
			return nil, fmt.Errorf("invalid or duplicate SEO audit path %q", page.Path)
		}
		seen[page.Path] = true
		findings, err := pageFindings(p, page)
		if err != nil {
			return nil, err
		}
		out = append(out, findings...)
	}
	return out, nil
}

// Compare the original measurements, never a rounded display value or a
// stored verdict. A missing sample cannot release a production deferral.
func checkVitals(p *contracts.Pass, page contracts.SEOPage) []contracts.Diagnostic {
	v := page.Vitals
	if v == nil {
		v = &contracts.CoreWebVitals{}
	}
	var out []contracts.Diagnostic
	for _, m := range []struct {
		id, name, unit string
		value          *float64
		limit          float64
	}{
		{contracts.RuleSEOLCP, "LCP", " ms", v.LCPMillis, 2500},
		{contracts.RuleSEOCLS, "CLS", "", v.CLS, 0.1},
		{contracts.RuleSEOINP, "INP", " ms", v.INPMillis, 200},
	} {
		if m.value != nil && *m.value >= 0 && *m.value <= m.limit && (m.id != contracts.RuleSEOLCP || *m.value > 0) {
			p.RecordCovered(m.id, page.Path)
			continue
		}
		limit := fmt.Sprint(m.limit) + m.unit
		evidence := map[string]string{"route": page.Path, "metric": m.name, "limit": limit, "source": "chrome-lab"}
		msg := fmt.Sprintf("%s: Chrome did not record a valid %s sample. Rerun the browser audit.", page.Path, m.name)
		if m.value != nil && *m.value > m.limit {
			evidence["value"] = fmt.Sprint(*m.value) + m.unit
			msg = fmt.Sprintf("%s: lab %s was %s (limit %s)", page.Path, m.name, evidence["value"], limit)
		}
		out = append(out, contracts.Diagnostic{RuleID: m.id, File: contracts.SEOFile, Message: msg, Evidence: evidence})
	}
	return out
}

func missingSEO(p *contracts.Pass, reason string) ([]contracts.Diagnostic, error) {
	if p.RequireSEO {
		if p.SEOPackage != "" && p.SEOPackage != "." {
			return nil, fmt.Errorf("%s. Run gofastr verify --pkg ./%s from the project root", reason, p.SEOPackage)
		}
		return nil, fmt.Errorf("%s. Run gofastr verify from the app directory or set GOFASTR_SEO_URL", reason)
	}
	return []contracts.Diagnostic{{RuleID: contracts.RuleSEOCoverage, File: contracts.SEOFile, Message: reason}}, nil
}

func indexingOnly(id string) bool {
	return id == contracts.RuleSEODescription || id == contracts.RuleSEOCanonical || id == contracts.RuleSEOSitemap
}

func pageFindings(p *contracts.Pass, page contracts.SEOPage) ([]contracts.Diagnostic, error) {
	var out []contracts.Diagnostic
	finding := func(id, msg string) {
		out = append(out, contracts.Diagnostic{RuleID: id, File: contracts.SEOFile,
			Message: page.Path + ": " + msg, Evidence: map[string]string{"route": page.Path}})
	}
	if page.Problem != "" {
		finding(contracts.RuleSEOUnreachable, page.Problem)
		return out, nil
	}
	// Performance applies even when a public page opts out of indexing.
	out = append(out, checkVitals(p, page)...)
	for _, id := range seoChecks {
		passed, checked := page.Checks[id]
		if !checked {
			return nil, fmt.Errorf("incomplete SEO audit for %q, rerun gofastr verify", page.Path)
		}
		if page.Excluded && indexingOnly(id) {
			// An intentional exclusion proves none of these checks.
			continue
		}
		switch {
		case !passed:
			rule, _ := contracts.LookupRule(id)
			finding(id, rule.Title)
		case id == contracts.RuleSEOCanonical && page.LocalCanonical:
			if !p.AllowLocalSEO {
				finding(id, "loopback canonical cannot be published. Set APP_BASE_URL to the public origin and rerun gofastr verify")
			}
		default:
			p.RecordCovered(id, page.Path)
		}
	}
	return out, nil
}
