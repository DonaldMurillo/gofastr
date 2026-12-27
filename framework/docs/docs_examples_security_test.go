//gofastr:test-reads framework/docs/content/*.md

package docs

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/pagination"
	"github.com/DonaldMurillo/gofastr/framework/sdk"
)

var (
	packageClause     = regexp.MustCompile(`(?m)^package\s+\w+`)
	compileDirective  = regexp.MustCompile("(?s)<!--\\s*gofastr:compile\\s*\r?\n(.*?)-->\\s*\r?\n```go\r?\n(.*?)\r?\n```")
	goFence           = regexp.MustCompile("(?m)^```go\\s*$")
	topLevelFunc      = regexp.MustCompile(`(?m)^func\s`)
	directiveOpener   = regexp.MustCompile(`(?m)^ {0,3}<!--\s*gofastr:compile\b`)
	refererRedirectRe = regexp.MustCompile(`\bhttp\.Redirect\(\s*\w+\s*,\s*\w+\s*,\s*(?:r|req|request|httpReq)\.Referer\(\)\s*,`)
	redCookieWant     = []string{"HttpOnly", "Secure", "SameSite"}
	redCookieHasKey   = map[string]*regexp.Regexp{}
	redCookieEmptyVal = regexp.MustCompile(`\bValue:\s*""`)
	redCookieNegMax   = regexp.MustCompile(`\bMaxAge:\s*-\d`)
)

func init() {
	for _, k := range append([]string{"Value"}, redCookieWant...) {
		redCookieHasKey[k] = regexp.MustCompile(`\b` + k + `\s*:`)
	}
}

type compileSnippet struct {
	doc      string
	baseLine int
	snippet  string
	body     string
}

func splitImports(src string) (imports, rest string) {
	lines := strings.Split(src, "\n")
	start := -1
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "import (") {
			start = i
		}
		break
	}
	if start < 0 {
		return "", src
	}
	for i := start; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == ")" {
			return strings.Join(lines[start:i+1], "\n"), strings.Join(lines[i+1:], "\n")
		}
	}
	return "", src
}

func assemble(directive, code string) string {
	if packageClause.MatchString(code) {
		if strings.Contains(code, "package main") && !strings.Contains(code, "func main(") {
			return code + "\n\nfunc main() {}\n"
		}
		return code
	}
	var extraImports, decls, stmts []string
	for l := range strings.SplitSeq(directive, "\n") {
		switch t := strings.TrimSpace(l); {
		case t == "":
		case strings.HasPrefix(t, "import "):
			extraImports = append(extraImports, t)
		case strings.HasPrefix(t, "stmt:"):
			stmts = append(stmts, strings.TrimSpace(strings.TrimPrefix(t, "stmt:")))
		default:
			decls = append(decls, l)
		}
	}
	imports, rest := splitImports(code)
	var b strings.Builder
	b.WriteString("package main\n\n")
	if imports != "" {
		b.WriteString(imports + "\n\n")
	}
	for _, i := range extraImports {
		b.WriteString(i + "\n")
	}
	b.WriteString("\n")
	for _, d := range decls {
		b.WriteString(d + "\n")
	}
	writeMain := func(prefix string) {
		b.WriteString("\nfunc main() {\n" + prefix)
		for _, s := range stmts {
			b.WriteString("\t" + s + "\n")
		}
		b.WriteString("}\n")
	}
	if topLevelFunc.MatchString(rest) {
		b.WriteString("\n" + rest + "\n")
		if !strings.Contains(rest, "func main(") {
			writeMain("")
		}
		return b.String()
	}
	writeMain(rest + "\n")
	return b.String()
}

func collectCompileSnippets(t *testing.T) ([]compileSnippet, int) {
	t.Helper()
	entries, err := fs.ReadDir(contentFS, "content")
	if err != nil {
		t.Fatalf("read content dir: %v", err)
	}
	var out []compileSnippet
	totalFences := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		body, err := fs.ReadFile(contentFS, "content/"+e.Name())
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		text := string(body)
		totalFences += len(goFence.FindAllString(text, -1))
		for _, m := range compileDirective.FindAllStringSubmatchIndex(text, -1) {
			dir, code := text[m[2]:m[3]], text[m[4]:m[5]]
			out = append(out, compileSnippet{
				doc:      e.Name(),
				baseLine: strings.Count(text[:m[4]], "\n") + 1,
				snippet:  code,
				body:     assemble(dir, code),
			})
		}
	}
	return out, totalFences
}

func repoGoDirective(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "go" {
			return fields[1]
		}
	}
	t.Fatalf("no go directive in %s/go.mod", root)
	return ""
}

func snippetGoSum(t *testing.T, root string) string {
	t.Helper()
	repo, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := os.ReadFile(filepath.Join("testdata", "snippet-go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	return string(repo) + string(pinned)
}

func addedLines(before, after string) []string {
	seen := map[string]bool{}
	for line := range strings.SplitSeq(before, "\n") {
		seen[strings.TrimSpace(line)] = true
	}
	var added []string
	for line := range strings.SplitSeq(after, "\n") {
		if line = strings.TrimSpace(line); line != "" && !seen[line] {
			added = append(added, line)
		}
	}
	return added
}

func TestCompileDirectivesAllMatch(t *testing.T) {
	entries, err := fs.ReadDir(contentFS, "content")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		body, err := fs.ReadFile(contentFS, "content/"+e.Name())
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		if got, want := len(compileDirective.FindAllString(text, -1)), len(directiveOpener.FindAllString(text, -1)); got != want {
			t.Errorf("%s: %d directives, %d match compile gate", e.Name(), want, got)
		}
	}
}

func writeSnippetPackages(t *testing.T, dir string, snippets []compileSnippet) map[string]compileSnippet {
	t.Helper()
	index := make(map[string]compileSnippet, len(snippets))
	for i, s := range snippets {
		pkg := fmt.Sprintf("s%03d", i)
		if err := os.MkdirAll(filepath.Join(dir, pkg), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, pkg, "main.go"), []byte(s.body), 0o644); err != nil {
			t.Fatal(err)
		}
		index[pkg] = s
	}
	return index
}

