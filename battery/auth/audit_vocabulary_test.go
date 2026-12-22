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

var eventKind = regexp.MustCompile(`^[a-z0-9_]+\.[a-z0-9_]+$`)

// audit-log.md's event table lists exactly the security events this package
// emits.
//
//gofastr:test-reads /framework/docs/content/audit-log.md
func TestAuditLogDocListsEveryEventKind(t *testing.T) {
	emitted := emittedEventKinds(t)
	if len(emitted) < 30 {
		t.Fatalf("found %d event kinds in the package; the scan no longer sees them", len(emitted))
	}
	listed := listedEventKinds(t)
	for k := range listed {
		if emitted[k] == "" {
			t.Errorf("audit-log.md lists `%s`, which nothing in this package emits", k)
		}
	}
	for k, file := range emitted {
		if !listed[k] {
			t.Errorf("%s emits %q, which audit-log.md's event table does not list", file, k)
		}
	}
}

// emittedEventKinds maps each kind to a file that names it. A kind is a
// "family.event" string literal; the catalog's message keys and the WebAuthn
// ceremony types share the shape and are left out.
func emittedEventKinds(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if s := stringLiteral(n); isEventKind(s) {
				kinds[s] = name
			}
			return true
		})
	}
	return kinds
}

func stringLiteral(n ast.Node) string {
	lit, ok := n.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return ""
	}
	s, _ := strconv.Unquote(lit.Value)
	return s
}

func isEventKind(s string) bool {
	return eventKind.MatchString(s) && !strings.HasPrefix(s, "auth.") && !strings.HasPrefix(s, "webauthn.")
}

func listedEventKinds(t *testing.T) map[string]bool {
	t.Helper()
	doc, err := os.ReadFile("../../framework/docs/content/audit-log.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(doc), "| Area | Events |")
	table, _, ended := strings.Cut(table, "\n\n")
	if !ok || !ended {
		t.Fatal("audit-log.md has no event table")
	}
	kinds := map[string]bool{}
	for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(table, -1) {
		kinds[m[1]] = true
	}
	return kinds
}
