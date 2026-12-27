package docs

//gofastr:test-reads framework/headless/rail.js
//gofastr:test-reads core-ui/runtime/src/popover.js
//gofastr:test-reads framework/headless/*.js
//gofastr:test-reads /ROADMAP.md battery/semantic/README.md
//gofastr:test-reads *.go
//gofastr:test-reads /cmd/gofastr/main.go

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	attrToken       = regexp.MustCompile(`data-[a-z0-9]+(?:-[a-z0-9]+)*(?:-?\*)?`)
	attrFirstCell   = regexp.MustCompile(`^\| ((?:\\.|[^|\\])*)\|`)
	singleBraceFill = regexp.MustCompile(`(?:^|[^{/$])\{([a-z][A-Za-z0-9_]*)\}(?:[^}]|$)`)
	printfFill      = regexp.MustCompile(`%[sdvq]`)
	nonAnchorChar   = regexp.MustCompile(`[^\pL\pN\s_-]`)
	headingLineRE   = regexp.MustCompile(`^\s{0,3}#{1,6}\s+(.+?)\s*#*\s*$`)
	linkTargetRE    = regexp.MustCompile(`\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	inlineCodeRE    = regexp.MustCompile("`[^`]*`")
	symbolRef       = regexp.MustCompile("`([a-z][a-z0-9]*)\\.([A-Z][A-Za-z0-9]*(?:\\.[A-Z][A-Za-z0-9]*)?)`")
)

func attrCell(line string) string {
	if !strings.HasPrefix(line, "| `data-") {
		return ""
	}
	if m := attrFirstCell.FindStringSubmatch(line); m != nil {
		return m[1]
	}
	return ""
}

func rowAttrs(doc string) []string {
	var out []string
	for ln := range strings.SplitSeq(doc, "\n") {
		out = append(out, attrToken.FindAllString(attrCell(ln), -1)...)
	}
	return out
}

func mentions(doc, attr string) bool {
	return regexp.MustCompile(regexp.QuoteMeta(attr) + `(?:[^a-z0-9*-]|$)`).MatchString(doc)
}

func readRuntimeContract(t *testing.T) string {
	t.Helper()
	return mustGetDoc(t, "runtime-contract")
}

func missingFrom(src, dst string) []string {
	var missing []string
	for _, attr := range rowAttrs(src) {
		if !mentions(dst, attr) {
			missing = append(missing, attr)
		}
	}
	slices.Sort(missing)
	return slices.Compact(missing)
}

func TestAttrRowsSpellDoubleBraceFills(t *testing.T) {
	const name = "framework/docs/content/runtime-contract.md"
	for i, ln := range strings.Split(readRuntimeContract(t), "\n") {
		if !strings.HasPrefix(ln, "| `data-") {
			continue
		}
		if m := singleBraceFill.FindStringSubmatch(ln); m != nil {
			t.Errorf("%s:%d: fill token {%s} — modules replace {{%s}}", name, i+1, m[1], m[1])
		}
		if m := printfFill.FindString(ln); m != "" {
			t.Errorf("%s:%d: fill token %s — modules replace {{name}}", name, i+1, m)
		}
	}
}

func attributeRow(t *testing.T, doc, attr string) string {
	t.Helper()
	for line := range strings.SplitSeq(doc, "\n") {
		if mentions(attrCell(line), attr) {
			return line
		}
	}
	t.Fatalf("missing attribute row for %s", attr)
	return ""
}

func TestRailDocsDescribeObservedRegions(t *testing.T) {
	src, err := os.ReadFile("../headless/rail.js")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`targetSel = targetSel \|\| '([^']+)'`).FindSubmatch(src)
	if m == nil {
		t.Fatal("shared rail default selector not found")
	}
	doc := readRuntimeContract(t)
	for _, attr := range []string{"data-hui-rail-target", "data-hui-toc-target"} {
		if !strings.Contains(attributeRow(t, doc, attr), string(m[1])) {
			t.Errorf("%s must document heading default %q", attr, m[1])
		}
	}
}

func TestPopoverDocsNameFallbackOrder(t *testing.T) {
	src, err := os.ReadFile("../../core-ui/runtime/src/popover.js")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`: \[pref, ([^\]]+)\]`).FindSubmatch(src)
	if m == nil {
		t.Fatal("popover fallback order not found")
	}
	var sides []string
	for _, side := range regexp.MustCompile(`'([^']+)'`).FindAllSubmatch(m[1], -1) {
		sides = append(sides, string(side[1]))
	}
	if len(sides) != 4 {
		t.Fatalf("expected four fallback sides, got %v", sides)
	}
	row := attributeRow(t, readRuntimeContract(t), "data-cui-popover-anchor")
	if !strings.Contains(row, strings.Join(sides, " → ")) {
		t.Errorf("runtime-contract must name fallback order %s", strings.Join(sides, " → "))
	}
	if strings.Contains(row, "auto-flips to the opposite") {
		t.Error("runtime-contract promises opposite-side fallback not implemented")
	}
}