func TestDocExamplesCompile(t *testing.T) {
	snippets, totalFences := collectCompileSnippets(t)
	t.Logf("compiling %d of %d fenced go blocks", len(snippets), totalFences)
	if len(snippets) == 0 {
		t.Fatal("no gofastr:compile directives found")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gomod := fmt.Sprintf("module docsnippet\n\ngo %s\n\nrequire (\n\tgithub.com/DonaldMurillo/gofastr v0.0.0\n\tgo.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp v1.47.0\n)\n\nreplace github.com/DonaldMurillo/gofastr => %s\n", repoGoDirective(t, root), root)
	seedSum := snippetGoSum(t, root)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.sum"), []byte(seedSum), 0o644); err != nil {
		t.Fatal(err)
	}
	index := writeSnippetPackages(t, dir, snippets)
	cmd := exec.Command("go", "list", "-export", "-f", "{{.ImportPath}}", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = io.Discard, &stderr
	if err := cmd.Run(); err == nil {
		got, err := os.ReadFile(filepath.Join(dir, "go.sum"))
		if err != nil {
			t.Fatal(err)
		}
		if added := addedLines(seedSum, string(got)); len(added) > 0 {
			t.Errorf("snippet module needed sums missing from testdata/snippet-go.sum:\n%s", strings.Join(added, "\n"))
		}
		return
	}
	out := stderr.String()
	t.Errorf("doc examples failed to compile:\n%s", out)
	for pkg, s := range index {
		if strings.Contains(out, pkg+"/") {
			t.Errorf("\n--- %s (%s) ---\n%s", pkg, s.doc, s.body)
		}
	}
}

func TestCompileDirectiveAcceptsCheckoutLineEndings(t *testing.T) {
	source := "<!-- gofastr:compile\n-->\n```go\nprintln(1)\n```"
	for _, nl := range []string{"\n", "\r\n"} {
		matches := compileDirective.FindAllStringSubmatch(strings.ReplaceAll(source, "\n", nl), -1)
		if len(matches) != 1 || strings.TrimSpace(matches[0][2]) != "println(1)" {
			t.Fatalf("compile directive missed %q checkout", nl)
		}
	}
}

func TestDocExamplesPassSecurityRules(t *testing.T) {
	snippets, _ := collectCompileSnippets(t)
	if len(snippets) == 0 {
		t.Fatal("no gofastr:compile directives found")
	}
	dir := t.TempDir()
	index := writeSnippetPackages(t, dir, snippets)
	pass, err := contracts.NewPass(dir, nil)
	if err != nil {
		t.Fatalf("contracts pass: %v", err)
	}
	report, err := contracts.Run(pass, contracts.RunOptions{Analyzers: []string{"security"}})
	if err != nil {
		t.Fatalf("contracts run: %v", err)
	}
	for _, d := range report.Diagnostics {
		s := index[filepath.Dir(d.File)]
		t.Errorf("GATE: doc example fails security — %s %s:%d: %s\n%s", d.RuleID, s.doc, d.Line, d.Message, s.body)
	}
}

func TestDocExamplesNeverRedirectToReferer(t *testing.T) {
	re := regexp.MustCompile(`http\.Redirect\(\s*\w+\s*,\s*\w+\s*,\s*(?:r|req)\.Referer\(\)\s*,`)
	snippets, _ := collectCompileSnippets(t)
	for _, s := range snippets {
		for i, line := range strings.Split(s.snippet, "\n") {
			if re.MatchString(line) {
				t.Errorf("GATE: %s teaches bare Referer redirect (line %d): %q", s.doc, i+1, strings.TrimSpace(line))
			}
		}
	}
}

type redCookieFinding struct {
	line    int
	missing []string
}

func redCookieLiteralLines(lines []string, start int) []string {
	depth := 0
	for j := start; j < len(lines) && j < start+40; j++ {
		depth += strings.Count(lines[j], "{") - strings.Count(lines[j], "}")
		if depth <= 0 {
			return lines[start : j+1]
		}
	}
	return lines[start:]
}

func missingCookieAttrs(body string) []string {
	var missing []string
	for _, k := range redCookieWant {
		if !redCookieHasKey[k].MatchString(body) {
			missing = append(missing, k)
		}
	}
	return missing
}

func redCookieScan(snippet string) []redCookieFinding {
	lines := strings.Split(snippet, "\n")
	var out []redCookieFinding
	for i, line := range lines {
		if !strings.Contains(line, "http.Cookie{") {
			continue
		}
		body := strings.Join(redCookieLiteralLines(lines, i), "\n")
		if !redCookieHasKey["Value"].MatchString(body) || (redCookieEmptyVal.MatchString(body) && redCookieNegMax.MatchString(body)) {
			continue
		}
		if i > 0 && strings.Contains(lines[i-1], "gofastr:allow(GOFASTR1404)") {
			continue
		}
		if missing := missingCookieAttrs(body); len(missing) > 0 {
			out = append(out, redCookieFinding{i + 1, missing})
		}
	}
	return out
}

func TestDocsCookieAttributesTaught(t *testing.T) {
	snippets, _ := collectCompileSnippets(t)
	marked := 0
	for _, s := range snippets {
		if !strings.Contains(s.snippet, "http.Cookie{") {
			continue
		}
		marked++
		for _, f := range redCookieScan(s.snippet) {
			t.Errorf("SECURITY: [docs-cookie-attributes] %s:%d missing %s", s.doc, s.baseLine+f.line-1, strings.Join(f.missing, ", "))
		}
	}
	if marked == 0 {
		t.Fatal("setup broken: no compile-marked snippet contains http.Cookie{")
	}
	for _, ok := range []string{
		"http.SetCookie(w, &http.Cookie{\n Name: \"locale\", Value: lang, Path: \"/\",\n HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,\n})",
		"http.SetCookie(w, &http.Cookie{Name: \"locale\", Value: \"\", MaxAge: -1, Path: \"/\"})",
		"//gofastr:allow(GOFASTR1404) script-readable\nhttp.SetCookie(w, &http.Cookie{Name: \"locale\", Value: lang})",
	} {
		if f := redCookieScan(ok); len(f) != 0 {
			t.Fatalf("setup broken: flagged compliant literal: %+v", f)
		}
	}
	if len(redCookieScan(`http.SetCookie(w, &http.Cookie{Name: "locale", Value: lang})`)) == 0 {
		t.Fatal("setup broken: bare literal not flagged")
	}
}

func refererFindings(snippet string) []int {
	var out []int
	for i, line := range strings.Split(snippet, "\n") {
		if refererRedirectRe.MatchString(line) {
			out = append(out, i+1)
		}
	}
	return out
}

func TestDocsRefererNotTaught(t *testing.T) {
	snippets, _ := collectCompileSnippets(t)
	marked := 0
	for _, s := range snippets {
		if !strings.Contains(s.snippet, "http.Redirect(") {
			continue
		}
		marked++
		for _, line := range refererFindings(s.snippet) {
			t.Errorf("SECURITY: [docs-referer-redirect] %s:%d bare r.Referer() redirect", s.doc, s.baseLine+line-1)
		}
	}
	if marked == 0 {
		t.Fatal("setup broken: no compile-marked snippet contains http.Redirect(")
	}
	for _, ok := range []string{
		`http.Redirect(w, r, safeReferer(r), http.StatusSeeOther)`,
		"if !isSafeRelativePath(ref) {\n ref = \"/\"\n}\nhttp.Redirect(w, r, ref, http.StatusSeeOther)",
		`http.Redirect(w, r, "/locale", http.StatusSeeOther)`,
	} {
		if f := refererFindings(ok); len(f) != 0 {
			t.Fatalf("setup broken: flagged safe redirect: %v", f)
		}
	}
	if len(refererFindings(`http.Redirect(w, r, r.Referer(), http.StatusSeeOther)`)) == 0 {
		t.Fatal("setup broken: bare Referer redirect not flagged")
	}
}

const MinExpectedTopics = 127

func mustGetDoc(t *testing.T, topic string) string {
	t.Helper()
	b, err := Get(topic)
	if err != nil {
		t.Fatalf("Get(%q): %v", topic, err)
	}
	return string(b)
}

func TestContentArchiveMatchesDisk(t *testing.T) {
	diskEntries, err := os.ReadDir("content")
	if err != nil {
		t.Fatalf("read disk content/: %v", err)
	}
	wantFiles := map[string]bool{}
	for _, e := range diskEntries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".md" {
			continue
		}
		wantFiles[e.Name()] = true
		want, err := os.ReadFile(filepath.Join("content", e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		got, err := fs.ReadFile(contentFS, "content/"+e.Name())
		if err != nil {
			t.Fatalf("contentFS missing %s: %v", e.Name(), err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("content/%s differs from content.tar.gz (got %d B, want %d B)", e.Name(), len(got), len(want))
		}
	}
	arcEntries, err := fs.ReadDir(contentFS, "content")
	if err != nil {
		t.Fatalf("read archive content/: %v", err)
	}
	for _, e := range arcEntries {
		if !wantFiles[e.Name()] {
			t.Errorf("content.tar.gz has extra file content/%s", e.Name())
		}
	}
}

func TestDotenvExamplesLoad(t *testing.T) {
	body := mustGetDoc(t, "dotenv")
	fences := regexp.MustCompile("(?ms)^```([^\\n]*)\\n(.*?)^```[ \\t]*$")
	var examples []string
	for _, block := range fences.FindAllStringSubmatch(body, -1) {
		if block[1] == "" || block[1] == "dotenv" {
			examples = append(examples, block[2])
		}
	}
	want := []map[string]string{
		{"FOO": "bar", "QUOTED": "hello world", "LITERAL": `hello\nworld`, "PORT": "8080", "PATH_TPL": "/home/example/bin", "ESCAPED": "${not expanded}"},
		{"PW": "a${b}c", "DSN": "postgres://u:a${b}c@h/db"},
	}
	if len(examples) != len(want) {
		t.Fatalf("found %d dotenv example blocks, want %d", len(examples), len(want))
	}
	t.Setenv("HOME", "/home/example")
	t.Setenv("PW", "")
	_ = os.Unsetenv("PW")
	for i, example := range examples {
		t.Run("example", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".env")
			if err := os.WriteFile(path, []byte(example), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := dotenv.Load(path)
			if err != nil || !maps.Equal(got, want[i]) {
				t.Errorf("loaded = %q (%v), want %q", got, err, want[i])
			}
		})
	}
}

func TestTwoFASecretCompatibilityGuidance(t *testing.T) {
	body := mustGetDoc(t, "auth")
	for _, required := range []string{"uppercase base32", "Lowercase-base32", "fail closed", "re-enrollment"} {
		if !strings.Contains(body, required) {
			t.Errorf("2FA compatibility guidance omits %q", required)
		}
	}
}

func TestEmbedManifestFloor(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(topics) < MinExpectedTopics {
		t.Errorf("docs count regressed: %d < %d", len(topics), MinExpectedTopics)
	}
}

func TestListNonEmpty(t *testing.T) {
	topics, err := List()
	if err != nil || len(topics) == 0 {
		t.Fatalf("List() failed or empty: %d, %v", len(topics), err)
	}
	for _, top := range topics {
		if top.Name == "" || top.Title == "" {
			t.Errorf("topic missing name or title: %+v", top)
		}
	}
}

func TestGetKnownTopic(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(topics) == 0 {
		t.Skip("no topics in embed")
	}
	if len(mustGetDoc(t, topics[0].Name)) == 0 {
		t.Error("Get returned empty body")
	}
}

func TestGetUnknownTopic(t *testing.T) {
	if _, err := Get("definitely-not-a-real-topic-xyzzy"); err == nil {
		t.Error("Get should error for unknown topic")
	}
}

func TestGetRejectsPathTraversal(t *testing.T) {
	for _, bad := range []string{"../../../etc/passwd", "some/sub/path", "with.dot", `win\\path`} {
		if _, err := Get(bad); err == nil {
			t.Errorf("Get(%q) should error", bad)
		}
	}
}

func TestSearchFindsKnownTerm(t *testing.T) {
	hits, err := Search("entity")
	if err != nil || len(hits) == 0 {
		t.Fatalf("Search(entity): %d hits, %v", len(hits), err)
	}
	for _, h := range hits {
		if !strings.Contains(strings.ToLower(h.Excerpt), "entity") {
			t.Errorf("hit excerpt missing term: %+v", h)
		}
	}
}

var commonMistakesExempt = map[string]string{
	"README":               "docs index page",
	"overview":             "docs map",
	"philosophy":           "essay",
	"get-started":          "step-by-step tutorial",
	"perf-results":         "benchmark data artifact",
	"harness-architecture": "architecture contract",
}

func hasHeading(body, heading string) bool {
	for ln := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), heading) {
			return true
		}
	}
	return false
}

