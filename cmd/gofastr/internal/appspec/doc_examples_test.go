package appspec

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

//gofastr:test-reads /framework/docs/content/app-spec.md /framework/docs/content/entity-declarations.md
//gofastr:test-reads examples/*/gofastr.yml internal/testapps/*/gofastr.yml
//gofastr:test-reads framework/docs/content/tutorial-app-spec.md

var docYAMLFenceRe = regexp.MustCompile("(?m)^\x60\x60\x60yaml\n([\\s\\S]*?)^\x60\x60\x60$")

func loadDocYAMLSnippet(t *testing.T, docName, needle, prefix, indent string) {
	t.Helper()
	doc, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "framework", "docs", "content", docName+".md"))
	if err != nil {
		t.Fatal(err)
	}
	var snippets []string
	for _, block := range docYAMLFenceRe.FindAllStringSubmatch(string(doc), -1) {
		if strings.Contains(block[1], needle) {
			snippets = append(snippets, block[1])
		}
	}
	if len(snippets) != 1 {
		t.Fatalf("found %d YAML examples containing %q, want one", len(snippets), needle)
	}
	snippet := snippets[0]
	if indent != "" {
		snippet = indent + strings.ReplaceAll(strings.TrimSuffix(snippet, "\n"), "\n", "\n"+indent) + "\n"
	}
	mustLoad(t, prefix+snippet)
}

func TestRewrittenAppSpecDocExamplesLoad(t *testing.T) {
	const screen = "screens:\n  - name: example\n    route: /\n    title: Example\n    body:\n"
	const orders = "entities:\n  - name: orders\n    primary_key: [store, number]\n    fields:\n      - name: store\n        type: string\n      - name: number\n        type: int\n"
	const customers = "entities:\n  - name: customers\n    fields:\n      - name: status\n        type: string\n      - name: mrr\n        type: decimal\n"
	for _, tc := range []struct{ doc, needle, prefix, indent string }{
		{"app-spec", "- type: link\n  href: /docs", screen, "      "},
		{"app-spec", "title_fields: [number]", "", ""},
		{"app-spec", "primary_key: [student_id, course_id]", "", ""},
		{"app-spec", "foreign_key: [order_store, order_no]", orders, ""},
		{"app-spec", "name: Starter", screen, "      "},
		{"app-spec", "label: Monthly revenue", customers + screen, "      "},
		{"entity-declarations", "cross_owner_read: tickets:read:all", "", ""},
		{"entity-declarations", "search_fields: [title, body]", "", ""},
	} {
		t.Run(tc.doc+"/"+tc.needle, func(t *testing.T) {
			loadDocYAMLSnippet(t, tc.doc, tc.needle, tc.prefix, tc.indent)
		})
	}
}

func TestExampleAppSpecsLoad(t *testing.T) {
	for _, path := range clitest.ExampleAppSpecs(t) {
		t.Run(filepath.Base(filepath.Dir(path)), func(t *testing.T) {
			if _, err := LoadAppSpec(path); err != nil {
				t.Errorf("%s failed to load: %v", path, err)
			}
		})
	}
}

func TestReadmeAppSpecRelationsResolve(t *testing.T) {
	yamlBlock, _, initBlock := clitest.ReadmeQuickstartBlocks(t)
	bp := mustLoad(t, yamlBlock)
	if module := clitest.QuickstartModule(t, initBlock); bp.App.Module != module {
		t.Fatalf("tutorial app spec module %q != quickstart `go mod init %s`", bp.App.Module, module)
	}
	declared := map[string]bool{}
	for _, decl := range bp.Entities {
		declared[decl.Name] = true
	}
	for _, decl := range bp.Entities {
		for _, field := range decl.Fields {
			if strings.EqualFold(field.Type, "relation") && !declared[field.To] {
				t.Fatalf("README app spec: %s.%s relates to undeclared entity %q", decl.Name, field.Name, field.To)
			}
		}
	}
}

func TestReadmeAppSpecPassesValidator(t *testing.T) {
	yamlBlock, _, _ := clitest.ReadmeQuickstartBlocks(t)
	bp := mustLoad(t, yamlBlock)
	for _, f := range LintUnscopedPII(bp) {
		t.Errorf("tutorial quickstart fails unscoped-pii: %s", f.Message())
	}
}
