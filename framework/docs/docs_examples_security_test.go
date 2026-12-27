package docs

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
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