func TestGuideDocsEndWithCommonMistakes(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]bool, len(topics))
	for _, top := range topics {
		byName[top.Name] = true
		if _, ok := commonMistakesExempt[top.Name]; ok {
			continue
		}
		if !hasHeading(mustGetDoc(t, top.Name), "## Common mistakes") {
			t.Errorf("content/%s.md lacks ## Common mistakes", top.Name)
		}
	}
	for name := range commonMistakesExempt {
		if !byName[name] {
			t.Errorf("commonMistakesExempt names non-existent doc %q", name)
		}
	}
}

func TestUICapabilityMapSearchVocabulary(t *testing.T) {
	for _, term := range []string{
		"optimistic", "realtime", "live dashboard", "reactive state",
		"rollback", "reconciliation", "client state", "live updates",
		"event stream", "mutation", "derived state", "cache invalidation",
		"server-driven UI",
	} {
		hits, err := Search(term)
		if err != nil {
			t.Fatalf("Search(%q): %v", term, err)
		}
		if !slices.ContainsFunc(hits, func(h SearchHit) bool {
			return h.Topic == "ui-capability-map" || h.Topic == "optimistic-ui"
		}) {
			t.Errorf("Search(%q) did not route to ui-capability-map or optimistic-ui: %+v", term, hits)
		}
	}
}