func hookDocumented(doc, hook string) bool {
	for line := range strings.SplitSeq(doc, "\n") {
		if !strings.HasPrefix(line, "| `data-") || strings.HasPrefix(line, "| `data-hui-*`") {
			continue
		}
		if mentions(line, hook) {
			return true
		}
		for _, family := range rowAttrs(line) {
			if strings.HasSuffix(family, "*") && strings.HasPrefix(hook, strings.TrimSuffix(family, "*")) {
				return true
			}
		}
	}
	return false
}

func TestHookDocsMatchNamesAndFamilies(t *testing.T) {
	for _, tc := range []struct {
		row, hook string
		want      bool
	}{
		{"| `data-hui-*` | ownership only |", "data-hui-json", false},
		{"| `data-hui-json-extra` | text |", "data-hui-json", false},
		{"| `data-hui-json` | text |", "data-hui-json", true},
		{"| `data-hui-combobox*` | text |", "data-hui-combobox-listbox", true},
		{"| `data-hui-sortable-s-*` | text |", "data-hui-sortable-live", false},
		{"| `data-hui-sortable-s-*` | text |", "data-hui-sortable-s-saved", true},
	} {
		if got := hookDocumented(tc.row, tc.hook); got != tc.want {
			t.Errorf("hookDocumented(%q, %q) = %v; want %v", tc.row, tc.hook, got, tc.want)
		}
	}
}

func extractHeadlessHooks(js string) []string {
	block := regexp.MustCompile(`(?s)/\*.*?\*/`)
	line := regexp.MustCompile(`//[^\n]*`)
	literal := regexp.MustCompile(`data-hui-[a-z0-9-]+`)
	dataset := regexp.MustCompile(`dataset\.(hui[A-Za-z0-9]+)`)
	clean := line.ReplaceAllString(block.ReplaceAllString(js, " "), " ")
	hooks := literal.FindAllString(clean, -1)
	for _, m := range dataset.FindAllStringSubmatch(clean, -1) {
		var b strings.Builder
		b.WriteString("data-")
		for _, r := range m[1] {
			if r >= 'A' && r <= 'Z' {
				b.WriteByte('-')
				r += 'a' - 'A'
			}
			b.WriteRune(r)
		}
		hooks = append(hooks, b.String())
	}
	slices.Sort(hooks)
	return slices.Compact(hooks)
}

func TestHeadlessHooksHaveDocRows(t *testing.T) {
	paths, err := filepath.Glob("../headless/*.js")
	if err != nil || len(paths) == 0 {
		t.Fatalf("headless modules not found: %v", err)
	}
	doc := readRuntimeContract(t)
	for _, path := range paths {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, hook := range extractHeadlessHooks(string(src)) {
			if !strings.HasSuffix(hook, "-") && !hookDocumented(doc, hook) {
				t.Errorf("runtime-contract lacks a row for %s (%s)", hook, filepath.Base(path))
			}
		}
	}
	if mentions(doc, "data-wizard-steps") {
		t.Error("runtime-contract documents unimplemented data-wizard-steps")
	}
}

func TestAttrSyncMatchesWholeNames(t *testing.T) {
	for _, attr := range []string{"data-cui-compute", "data-hui-combobox*", "data-search-all-label", "data-custom-ready"} {
		src := "| `" + attr + "` | contract |"
		if got := missingFrom(src, "`"+attr+"d`"); len(got) != 1 || got[0] != attr {
			t.Errorf("%s matched longer name: %v", attr, got)
		}
		if got := missingFrom(src, "`"+attr+"` "); len(got) != 0 {
			t.Errorf("%s failed exact match: %v", attr, got)
		}
	}
}

func TestAttrSyncKeepsEscapedPipeCells(t *testing.T) {
	src := "| `data-hui-step-wizard-action=\"next\\|back\"` / `data-hui-step-wizard-status` | No `data-body-mention` row. |"
	want := []string{"data-hui-step-wizard-action", "data-hui-step-wizard-status"}
	if got := rowAttrs(src); !slices.Equal(got, want) {
		t.Errorf("row attributes = %v; want %v", got, want)
	}
	if got := missingFrom(src, "`data-hui-step-wizard-action`"); !slices.Equal(got, want[1:]) {
		t.Errorf("missing attributes = %v; want %v", got, want[1:])
	}
}

type linkIssue struct {
	file, target, problem string
	line                  int
}

