package main

// Parity gates for the tiered llms.txt surface: the index lists every
// embedded doc, every indexed URL serves the real markdown, and the full
// tier carries the whole corpus. One app boot per test, the per-request
// serve() helper would boot the site once per doc.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/docs"
)

// corpusTopics returns every embedded doc name except README (the folder
// index, which is not a page).
func corpusTopics(t *testing.T) []docs.Topic {
	t.Helper()
	topics, err := docs.List()
	if err != nil {
		t.Fatal(err)
	}
	out := topics[:0]
	for _, tp := range topics {
		if tp.Name != "README" {
			out = append(out, tp)
		}
	}
	if len(out) == 0 {
		t.Fatal("embedded docs corpus is empty")
	}
	return out
}

func TestLLMsTxtIndexesEveryDoc(t *testing.T) {
	t.Parallel()
	index := body(t, "/llms.txt")
	for _, tp := range corpusTopics(t) {
		if !strings.Contains(index, "(/docs/"+tp.Name+".md)") {
			t.Errorf("/llms.txt does not index /docs/%s.md", tp.Name)
		}
	}
	if !strings.Contains(index, "(/llms-full.txt)") {
		t.Error("/llms.txt does not link the full-corpus tier")
	}
}

func TestDocMarkdownRoutesServeRawDocs(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	for _, tp := range corpusTopics(t) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/docs/"+tp.Name+".md", nil)
		req.Host = "localhost:8083"
		app.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("GET /docs/%s.md = %d, want 200", tp.Name, rec.Code)
			continue
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/markdown") {
			t.Errorf("/docs/%s.md Content-Type = %q, want text/markdown", tp.Name, ct)
		}
		want, err := docs.Get(tp.Name)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Body.String() != string(repoRelativeLinksToGitHub(want)) {
			t.Errorf("/docs/%s.md did not serve the embedded markdown with GitHub repo links", tp.Name)
		}
		if strings.Contains(rec.Body.String(), "](../") {
			t.Errorf("/docs/%s.md still contains repo-relative ](../ link", tp.Name)
		}
	}
}

func TestLLMsFullTxtCarriesTheCorpus(t *testing.T) {
	t.Parallel()
	full := body(t, "/llms-full.txt")
	for _, tp := range corpusTopics(t) {
		if !strings.Contains(full, "<!-- /docs/"+tp.Name+".md -->") {
			t.Errorf("/llms-full.txt is missing doc %s", tp.Name)
		}
	}
	assertFullTierLinks(t, full)
}

// assertFullTierLinks checks llms-full.txt's links resolve from the site
// root: no repo-relative ../ link (24 survived once), and every sibling doc
// link under docs/, since a bare agent-host.md resolves to /agent-host.md.
func assertFullTierLinks(t *testing.T, full string) {
	t.Helper()
	if n := strings.Count(full, "](../"); n != 0 {
		t.Errorf("llms-full.txt keeps %d repo-relative ](../ links", n)
	}
	for _, m := range siblingDocLink.FindAllStringSubmatch(full, -1) {
		t.Errorf("llms-full.txt keeps a bare sibling link %q", m[0])
	}
	if strings.Contains(full, "](/") {
		t.Error("llms-full.txt keeps a root-relative link, which misses an export's base path")
	}
	for _, want := range []string{"](docs/", "](" + repoBlobURL, "](headless/"} {
		if !strings.Contains(full, want) {
			t.Errorf("llms-full.txt has no %q link", want)
		}
	}
}

func TestDocMarkdownUnknownTopic404(t *testing.T) {
	t.Parallel()
	rec := serve(t, http.MethodGet, "/docs/no-such-doc.md")
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /docs/no-such-doc.md = %d, want 404", rec.Code)
	}
}