func TestUICapabilityMapLinksResolve(t *testing.T) {
	body := mustGetDoc(t, "ui-capability-map")
	for _, required := range []string{
		"CRUD/admin", "Optimistic mutations", "Live dashboards", "Master/detail",
		"Sortable lists and Kanban", "Notifications, progress, and activity feeds",
		"Server-authoritative reactive SaaS", "Static/exportable UI",
		"SPA integration", "canvas/media editors", "offline-first CRDT",
	} {
		if !strings.Contains(body, required) {
			t.Errorf("ui-capability-map missing %q", required)
		}
	}
	linkRE := regexp.MustCompile(`\[[^\]]+\]\(([^)]+)\)`)
	for _, match := range linkRE.FindAllStringSubmatch(body, -1) {
		target, _, _ := strings.Cut(strings.Split(match[1], "#")[0], "?")
		switch {
		case strings.HasSuffix(target, ".md") && !strings.HasPrefix(target, "../../../examples/"):
			if _, err := Get(strings.TrimSuffix(filepath.Base(target), ".md")); err != nil {
				t.Errorf("mapped primary doc %q does not resolve: %v", target, err)
			}
		case strings.HasPrefix(target, "../../../examples/"):
			if _, err := os.Stat(filepath.Clean(filepath.Join("content", filepath.FromSlash(target)))); err != nil {
				t.Errorf("mapped example %q does not resolve: %v", target, err)
			}
		}
	}
}