func (i linkIssue) String() string {
	return fmt.Sprintf("%s:%d: %q — %s", i.file, i.line, i.target, i.problem)
}

func ghSlugify(heading string) string {
	s := strings.ReplaceAll(strings.ToLower(heading), "`", "")
	s = strings.TrimSpace(nonAnchorChar.ReplaceAllString(s, ""))
	return strings.ReplaceAll(s, " ", "-")
}

func isExternal(target string) bool {
	return strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") ||
		strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "/")
}

func headingsIn(text string) map[string]bool {
	out := make(map[string]bool)
	for line := range strings.SplitSeq(text, "\n") {
		if m := headingLineRE.FindStringSubmatch(line); m != nil {
			out[ghSlugify(m[1])] = true
		}
	}
	return out
}

func checkTargetLink(dir, name string, line int, target string, slugCache map[string]map[string]bool) *linkIssue {
	if isExternal(target) {
		return nil
	}
	filePart, frag, _ := strings.Cut(target, "#")
	if filePart == "" {
		if frag != "" && !slugCache[name][frag] {
			return &linkIssue{filepath.Join(dir, name), target, fmt.Sprintf("anchor %q matches no heading in this doc", frag), line}
		}
		return nil
	}
	resolved := filepath.Clean(filepath.Join(dir, filePart))
	if _, err := os.Stat(resolved); err != nil {
		return &linkIssue{filepath.Join(dir, name), target, fmt.Sprintf("resolves to %q, which does not exist", resolved), line}
	}
	if frag == "" {
		return nil
	}
	if rel, err := filepath.Rel(dir, resolved); err == nil && !strings.HasPrefix(rel, "..") {
		if slugs, ok := slugCache[rel]; ok && !slugs[frag] {
			return &linkIssue{filepath.Join(dir, name), target, fmt.Sprintf("anchor %q matches no heading in %s", frag, filePart), line}
		}
	}
	return nil
}

func scanOneDocLinks(dir, name, text string, slugCache map[string]map[string]bool) []linkIssue {
	var issues []linkIssue
	inFence := false
	for i, raw := range strings.Split(text, "\n") {
		if fenceMarker(raw) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		for _, m := range linkTargetRE.FindAllStringSubmatch(inlineCodeRE.ReplaceAllString(raw, ""), -1) {
			if is := checkTargetLink(dir, name, i+1, m[1], slugCache); is != nil {
				issues = append(issues, *is)
			}
		}
	}
	return issues
}

func scanDocLinks(dir string) ([]linkIssue, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	docs := map[string]string{}
	slugCache := map[string]map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		docs[e.Name()] = string(b)
		slugCache[e.Name()] = headingsIn(string(b))
	}
	var issues []linkIssue
	for name, text := range docs {
		issues = append(issues, scanOneDocLinks(dir, name, text, slugCache)...)
	}
	return issues, nil
}

func TestContentLinksResolve(t *testing.T) {
	issues, err := scanDocLinks("content")
	if err != nil {
		t.Fatalf("scanDocLinks(content): %v", err)
	}
	for _, is := range issues {
		t.Error(is.String())
	}
}

func TestLinkGateCatchesBroken(t *testing.T) {
	issues, err := scanDocLinks(filepath.Join("testdata", "linkgate"))
	if err != nil {
		t.Fatalf("scanDocLinks: %v", err)
	}
	var joined strings.Builder
	for _, is := range issues {
		if strings.Contains(is.file, "linkgate-clean.md") {
			t.Errorf("clean fixture reported issue: %s", is)
		}
		joined.WriteString(is.String() + "\n")
	}
	if !strings.Contains(joined.String(), "resolves to") {
		t.Error("gate did not flag dead relative file link")
	}
	if !strings.Contains(joined.String(), "matches no heading") {
		t.Error("gate did not flag stale anchor")
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(".")
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		if parent := filepath.Dir(dir); parent == dir {
			return ""
		} else {
			dir = parent
		}
	}
}

func indexFileDecls(file *ast.File, syms map[string]bool) {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if !d.Name.IsExported() {
				continue
			}
			if d.Recv == nil {
				syms[d.Name.Name] = true
			} else if recv := receiverTypeName(d.Recv); recv != "" {
				syms[recv+"."+d.Name.Name] = true
			}
		case *ast.GenDecl:
			indexGenDecl(d, syms)
		}
	}
}

func indexGenDecl(d *ast.GenDecl, syms map[string]bool) {
	for _, spec := range d.Specs {
		switch s := spec.(type) {
		case *ast.TypeSpec:
			if s.Name.IsExported() {
				syms[s.Name.Name] = true
			}
		case *ast.ValueSpec:
			for _, n := range s.Names {
				if n.IsExported() {
					syms[n.Name] = true
				}
			}
		}
	}
}

