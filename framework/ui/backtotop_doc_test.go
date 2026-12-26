package ui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"html"
	"strings"
	"testing"
)

func TestBackToTopTargetDocs(t *testing.T) {
	t.Parallel()
	source, err := parser.ParseFile(token.NewFileSet(), "backtotop.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	var comment string
	ast.Inspect(source, func(node ast.Node) bool {
		field, ok := node.(*ast.Field)
		if ok && len(field.Names) == 1 && field.Names[0].Name == "ScrollTarget" {
			comment = field.Doc.Text()
		}
		return true
	})
	if !strings.Contains(comment, "element id") || strings.Contains(comment, "Set to a CSS selector") {
		t.Fatalf("ScrollTarget must document an element id, not a selector: %s", comment)
	}
	for _, target := range []string{"main-content", "#main-content", "article:résumé"} {
		body := string(BackToTop(BackToTopConfig{ScrollTarget: target}))
		id := strings.TrimPrefix(target, "#")
		if !strings.Contains(body, `data-hui-back-to-top-target="`+id+`"`) {
			t.Errorf("target %q missing from rendered control: %s", target, body)
		}
		if !strings.Contains(body, `href="#`+id+`"`) {
			t.Errorf("target %q href mismatch in rendered control: %s", target, body)
		}
	}
	if body := string(BackToTop(BackToTopConfig{})); !strings.Contains(body, `href="#top"`) {
		t.Errorf("default BackToTop missing href=\"#top\": %s", body)
	}
}

// An HTML5 id may hold a backslash or a percent-encoded newline; the
// href encodes them so the anchor check passes, and the scroll target
// keeps the raw id getElementById reads.
func TestBackToTopEncodesUnsafeTargetInHref(t *testing.T) {
	t.Parallel()
	for target, href := range map[string]string{
		`a\b`:   `#a%5Cb`,
		"x%0ay": `#x%250ay`,
		"q`<t>": "#q%60%3Ct%3E",
	} {
		body := string(BackToTop(BackToTopConfig{ScrollTarget: target}))
		if !strings.Contains(body, `href="`+href+`"`) {
			t.Errorf("target %q: want href %q in %s", target, href, body)
		}
		if !strings.Contains(body, `data-hui-back-to-top-target="`+html.EscapeString(target)+`"`) {
			t.Errorf("target %q: scroll target is not the raw id: %s", target, body)
		}
	}
}