func TestUICompositionRecipeGalleryProofsResolve(t *testing.T) {
	body := mustGetDoc(t, "ui-composition-recipes")
	if got := strings.Count(body, "**Live proof:**"); got != 5 {
		t.Fatalf("composition recipes have %d live proofs, want 5", got)
	}
	components, err := os.ReadFile(filepath.Join("..", "gallery", "catalog.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range regexp.MustCompile(`\]\(/components/([a-z0-9-]+)\)`).FindAllStringSubmatch(body, -1) {
		if !strings.Contains(string(components), `{"`+match[1]+`",`) {
			t.Errorf("recipe gallery route /components/%s has no catalog entry", match[1])
		}
	}
	mainBody, err := os.ReadFile(filepath.Join("..", "..", "examples", "site", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range regexp.MustCompile(`\]\((/examples/[a-z0-9-]+)\)`).FindAllStringSubmatch(body, -1) {
		if !strings.Contains(string(mainBody), `"`+match[1]+`"`) {
			t.Errorf("recipe example route %s is not registered", match[1])
		}
	}
}

func TestSearchWithLimit(t *testing.T) {
	if hits, _ := SearchWithLimit("entity", 5); len(hits) > 5 {
		t.Errorf("SearchWithLimit returned %d hits, want <= 5", len(hits))
	}
}

func TestDevLoopDocsLeadWithGofastrDev(t *testing.T) {
	for _, topic := range []string{"ui-getting-started", "tutorial-app-spec", "project-structure"} {
		body := mustGetDoc(t, topic)
		dev, run := strings.Index(body, "gofastr dev"), strings.Index(body, "go run ")
		if dev < 0 || (run >= 0 && run < dev) {
			t.Errorf("%s: dev=%d run=%d; gofastr dev must lead", topic, dev, run)
		}
	}
}

func TestExcerptAround(t *testing.T) {
	long := strings.Repeat("a", 40) + "NEEDLE" + strings.Repeat("b", 40)
	for _, c := range []struct {
		name, line, needle string
		cap                int
		want               string
	}{
		{"short line", "a needle here", "needle", 80, "a needle here"},
		{"middle cut", long, "needle", 16, "…aaaaaaaaNEEDLEbbbbbbbb…"},
		{"start shift", "NEEDLE" + strings.Repeat("c", 30), "needle", 10, "NEEDLEcccccccccc…"},
		{"end shift", strings.Repeat("d", 30) + "NEEDLE", "needle", 10, "…ddddddddddNEEDLE"},
		{"wide cap", "xNEEDLEy", "needle", 7, "xNEEDLEy"},
	} {
		if got := excerptAround(c.line, strings.ToLower(c.line), c.needle, c.cap); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestExcerptAroundCutsWholeRunesAroundTheMatch(t *testing.T) {
	for _, c := range []struct{ name, line string }{
		{"two-byte runes", "a" + strings.Repeat("é", 150) + "NEEDLE" + strings.Repeat("é", 150)},
		{"three-byte runes", strings.Repeat("—", 101) + "x NEEDLE y" + strings.Repeat("→", 99)},
		{"lowering lengthens", strings.Repeat("İ", 200) + "NEEDLE" + strings.Repeat("b", 300)},
	} {
		for cut := 20; cut <= 240; cut += 37 {
			got := excerptAround(c.line, strings.ToLower(c.line), "needle", cut)
			if !utf8.ValidString(got) || !strings.Contains(got, "NEEDLE") {
				t.Errorf("%s cap %d: invalid or missing match: %q", c.name, cut, got)
			}
		}
	}
}

func TestSearchRanksRelevantTopicsFirst(t *testing.T) {
	for _, term := range []string{"sidebar", "outlet", "breadcrumbs", "table of contents", "header and footer"} {
		hits, err := Search(term)
		if err != nil || len(hits) == 0 {
			t.Fatalf("Search(%q): %d hits, %v", term, len(hits), err)
		}
		if first := hits[0].Topic; first != "layouts" && first != "ui-composition-recipes" {
			t.Errorf("Search(%q) ranks %q first, want layouts or ui-composition-recipes", term, first)
		}
	}
}

func TestSearchKeepsLineOrderWithinTopic(t *testing.T) {
	hits, err := Search("outlet")
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	lastTopic, lastLine := "", 0
	for _, h := range hits {
		if h.Topic == lastTopic && h.Line <= lastLine {
			t.Fatalf("hits out of line order inside %q: L%d after L%d", h.Topic, h.Line, lastLine)
		}
		lastTopic, lastLine = h.Topic, h.Line
	}
}

func TestScanTopicSkipsFencedHashLines(t *testing.T) {
	body := "# Title\n\n## Setup\n\n```yaml\n# needle comment\nkey: needle\n```\n\n~~~sh\n# needle again\n~~~\n\nneedle after\n"
	score, hits := scanTopic("t", []byte(body), "needle")
	if score.headings != 0 {
		t.Errorf("fenced comments counted as %d heading matches", score.headings)
	}
	wantLines := []int{6, 7, 11, 14}
	if len(hits) != len(wantLines) {
		t.Fatalf("got %d hits, want %d", len(hits), len(wantLines))
	}
	for i, h := range hits {
		if h.Line != wantLines[i] || h.Heading != "Setup" {
			t.Errorf("hit %d = L%d under %q, want L%d under Setup", i, h.Line, h.Heading, wantLines[i])
		}
	}
}

func TestExtractTitleSkipsFences(t *testing.T) {
	if got := extractTitle([]byte("```sh\n# not a title\n```\n# Real title\n"), "fallback"); got != "Real title" {
		t.Errorf("extractTitle = %q, want Real title", got)
	}
}

func TestSearchShortTermIsAnError(t *testing.T) {
	for _, term := range []string{"", "a", "ab"} {
		if _, err := Search(term); err == nil {
			t.Errorf("Search(%q) returned no error", term)
		}
	}
	if _, err := Search("abc"); err != nil {
		t.Errorf("three-character term refused: %v", err)
	}
}

func TestExtractSummaryIsTheFirstParagraph(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"wrapped paragraph":     {"# Title\n\nGoFastr is SSR-first: every page is rendered\non first paint, and interactivity is server-driven.\n\nSecond paragraph.\n", "GoFastr is SSR-first: every page is rendered on first paint, and interactivity is server-driven."},
		"leading fence":         {"# CLI\n\n```bash\ngo install example@latest\n```\n\nWithout a Go toolchain, use\nthe install script.\n", "Without a Go toolchain, use the install script."},
		"leading comment block": {"# Contract\n\n<!--\n  SYNC NOTE: internal.\n  more\n-->\n\nThe runtime contract.\n", "The runtime contract."},
		"one-line comment":      {"# T\n<!-- gofastr:compile -->\nProse here.\n", "Prose here."},
		"blockquote":            {"# T\n\n> **Careful.** Per-user data\n> needs an owner field.\n\nBody.\n", "**Careful.** Per-user data needs an owner field."},
		"paragraph ends fence":  {"# T\n\nInstall it:\n```sh\nx\n```\n", "Install it:"},
		"no prose":              {"# T\n\n```go\nx\n```\n", ""},
	} {
		if got := extractSummary([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: summary %q, want %q", name, got, tc.want)
		}
	}
}

func TestExtractSummaryCutsOnARune(t *testing.T) {
	got := extractSummary([]byte("# T\n\n" + strings.Repeat("a", 199) + "é and more text\n"))
	if !utf8.ValidString(got) || got != strings.Repeat("a", 199)+"…" {
		t.Fatalf("summary = %q", got)
	}
}

func TestShippedSummariesAreProse(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	for _, tp := range topics {
		for _, bad := range []string{"```", "~~~", "<!--", "SYNC NOTE", ">"} {
			if strings.HasPrefix(tp.Summary, bad) {
				t.Errorf("topic %s summarizes as %q", tp.Name, tp.Summary)
			}
		}
	}
}

func TestSweepRelevanceTiers(t *testing.T) {
	for _, c := range []struct {
		name          string
		better, worse topicScore
	}{
		{"title beats lede", topicScore{name: "z", title: true}, topicScore{name: "a", lede: 9, headings: 9, body: 9}},
		{"lede beats headings", topicScore{name: "z", lede: 1}, topicScore{name: "a", headings: 9, body: 9}},
		{"headings beat body", topicScore{name: "z", headings: 1}, topicScore{name: "a", body: 9}},
		{"more body wins", topicScore{name: "z", body: 2}, topicScore{name: "a", body: 1}},
		{"name breaks tie", topicScore{name: "a", body: 1}, topicScore{name: "b", body: 1}},
	} {
		if !c.better.moreRelevant(c.worse) || c.worse.moreRelevant(c.better) {
			t.Errorf("%s: ranking is not strict", c.name)
		}
	}
}

func TestSweepListIsSortedByName(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.IsSortedFunc(topics, func(a, b Topic) int { return strings.Compare(a.Name, b.Name) }) {
		t.Fatal("List is not sorted by Name")
	}
}

func TestSweepDefaultHitCapIsFifty(t *testing.T) {
	for _, limit := range []int{0, -1} {
		if hits, err := SearchWithLimit("the", limit); err != nil || len(hits) != 50 {
			t.Errorf("SearchWithLimit(the, %d) = %d hits, %v; want 50", limit, len(hits), err)
		}
	}
	if hits, _ := Search("the"); len(hits) != 50 {
		t.Errorf("Search(the) = %d hits, want 50", len(hits))
	}
}

func TestSweepGetRefusesMalformedNamesBeforeReading(t *testing.T) {
	for name, want := range map[string]string{
		"": "name required", "overview.md": "invalid topic name", "sub/x": "invalid topic name", `sub\x`: "invalid topic name",
	} {
		if _, err := Get(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Get(%q) = %v, want %q", name, err, want)
		}
	}
}

func TestEveryRuleDocTopicExists(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	known := make(map[string]bool, len(topics))
	for _, top := range topics {
		known[top.Name] = true
	}
	for _, r := range contracts.AllRules() {
		if r.Doc == "" || !known[r.Doc] {
			t.Errorf("%s points at missing doc topic %q", r.ID, r.Doc)
		}
	}
}

func readDoc(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("content", name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

func readRepo(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

func sectionAfter(t *testing.T, doc, anchor string, window int) string {
	t.Helper()
	i := strings.Index(doc, anchor)
	if i < 0 {
		t.Fatalf("%q anchor not found in doc", anchor)
	}
	return doc[i:min(i+window, len(doc))]
}

func TestAccessLogKeepsDefaultMiddleware(t *testing.T) {
	doc := mustGetDoc(t, "log")
	if strings.Contains(doc, "WithoutDefaultMiddleware()") || strings.Contains(doc, "middleware.LoggingFn(app.Logger)") {
		t.Fatal("log docs recommend disabling default middleware for a nonexistent duplicate access entry")
	}
}

func TestConfirmPageExampleEscapes(t *testing.T) {
	section := sectionAfter(t, readDoc(t, "auth.md"), "To draw them some other way, implement `auth.Pages`", 2500)
	for _, bad := range []struct{ value, pattern string }{
		{"Email", `render.HTML("<p>Continue as "+d.Email+"?</p>")`},
		{"Token", "`+d.Token+`"},
	} {
		if strings.Contains(section, bad.pattern) {
			t.Fatalf("auth.md concatenates ConfirmPageData.%s into trusted render.HTML", bad.value)
		}
	}
}

func TestCronDocumentsDefaultErrorLog(t *testing.T) {
	doc := mustGetDoc(t, "cron")
	if strings.Contains(doc, "otherwise dropped") || !strings.Contains(doc, "otherwise logged to `slog.Default()`") {
		t.Fatal("cron docs must describe the default error logger")
	}
}

func TestCursorDocNamesBothDefaults(t *testing.T) {
	doc := strings.Join(strings.Fields(mustGetDoc(t, "cursor-pagination")), " ")
	listDefault, listMax := crud.ListLimits(0)
	for _, want := range []string{
		fmt.Sprintf("default to %d rows", listDefault),
		fmt.Sprintf("(%d when unset", listMax),
		fmt.Sprintf("`pagination.DefaultPageSize` is %d", pagination.DefaultPageSize),
		fmt.Sprintf("`pagination.MaxPageSize = %d`", pagination.MaxPageSize),
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("cursor-pagination.md does not say %q", want)
		}
	}
	if strings.Contains(doc, "DefaultPageSize = 20") {
		t.Error("cursor-pagination.md still calls DefaultPageSize 20")
	}
}

func TestDocsAvoidKnownWrongAPIs(t *testing.T) {
	banned := []struct{ bad, fix string }{
		{"app.Router.", "use app.Router().Method(...)"},
		{"Router.With(", "wrap handler: RequirePermission(perm)(h)"},
		{".HasRole(", "use slices.Contains(u.GetRoles(), role)"},
		{"Registry.Names()", "range over Registry.All()"},
		{`sched.Every("`, "use Register(CronJob{Spec: ...})"},
		{"migrate diff", "use migrate generate <name>"},
	}
	entries, err := fs.ReadDir(contentFS, "content")
	if err != nil {
		t.Fatalf("read content dir: %v", err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		body, err := fs.ReadFile(contentFS, "content/"+e.Name())
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		for _, b := range banned {
			if strings.Contains(string(body), b.bad) {
				t.Errorf("%s contains known-wrong doc API %q — %s", e.Name(), b.bad, b.fix)
			}
		}
	}
}

func TestHealthDocsNameRootMiddleware(t *testing.T) {
	text := mustGetDoc(t, "health-checks")
	if strings.Contains(text, "sit ahead of") || strings.Contains(text, "mount\n  these endpoints before") || !strings.Contains(text, "root middleware chain") || !strings.Contains(text, "route groups") {
		t.Fatal("health probes run through root middleware")
	}
}

func TestMacSandboxDocumentsReadGaps(t *testing.T) {
	doc := mustGetDoc(t, "process-modules")
	for _, gap := range []string{"P2 (host secrets in temporary directories)", "P5 (host files such as `/etc/passwd`)"} {
		if !strings.Contains(doc, gap) {
			t.Errorf("macOS sandbox gaps omit %s", gap)
		}
	}
}

func TestMigrationsDocumentVarcharWidths(t *testing.T) {
	doc := mustGetDoc(t, "migrations")
	if strings.Contains(doc, "but NOT\nsize/precision changes") || !strings.Contains(doc, "compares character widths on Postgres") {
		t.Fatal("migrations must describe Postgres character-width detection separately")
	}
}

func TestOwnerDocsRequireExtractor(t *testing.T) {
	doc := mustGetDoc(t, "entity-declarations")
	for _, stale := range []string{"`OwnerField` is inert", "Without a registered extractor the field is inert"} {
		if strings.Contains(doc, stale) {
			t.Fatalf("owner docs incorrectly promise fail-open behavior: %s", stale)
		}
	}
	if strings.Count(doc, "401 until an owner extractor is registered") != 2 {
		t.Fatal("both owner passages must document fail-closed 401")
	}
}

func TestQueueDocumentsMemoryDeadLetterBrowsing(t *testing.T) {
	if !strings.Contains(mustGetDoc(t, "queue"), "| `Browsable` | Yes (dead-letter only) | Yes | Yes (dead-letter only) |") {
		t.Fatal("queue capability table must mark both MemoryQueue and RedisQueue as dead-letter-only")
	}
}

func TestAuthConfirmPageDocRendersCSRFField(t *testing.T) {
	if !strings.Contains(sectionAfter(t, readDoc(t, "auth.md"), "To draw them some other way, implement `auth.Pages`", 2500), "CSRFField") {
		t.Error("auth.md auth.Pages example missing CSRFField")
	}
}

func TestAuthCrossSiteGuardDocCoversTextPlain(t *testing.T) {
	if !strings.Contains(sectionAfter(t, readDoc(t, "auth.md"), "carry their own cross-site guard", 900), "text/plain") {
		t.Error("auth.md cross-site guard section omits text/plain")
	}
}

func TestAPIVersioningDocNamesRowIsolation(t *testing.T) {
	doc := readDoc(t, "api-versioning.md")
	if strings.Contains(doc, "four structural invariants") {
		t.Error(`api-versioning.md still says "four structural invariants"`)
	}
	for _, want := range []string{"MultiTenant", "OwnerField", "SoftDelete"} {
		if !strings.Contains(doc, want) {
			t.Errorf("api-versioning.md missing %s", want)
		}
	}
}

func TestRedirectDocCoversPatternOverExactScreen(t *testing.T) {
	section := sectionAfter(t, readDoc(t, "ui-getting-started.md"), "Because redirects are consulted", 900)
	if !strings.Contains(section, "exact screen") && !strings.Contains(section, "literal path") {
		t.Errorf("ui-getting-started.md limits overlap panic to dynamic screens:\n%s", strings.TrimSpace(section))
	}
}

func TestSSEBrokerPrincipalDocumented(t *testing.T) {
	doc := readDoc(t, "live-dashboards.md")
	if !strings.Contains(doc, "SSEBrokerConfig") || !strings.Contains(doc, "Principal") {
		t.Error("live-dashboards.md missing SSEBrokerConfig or Principal")
	}
}

func TestSecurityDocStaticExportCSPCaveat(t *testing.T) {
	if !strings.Contains(sectionAfter(t, readDoc(t, "security.md"), "### Static exports", 900), "frame-ancestors") {
		t.Error("security.md Static exports section omits frame-ancestors caveat")
	}
}

func TestSecurityDocNoQueryCarvesOutTypedAPI(t *testing.T) {
	section := sectionAfter(t, readDoc(t, "security.md"), "NoQuery", 1200)
	if strings.Contains(section, "every query surface refuses it") || !strings.Contains(section, "TypedQuery") {
		t.Error("security.md NoQuery section must carve out TypedQuery")
	}
}

func TestCoreUIArchitectureDocumentsTrustedRenderers(t *testing.T) {
	section := sectionAfter(t, readDoc(t, "runtime-contract.md"), "core-ui/noderender", 1200)
	for _, want := range []string{"RenderTrustedNode", "RenderTrustedKind", "data-island", "data-action"} {
		if !strings.Contains(section, want) {
			t.Errorf("runtime-contract.md noderender bullet missing %s", want)
		}
	}
}

func TestHooksDocReadSurfacesIncludeTypedQuery(t *testing.T) {
	if !strings.Contains(sectionAfter(t, readDoc(t, "hooks-and-transactions.md"), "In-process reads", 600), "Find") {
		t.Error("hooks-and-transactions.md omits TypedQuery.Find/First")
	}
}

func TestStaticExportDocsNameMarkdownIndex(t *testing.T) {
	_, assets, found := strings.Cut(mustGetDoc(t, "static-export"), "**Assets & metadata:**")
	assets, _, _ = strings.Cut(assets, "\n")
	if !found || !strings.Contains(assets, "`/llm-pages.md`") || strings.Contains(assets, "`/llms.txt`") {
		t.Fatalf("generated asset list must name /llm-pages.md: %s", assets)
	}
}

func TestSDKStaticExportStagesDownloadURLs(t *testing.T) {
	doc := readDoc(t, "sdk.md")
	_, recipe, found := strings.Cut(sectionAfter(t, doc, "### Static export", 2000), "```sh\n")
	if !found {
		t.Fatal("static export needs a staging recipe")
	}
	recipe, _, _ = strings.Cut(recipe, "```")
	if !strings.Contains(doc, `"/docs/api/sdk": os.DirFS("gen/sdk/export")`) {
		t.Error("static builder must mount staged files under /docs/api/sdk")
	}
	t.Run("staging recipe", func(t *testing.T) { runSDKStagingRecipe(t, recipe) })
}

func runSDKStagingRecipe(t *testing.T, recipe string) {
	t.Helper()
	shell, err := exec.LookPath("sh")
	if errors.Is(err, exec.ErrNotFound) {
		t.Skip("staging recipe requires sh")
	}
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	dist := filepath.Join(root, "gen/sdk/dist")
	if err := os.MkdirAll(dist, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.zip": sdk.GoArtifact, sdk.JSArtifact: sdk.JSArtifact,
		sdk.JSTypesArtifact: sdk.JSTypesArtifact, sdk.ManifestFile: sdk.ManifestFile,
	}
	for _, source := range files {
		if err := os.WriteFile(filepath.Join(dist, source), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(shell, "-eu", "-c", recipe)
	cmd.Dir = root
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("static SDK staging failed: %v\n%s", err, output)
	}
	for public, source := range files {
		if got, err := os.ReadFile(filepath.Join(root, "gen/sdk/export", public)); err != nil || string(got) != source {
			t.Errorf("staged %s = %q (%v), want %s", public, got, err, source)
		}
	}
}

func TestSDKDriftDocsDescribeMountLifetimeAndSchemaVersion(t *testing.T) {
	drift := strings.Join(strings.Fields(sectionAfter(t, readDoc(t, "sdk.md"), "### Drift detection", 800)), " ")
	for _, want := range []string{"first check per mount", "redeploy or remount", "`schemaVersion`", "`gofastrVersion`"} {
		if !strings.Contains(drift, want) {
			t.Errorf("SDK drift docs lack %q", want)
		}
	}
}

func TestAuthDocHashingClaimsMatchCode(t *testing.T) {
	doc := readDoc(t, "auth.md")
	if strings.Contains(doc, "framework/auth`") {
		t.Error("auth.md references nonexistent framework/auth package")
	}
	if strings.Contains(doc, "argon2") && !strings.Contains(readRepo(t, "battery/auth/password.go"), "Argon2Hasher") {
		t.Error("auth.md mentions argon2 without Argon2Hasher in battery/auth/password.go")
	}
	if _, err := os.Stat(filepath.Join("..", "auth")); err == nil {
		t.Error("framework/auth package exists; update gate and auth.md")
	}
}

func TestSecurityDocCORSAndTracingMatchCode(t *testing.T) {
	doc := readDoc(t, "security.md")
	for _, phantom := range []string{"AllowCredentials", "gofastr export", "Tracing(TracingConfig)"} {
		if strings.Contains(doc, phantom) {
			t.Errorf("security.md references nonexistent %q", phantom)
		}
	}
	if strings.Contains(readRepo(t, "core/middleware/cors.go"), "AllowCredentials") {
		t.Error("CORSConfig grew AllowCredentials; re-check gate")
	}
}

func TestSecurityDocUseDoesNotDisableDefaults(t *testing.T) {
	section := sectionAfter(t, readDoc(t, "security.md"), "WithoutDefaultMiddleware()", 400)
	if strings.Contains(section, "app.Use(...)` before") && strings.Contains(section, "disables it") {
		t.Error("security.md claims app.Use disables default chain")
	}
}

func TestNotificationsDocFromOverrideRejected(t *testing.T) {
	code := readRepo(t, "battery/notify/email_channel.go")
	if !strings.Contains(code, `r.Extra["from"]`) || !strings.Contains(code, "not allowed") {
		t.Fatal("email_channel.go no longer rejects Extra[\"from\"]")
	}
	if !strings.Contains(sectionAfter(t, readDoc(t, "notifications.md"), `Extra["from"]`, 120), "rejected") {
		t.Error("notifications.md must state Extra[\"from\"] is rejected")
	}
}

func TestAgentReadyDocDoesNotHonorForwardedHost(t *testing.T) {
	if !declaresTest(t, filepath.Join("..", "..", "framework"), "TestSweepAgentsWellKnownIgnoresForwardedHost") {
		t.Fatal("the test pinning wellknown.go's X-Forwarded-Host policy is gone")
	}
	if !strings.Contains(strings.Join(strings.Fields(readDoc(t, "agent-ready.md")), " "), "X-Forwarded-Host` is deliberately **not**") {
		t.Error("agent-ready.md must state X-Forwarded-Host is not honored")
	}
}

func TestMigrationsDocNamesRealSeedLedger(t *testing.T) {
	if strings.Contains(readDoc(t, "migrations.md"), "`seed_ledger`") {
		t.Error("migrations.md names seed_ledger instead of _gofastr_seeded")
	}
}

func TestDocIndexHasNoAgentArtifacts(t *testing.T) {
	doc := readDoc(t, "README.md")
	for _, tell := range []string{"created by", "queue agent", "(page created"} {
		if strings.Contains(doc, tell) {
			t.Errorf("content/README.md embeds AI-authoring artifact %q", tell)
		}
	}
}

func TestWidgetsDocDoesNotTeachDeletedBuilderAPI(t *testing.T) {
	doc := readDoc(t, "widgets.md")
	for _, gone := range []string{"RPCWithSignal", "BootstrapMode", "Definition.Bootstrap"} {
		if strings.Contains(doc, gone) {
			t.Errorf("widgets.md still teaches deleted %q", gone)
		}
	}
	if strings.Contains(readRepo(t, "core-ui/widget/widget.go"), "func (b *Builder) RPCWithSignal") {
		t.Error("RPCWithSignal is back; restore widgets.md")
	}
}

func TestPresenceDocsUseTheSetters(t *testing.T) {
	for _, name := range []string{"presence.md", "live-dashboards.md"} {
		doc := readDoc(t, name)
		for _, assignment := range []string{"AuthorizeTopic = func", "OnPresenceChange = func"} {
			if strings.Contains(doc, assignment) {
				t.Errorf("%s assigns to removed field %q", name, assignment)
			}
		}
	}
	mgr := readRepo(t, "core-ui/island/manager.go")
	for _, setter := range []string{"func (m *Manager) SetAuthorizeTopic", "func (m *Manager) SetOnPresenceChange"} {
		if !strings.Contains(mgr, setter) {
			t.Errorf("missing %s", setter)
		}
	}
}

func TestSemanticDocStatesTheAuthRequirement(t *testing.T) {
	doc := readDoc(t, "semantic-search.md")
	for _, want := range []string{"WithAuthToken", "bearer token"} {
		if !strings.Contains(doc, want) {
			t.Errorf("semantic-search.md omits %q", want)
		}
	}
	if !strings.Contains(readRepo(t, "battery/semantic/routes.go"), `writeErr(w, r, http.StatusUnauthorized, handler.ReasonAuthenticationRequired)`) {
		t.Error("semantic fail-closed path changed")
	}
}

func TestQueueDocDocumentsTheEmptySentinel(t *testing.T) {
	if !strings.Contains(readDoc(t, "queue.md"), "ErrRedisEmpty") {
		t.Error("queue.md omits ErrRedisEmpty")
	}
	if !strings.Contains(readRepo(t, "battery/queue/redis.go"), "ErrRedisEmpty") {
		t.Error("ErrRedisEmpty gone from battery/queue")
	}
}

func TestIsolationDocNamesTheRealConfigFile(t *testing.T) {
	if !strings.Contains(readDoc(t, "isolation.md"), "`gofastr.settings.yml`") {
		t.Error("isolation.md omits gofastr.settings.yml")
	}
	if !strings.Contains(readRepo(t, "core/settings/settings.go"), `FileName = "gofastr.settings.yml"`) {
		t.Error("settings filename changed")
	}
}

func TestQueryDSLDocUsesGroupedCursorPath(t *testing.T) {
	doc := readDoc(t, "query-dsl.md")
	if strings.Contains(doc, "EntityConfig.CursorFields") || !strings.Contains(doc, "EntityConfig.Pagination.CursorFields") {
		t.Error("query-dsl.md must use EntityConfig.Pagination.CursorFields")
	}
	if !strings.Contains(readRepo(t, "framework/entity/entity.go"), "CursorFields []string") {
		t.Error("PaginationConfig lost CursorFields")
	}
}

func TestDeployDocDotenvLoadIsUnconditional(t *testing.T) {
	doc := strings.Join(strings.Fields(readDoc(t, "deploy.md")), " ")
	for _, stale := range []string{"auto-loaded in development", "`.env.<APP_ENV>` in development"} {
		if strings.Contains(doc, stale) {
			t.Errorf("deploy.md still says %q", stale)
		}
	}
	for _, want := range []string{"every environment", "GOFASTR_DOTENV=off"} {
		if !strings.Contains(doc, want) {
			t.Errorf("deploy.md lacks %q", want)
		}
	}
	if !strings.Contains(readRepo(t, "framework/app.go"), `os.Getenv("GOFASTR_DOTENV") != "off"`) {
		t.Error("NewApp dotenv gate changed")
	}
}

func TestDeployDocNamesReleaseEnvironment(t *testing.T) {
	doc := readDoc(t, "deploy.md")
	if !strings.Contains(doc, "`/opt/<name>/current/env`") || !strings.Contains(doc, "`/opt/<name>/releases/<UTC-time>/env`") {
		t.Error("deploy.md must name release and current env paths")
	}
	if strings.Contains(doc, "`/etc/<name>/env` from `--env-file`") {
		t.Error("deploy.md still references legacy /etc/<name>/env destination")
	}
}

func TestAccessControlDocUsesTheRealWildcardPath(t *testing.T) {
	if strings.Contains(readDoc(t, "access-control.md"), "framework.Wildcard") {
		t.Error("access-control.md uses nonexistent framework.Wildcard")
	}
	if strings.Contains(readRepo(t, "framework/reexports_access.go"), "Wildcard") {
		t.Error("Wildcard is now re-exported on framework facade")
	}
}
