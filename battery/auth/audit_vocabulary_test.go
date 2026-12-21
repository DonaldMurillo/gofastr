package auth

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// audit-log.md's event table lists exactly the security events this package
// emits. A kind is a "family.event" string literal; the catalog's message keys
// and the WebAuthn ceremony types share the shape and are left out.
//
//gofastr:test-reads /framework/docs/content/audit-log.md
func TestAuditLogDocListsEveryEventKind(t *testing.T) {
	kind := regexp.MustCompile(`^[a-z0-9_]+\.[a-z0-9_]+$`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	emitted := map[string]string{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, _ := strconv.Unquote(lit.Value)
			if kind.MatchString(s) && !strings.HasPrefix(s, "auth.") && !strings.HasPrefix(s, "webauthn.") {
				emitted[s] = name
			}
			return true
		})
	}
	if len(emitted) < 30 {
		t.Fatalf("found %d event kinds in the package; the scan no longer sees them", len(emitted))
	}

	doc, err := os.ReadFile("../../framework/docs/content/audit-log.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(doc), "| Area | Events |")
	table, _, ended := strings.Cut(table, "\n\n")
	if !ok || !ended {
		t.Fatal("audit-log.md has no event table")
	}
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(table, -1) {
		listed[m[1]] = true
		if emitted[m[1]] == "" {
			t.Errorf("audit-log.md lists `%s`, which nothing in this package emits", m[1])
		}
	}
	for k, file := range emitted {
		if !listed[k] {
			t.Errorf("%s emits %q, which audit-log.md's event table does not list", file, k)
		}
	}
}