// One export run under a sub-path checks every file the
// site adds to it: the llms.txt tiers, each doc's raw markdown, and the
// catalog detail pages the catalog list links to.
func TestStaticExportWritesAgentFilesAndDetailPages(t *testing.T) {
	t.Parallel()
	fwApp := newTestApp(t)
	dir := t.TempDir()
	if err := fwApp.ExportStatic(context.Background(), dir, "/gofastr"); err != nil {
		t.Fatalf("ExportStatic: %v", err)
	}
	read := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("export is missing %s: %v", rel, err)
		}
		return string(b)
	}

	index := read("llms.txt")
	if !strings.Contains(index, "(docs/get-started.md)") || !strings.Contains(index, "(llms-full.txt)") {
		t.Errorf("exported llms.txt does not link the docs and the full tier relative to itself:\n%s", index)
	}
	if strings.Contains(index, "](/") {
		t.Error("exported llms.txt keeps a root-relative link, which misses the /gofastr base path")
	}
	full := read("llms-full.txt")
	if full != llmsFullText() {
		t.Error("exported llms-full.txt differs from the served corpus")
	}
	assertFullTierLinks(t, full)
	var card map[string]any
	if err := json.Unmarshal([]byte(read(".well-known/agent-card.json")), &card); err != nil {
		t.Errorf("exported agent card is not JSON: %v", err)
	}
	if c := read(".well-known/agent-card.json"); !strings.Contains(c, `"GoFastr"`) || !strings.Contains(c, "/mcp") {
		t.Errorf("exported agent card lacks the site name or MCP endpoint:\n%s", c)
	}
	siblings := 0
	for _, tp := range corpusTopics(t) {
		want, err := docs.Get(tp.Name)
		if err != nil {
			t.Fatal(err)
		}
		got := read("docs/" + tp.Name + ".md")
		// A site link is a root path as written, or a repo link to a project
		// document (ROADMAP.md), which the rewrite turns into its page.
		if n, site := strings.Count(got, "](../"), strings.Count(string(repoRelativeLinksToGitHub([]byte(want))), "](/"); n != site {
			t.Errorf("exported docs/%s.md has %d ../ links, want only its %d site links: a repo ../ link resolves outside the export", tp.Name, n, site)
		}
		if strings.Contains(got, "](/") {
			t.Errorf("exported docs/%s.md keeps a root-relative link, which misses the /gofastr base path", tp.Name)
		}
		if string(exportedDocMarkdown(want)) != got {
			t.Errorf("exported docs/%s.md differs from the embedded markdown beyond its links", tp.Name)
		}
		siblings += len(siblingDocLink.FindAllString(got, -1))
	}
	if siblings == 0 {
		t.Error("no exported doc keeps a relative sibling .md link")
	}
	if hl := read("docs/ui-headless.md"); !strings.Contains(hl, "](../headless/") {
		t.Error("exported docs/ui-headless.md does not link the site's headless pages relative to docs/")
	}
	if ui := read("docs/ui-new-components.md"); !strings.Contains(ui, "](https://github.com/DonaldMurillo/gofastr/blob/main/") {
		t.Error("exported docs/ui-new-components.md does not link repo files on GitHub")
	}

	if got := len((&CatalogItemScreen{}).StaticPaths(context.Background())); got != len(catalogItems) {
		t.Errorf("catalog StaticPaths lists %d products, want %d", got, len(catalogItems))
	}
	for _, it := range catalogItems {
		if page := read("examples/catalog/" + it.ID + "/index.html"); !strings.Contains(page, it.Name) {
			t.Errorf("exported catalog page %s does not show %q", it.ID, it.Name)
		}
	}
}

func TestRewriteOutsideFencesSkipsCodeBlocks(t *testing.T) {
	t.Parallel()
	in := "See [Start](/get-started) and [Arch](../../../core-ui/ARCHITECTURE.md).\n\n" +
		"```markdown\n[Example](/get-started) and [Repo](../../../core-ui/ARCHITECTURE.md)\n```\n\n" +
		"~~~\n[Tilde](/#anchor)\n~~~\n\n" +
		"    ```indented-not-a-fence\n\n" +
		"```bad`info\n" +
		"After [Home](/) and [Proto](//example.com/x).\n"
	got := string(exportedDocMarkdown([]byte(in)))
	for _, want := range []string{
		"[Start](../get-started)",
		"[Arch](" + repoBlobURL + "core-ui/ARCHITECTURE.md)",
		"[Example](/get-started)",
		"[Repo](../../../core-ui/ARCHITECTURE.md)",
		"[Tilde](/#anchor)",
		"[Home](../)",
		"[Proto](//example.com/x)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("exportedDocMarkdown missing %q in:\n%s", want, got)
		}
	}
	if fullHome := string(rewriteRootRelativeLinks([]byte("[Home](/) [Start](/get-started) [Proto](//example.com/x)"), "", "./")); fullHome != "[Home](./) [Start](get-started) [Proto](//example.com/x)" {
		t.Errorf("rewriteRootRelativeLinks root = %q", fullHome)
	}
}