func shouldSkipExportWalk(root, path string, d fs.DirEntry, skip map[string]bool) bool {
	if !d.IsDir() {
		return false
	}
	return skip[d.Name()] || path != root && (strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_"))
}

func exportedSymbolsByPackage(t *testing.T, root string) map[string]map[string]bool {
	t.Helper()
	index := map[string]map[string]bool{}
	fset := token.NewFileSet()
	skip := map[string]bool{"dist": true, "node_modules": true, "testdata": true}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if shouldSkipExportWalk(root, path, d, skip) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, perr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if perr != nil {
			return nil
		}
		if index[file.Name.Name] == nil {
			index[file.Name.Name] = map[string]bool{}
		}
		indexFileDecls(file, index[file.Name.Name])
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return index
}

func receiverTypeName(recv *ast.FieldList) string {
	if len(recv.List) == 0 {
		return ""
	}
	switch tp := recv.List[0].Type.(type) {
	case *ast.Ident:
		return tp.Name
	case *ast.StarExpr:
		if id, ok := tp.X.(*ast.Ident); ok {
			return id.Name
		}
	}
	return ""
}

func TestBackendCapabilityMapSymbolsExist(t *testing.T) {
	body := mustGetDoc(t, "backend-capability-map")
	root := repoRoot(t)
	if root == "" {
		t.Skip("no source tree")
	}
	index := exportedSymbolsByPackage(t, root)
	matches := symbolRef.FindAllStringSubmatch(body, -1)
	if len(matches) < 10 {
		t.Fatalf("found only %d symbol refs", len(matches))
	}
	for _, m := range matches {
		if syms, ok := index[m[1]]; !ok || !syms[m[2]] {
			t.Errorf("`%s.%s`: not exported by package %q", m[1], m[2], m[1])
		}
	}
}

func TestBackendCapabilityMapLinksResolve(t *testing.T) {
	matches := regexp.MustCompile(`\]\(([a-z0-9-]+)\.md\)`).FindAllStringSubmatch(mustGetDoc(t, "backend-capability-map"), -1)
	if len(matches) == 0 {
		t.Fatal("map links to no topic")
	}
	for _, m := range matches {
		if _, err := Get(m[1]); err != nil {
			t.Errorf("links to missing topic %s.md: %v", m[1], err)
		}
	}
}

func TestBackendCapabilityMapCommandsAreReal(t *testing.T) {
	body := mustGetDoc(t, "backend-capability-map")
	root := repoRoot(t)
	if root == "" {
		t.Skip("no source tree")
	}
	main, err := os.ReadFile(filepath.Join(root, "cmd", "gofastr", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	valid := map[string]bool{}
	for _, m := range regexp.MustCompile(`names: \[\]string\{((?:"[a-z]+",? ?)+)\}`).FindAllStringSubmatch(string(main), -1) {
		for name := range strings.SplitSeq(m[1], ",") {
			valid[strings.Trim(strings.TrimSpace(name), `"`)] = true
		}
	}
	if len(valid) < 5 {
		t.Fatalf("parsed only %d subcommands", len(valid))
	}
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`gofastr ([a-z]+)`).FindAllStringSubmatch(body, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			if !valid[m[1]] {
				t.Errorf("names unknown subcommand gofastr %s", m[1])
			}
		}
	}
	if len(seen) == 0 {
		t.Error("map names no gofastr command")
	}
}

func checkDocTableHeaders(t *testing.T, name, body string) int {
	t.Helper()
	lines := strings.Split(body, "\n")
	checked := 0
	for i, line := range lines {
		if i+1 >= len(lines) || !isMarkdownTableHeader(line, lines[i+1]) {
			continue
		}
		checked++
		for col, cell := range splitMarkdownRow(line) {
			if strings.TrimSpace(cell) == "" {
				t.Errorf("content/%s.md:%d: empty table header col %d", name, i+1, col+1)
			}
		}
	}
	return checked
}

func TestEmbeddedDocTablesHaveHeaderText(t *testing.T) {
	topics, err := List()
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, top := range topics {
		checked += checkDocTableHeaders(t, top.Name, mustGetDoc(t, top.Name))
	}
	if checked == 0 {
		t.Fatal("found no markdown tables")
	}
}

func isMarkdownTableHeader(line, next string) bool {
	if !strings.Contains(line, "|") || !strings.Contains(next, "|") {
		return false
	}
	sep := strings.TrimSpace(next)
	if sep == "" {
		return false
	}
	for _, ch := range sep {
		if ch != '-' && ch != '|' && ch != ':' && ch != ' ' {
			return false
		}
	}
	return true
}

func splitMarkdownRow(line string) []string {
	t := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(line), "|"), "|")
	parts := strings.Split(t, "|")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return parts
}
