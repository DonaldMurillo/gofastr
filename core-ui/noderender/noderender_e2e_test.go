package noderender

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/node"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func nodeBrowser(t *testing.T, tree node.Node) context.Context {
	t.Helper()
	body := RenderTrustedNode(tree)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<!doctype html><html><body>" + string(body) + "</body></html>"))
	}))
	t.Cleanup(server.Close)
	ctx := chromedptest.Context(t)
	if err := chromedp.Do(ctx, chromedp.Navigate(server.URL)); err != nil {
		t.Fatal(err)
	}
	return ctx
}

func evalBool(t *testing.T, ctx context.Context, expr string) bool {
	t.Helper()
	var ok bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(expr, &ok)); err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestOwnedAttrsIgnoreCaseVariants(t *testing.T) {
	ctx := nodeBrowser(t, node.Node{Kind: "div", Props: map[string]any{"id": "right", "ID": "wrong", "class": "chosen", "Class": "discarded"}})
	if !evalBool(t, ctx, `document.body.firstElementChild.id === 'right' && document.body.firstElementChild.className === 'chosen'`) {
		t.Fatal("case-variant extras overrode owned attributes")
	}
}

func TestFalseAttrsStayFalse(t *testing.T) {
	ctx := nodeBrowser(t, node.Node{Kind: "div", Children: []node.Node{
		{Kind: "input", Props: map[string]any{"id": "field", "type": "checkbox", "disabled": false, "checked": false, "aria-hidden": false}},
		{Kind: "select", Props: map[string]any{"id": "select", "required": false, "multiple": false}},
	}})
	if !evalBool(t, ctx, `(() => { const field = document.getElementById('field'), select = document.getElementById('select'); return !field.disabled && !field.checked && !select.required && !select.multiple && field.getAttribute('aria-hidden') === 'false'; })()`) {
		t.Fatal("false props enabled HTML boolean attributes")
	}
}

func TestLinkKeepsTextAndChildren(t *testing.T) {
	ctx := nodeBrowser(t, node.Node{Kind: "link", Props: map[string]any{"href": "/target", "text": "Open "},
		Children: []node.Node{{Kind: "strong", Props: map[string]any{"text": "target"}}}})
	if !evalBool(t, ctx, `document.querySelector('a').textContent === 'Open target' && !!document.querySelector('a strong')`) {
		t.Fatal("link dropped child markup")
	}
}

func TestLinksRequireAccessibleContent(t *testing.T) {
	for _, tc := range []struct {
		name string
		tree node.Node
		link bool
	}{
		{name: "empty link", tree: node.Node{Kind: "link", Props: map[string]any{"href": "/target"}}},
		{name: "empty anchor", tree: node.Node{Kind: "a", Props: map[string]any{"href": "/target"}}},
		{name: "whitespace", tree: node.Node{Kind: "link", Props: map[string]any{"href": "/target", "text": " \t\n"}}},
		{name: "label", tree: node.Node{Kind: "link", Props: map[string]any{"href": "/target", "aria-label": "Open target"}}, link: true},
		{name: "text", tree: node.Node{Kind: "link", Props: map[string]any{"href": "/target", "text": "Open target"}}, link: true},
		{name: "child", tree: node.Node{Kind: "link", Props: map[string]any{"href": "/target"}, Children: []node.Node{{Kind: "strong", Props: map[string]any{"text": "Open target"}}}}, link: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := evalBool(t, nodeBrowser(t, tc.tree), `!!document.querySelector('a[href="/target"]')`); got != tc.link {
				t.Fatalf("interactive link = %v, want %v", got, tc.link)
			}
		})
	}
}

func TestMissingPropsDegrade(t *testing.T) {
	for _, tree := range []node.Node{
		{Kind: "label", Props: map[string]any{"text": "Email"}},
		{Kind: "fieldset"},
		{Kind: "img", Props: map[string]any{"alt": "chart"}},
		{Kind: "link", Props: map[string]any{"text": "Link"}},
	} {
		t.Run(tree.Kind, func(t *testing.T) {
			if !evalBool(t, nodeBrowser(t, tree), `!document.querySelector('img:not([src]),img[src=""],a:not([href]),a[href=""]')`) {
				t.Fatal("invalid media or link remained interactive")
			}
		})
	}
}
