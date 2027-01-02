package noderender

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/node"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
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

var _ = registry.RegisterBehavior("noderender-probe", "(function(){})();",
	registry.Markers("[data-nr-probe]", `[data-nr-mode="x"]`))

func assertContainsAll(t *testing.T, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in %q", w, got)
		}
	}
}

func TestRenderNodeBasicElements(t *testing.T) {
	got := string(RenderNode(node.Node{Kind: "div", Props: map[string]any{"class": "card"}, Children: []node.Node{
		{Kind: "heading", Props: map[string]any{"level": 2, "text": "Title"}},
		{Kind: "paragraph", Props: map[string]any{"text": "body"}},
	}}))
	assertContainsAll(t, got, `class="card"`, "<h2", "Title", "<p", "body")
}

func TestRenderNodeKindsWriteTheirElement(t *testing.T) {
	kid := []node.Node{{Kind: "text", Props: map[string]any{"text": "a<b"}}}
	for _, tc := range []struct {
		n    node.Node
		want string
	}{
		{node.Node{Kind: "text", Children: kid}, `a&lt;b`},
		{node.Node{Kind: "article", Props: map[string]any{"id": "a1", "class": "c", "lang": "es"}, Children: kid}, `<article class="c" id="a1" lang="es">a&lt;b</article>`},
		{node.Node{Kind: "main", Props: map[string]any{"id": "m"}, Children: kid}, `<main id="m" role="main" tabindex="-1">a&lt;b</main>`},
		{node.Node{Kind: "header", Props: map[string]any{"class": "h"}, Children: kid}, `<header class="h">a&lt;b</header>`},
		{node.Node{Kind: "footer", Props: map[string]any{"class": "f"}, Children: kid}, `<footer class="f">a&lt;b</footer>`},
		{node.Node{Kind: "nav", Children: kid}, `<nav aria-label="Main" role="navigation">a&lt;b</nav>`},
		{node.Node{Kind: "nav", Props: map[string]any{"aria-label": "Docs", "id": "n"}, Children: kid}, `<nav aria-label="Docs" id="n" role="navigation">a&lt;b</nav>`},
		{node.Node{Kind: "aside", Children: kid}, `<aside aria-label="Aside" role="complementary">a&lt;b</aside>`},
		{node.Node{Kind: "aside", Props: map[string]any{"labelledby": "h1"}, Children: kid}, `<aside aria-labelledby="h1" role="complementary">a&lt;b</aside>`},
		{node.Node{Kind: "span", Props: map[string]any{"text": "x&y"}, Children: kid}, `<span>x&amp;ya&lt;b</span>`},
		{node.Node{Kind: "em", Props: map[string]any{"text": "e"}}, `<em>e</em>`},
		{node.Node{Kind: "code", Props: map[string]any{"text": "c<d"}}, `<code>c&lt;d</code>`},
		{node.Node{Kind: "pre", Props: map[string]any{"text": " p\n"}}, "<pre> p\n</pre>"},
		{node.Node{Kind: "small", Props: map[string]any{"text": "s"}}, `<small>s</small>`},
		{node.Node{Kind: "blockquote", Props: map[string]any{"text": "q"}}, `<blockquote>q</blockquote>`},
		{node.Node{Kind: "label", Props: map[string]any{"for": "f1", "text": "Name", "id": "l1", "class": "lab"}}, `<label class="lab" for="f1" id="l1">Name</label>`},
		{node.Node{Kind: "label", Props: map[string]any{"for": "f1", "text": "Name", "id": "l1", "class": "lab", "title": "t"}, Children: kid},
			`<label class="lab" for="f1" id="l1" title="t">Namea&lt;b</label>`},
		{node.Node{Kind: "textarea"}, `<textarea name="field"></textarea>`},
		{node.Node{Kind: "fieldset", Props: map[string]any{"legend": "Address", "id": "fs"}, Children: kid}, `<fieldset id="fs"><legend>Address</legend>a&lt;b</fieldset>`},
		{node.Node{Kind: "list", Props: map[string]any{"ordered": true, "id": "l"}, Children: kid}, `<ol id="l" role="list"><li>a&lt;b</li></ol>`},
		{node.Node{Kind: "list", Props: map[string]any{"ordered": "yes"}, Children: kid}, `<ul role="list"><li>a&lt;b</li></ul>`},
		{node.Node{Kind: "ul", Props: map[string]any{"class": "u"}, Children: kid}, `<ul class="u" role="list"><li>a&lt;b</li></ul>`},
		{node.Node{Kind: "ol", Props: map[string]any{"class": "o"}, Children: kid}, `<ol class="o" role="list"><li>a&lt;b</li></ol>`},
		{node.Node{Kind: "heading", Props: map[string]any{"level": int64(3), "text": "h"}}, `<h3 id="heading-h">h</h3>`},
		{node.Node{Kind: "heading", Props: map[string]any{"level": float64(4), "text": "h"}}, `<h4 id="heading-h">h</h4>`},
		{node.Node{Kind: "heading", Props: map[string]any{"level": float32(5), "text": "h"}}, `<h5 id="heading-h">h</h5>`},
		{node.Node{Kind: "heading", Props: map[string]any{"level": "6", "text": "h"}}, `<h1 id="heading-h">h</h1>`},
		{node.Node{Kind: "heading", Props: map[string]any{"level": nil, "text": "h"}}, `<h1 id="heading-h">h</h1>`},
		{node.Node{Kind: "heading"}, `<h1></h1>`},
		{node.Node{Kind: "paragraph", Props: map[string]any{"text": 2 * time.Second, "id": 7, "title": nil, "onclick": "x()"}}, `<p id="7">2s</p>`},
	} {
		if got := string(RenderNode(tc.n)); got != tc.want {
			t.Errorf("%s %v\n got %s\nwant %s", tc.n.Kind, tc.n.Props, got, tc.want)
		}
	}
}

func TestRenderNodeUnknownKindLeavesTrace(t *testing.T) {
	assertContainsAll(t, string(RenderNode(node.Node{Kind: "mystery_kind"})), "mystery_kind")
}

func TestButtonNodeWithoutLabelDegrades(t *testing.T) {
	assertContainsAll(t, string(RenderNode(node.Node{Kind: "button"})), "<button", `aria-label="button"`)
	assertContainsAll(t, string(RenderNode(node.Node{Kind: "button", Props: map[string]any{"aria-label": "Close"}})), `aria-label="Close"`)
	// A browser keeps the first of two attributes whose names differ by case.
	mixed := string(RenderNode(node.Node{Kind: "button", Props: map[string]any{"ARIA-LABEL": "Close"}}))
	if at := strings.Index(strings.ToLower(mixed), "aria-label="); at < 0 || !strings.HasPrefix(mixed[at:], `ARIA-LABEL="Close"`) {
		t.Errorf("mixed-case label lost: %s", mixed)
	}
}

func TestRenderNodeEscapesText(t *testing.T) {
	if got := string(RenderNode(node.Node{Kind: "paragraph", Props: map[string]any{"text": "<script>x</script>"}})); strings.Contains(got, "<script>") {
		t.Errorf("text not escaped: %q", got)
	}
}

func TestFalseBooleanAttributesAreAbsent(t *testing.T) {
	for _, cfg := range []struct{ kind, attr string }{{"select", "multiple"}, {"input", "checked"}, {"button", "disabled"}} {
		if got := string(RenderNode(node.Node{Kind: cfg.kind, Props: map[string]any{cfg.attr: false}})); strings.Contains(got, " "+cfg.attr+"=") {
			t.Errorf("%s activated %s=false: %s", cfg.kind, cfg.attr, got)
		}
	}
	assertContainsAll(t, string(RenderNode(node.Node{Kind: "input", Props: map[string]any{"checked": true, "aria-hidden": false}})), " checked=", `aria-hidden="false"`)
}

func TestTableCellsKeepSpans(t *testing.T) {
	assertContainsAll(t, string(RenderNode(node.Node{Kind: "td", Props: map[string]any{"colspan": 2, "rowspan": 3, "headers": "heading"}})), `colspan="2"`, `rowspan="3"`, `headers="heading"`)
}

func TestLandmarkUsesAriaLabelledByWithoutFallback(t *testing.T) {
	if got := string(RenderNode(node.Node{Kind: "section", Props: map[string]any{"aria-labelledby": "heading"}})); !strings.Contains(got, `aria-labelledby="heading"`) || strings.Contains(got, " aria-label=") {
		t.Fatalf("unexpected landmark name: %s", got)
	}
}

func TestOptionWithoutValueSubmitsText(t *testing.T) {
	for _, tc := range []struct {
		props map[string]any
		want  string
	}{
		{map[string]any{"text": "Open"}, `value="Open"`},
		{map[string]any{"text": "Open", "value": nil}, `value="Open"`},
		{map[string]any{"text": "Pick one", "value": ""}, `value=""`},
		{map[string]any{"text": "Done", "value": "done"}, `value="done"`},
	} {
		assertContainsAll(t, string(RenderNode(node.Node{Kind: "option", Props: tc.props})), tc.want)
	}
}

func TestTableFamilyKeepsHTMLDefaults(t *testing.T) {
	for _, tc := range []struct {
		kind  string
		props map[string]any
		want  []string
	}{
		{"th", map[string]any{"text": "Amount"}, []string{`scope="col"`, `role="columnheader"`, `>Amount</th>`}},
		{"th", map[string]any{"text": "Row", "scope": "row"}, []string{`scope="row"`, `role="rowheader"`}},
		{"th", map[string]any{"text": "Span", "colspan": 2}, []string{`colspan="2"`}},
		{"td", map[string]any{"text": "1", "colspan": 3}, []string{`role="cell"`, `colspan="3"`, `>1</td>`}},
		{"table", map[string]any{"id": "t"}, []string{`role="table"`, `id="t"`}},
		{"thead", nil, []string{`role="rowgroup"`}}, {"tbody", nil, []string{`role="rowgroup"`}}, {"tr", nil, []string{`role="row"`}},
	} {
		assertContainsAll(t, string(RenderNode(node.Node{Kind: tc.kind, Props: tc.props})), tc.want...)
	}
}

func TestUnknownKindTraceIsEscaped(t *testing.T) {
	if got := string(RenderNode(node.Node{Kind: "raw", Props: map[string]any{"value": "<script>x</script>", "html": "<b>x</b>"}})); strings.Contains(got, "<script>") || strings.Contains(got, "<b>") {
		t.Fatalf("raw kind emitted live markup: %q", got)
	}
	if got := string(RenderNode(node.Node{Kind: `x--><script>alert(1)</script>`})); strings.Contains(got, "<script>") || strings.Count(got, "-->") != 1 {
		t.Fatalf("unknown kind broke out of comment: %q", got)
	}
}

func TestTextKindEscapes(t *testing.T) {
	for _, prop := range []string{"value", "text", "content"} {
		if got := string(RenderNode(node.Node{Kind: "text", Props: map[string]any{prop: "<script>x</script>"}})); strings.Contains(got, "<script>") || !strings.Contains(got, "&lt;script&gt;") {
			t.Errorf("text %s = %q", prop, got)
		}
	}
}

func TestFormDefaultsToJSONEnctype(t *testing.T) {
	assertContainsAll(t, string(RenderNode(node.Node{Kind: "form", Props: map[string]any{"action": "/api/items"}})), `enctype="application/json"`, `method="POST"`)
	if got := string(RenderNode(node.Node{Kind: "form", Props: map[string]any{"enctype": "multipart/form-data"}})); strings.Contains(got, "application/json") || !strings.Contains(got, `enctype="multipart/form-data"`) {
		t.Fatalf("explicit enctype lost: %q", got)
	}
}

func TestSectionWithoutLabelIsLabelled(t *testing.T) {
	for _, tc := range []struct {
		props map[string]any
		want  string
	}{
		{nil, `aria-label="section"`}, {map[string]any{"id": "stats"}, `aria-label="stats"`}, {map[string]any{"aria-label": "Totals"}, `aria-label="Totals"`},
	} {
		assertContainsAll(t, string(RenderNode(node.Node{Kind: "section", Props: tc.props})), tc.want)
	}
}

func TestRenderNodeStripsDataFuiFamily(t *testing.T) {
	got := string(RenderNode(node.Node{Kind: "div", Props: map[string]any{"data-fui-local-order": "name", "DATA-FUI-TOGGLE": "x", "data-testid": "sentinel"}}))
	if !strings.Contains(got, `data-testid="sentinel"`) || strings.Contains(strings.ToLower(got), "data-fui-") {
		t.Fatalf("untrusted render kept data-fui-*: %q", got)
	}
}

func TestListWrapsBareChildren(t *testing.T) {
	got := string(RenderNode(node.Node{Kind: "list", Children: []node.Node{
		{Kind: "text", Props: map[string]any{"value": "bare"}},
		{Kind: "li", Props: map[string]any{"id": "own"}, Children: []node.Node{{Kind: "text", Props: map[string]any{"value": "item"}}}},
	}}))
	if strings.Count(got, "<li") != 2 || !strings.Contains(got, "<ul") {
		t.Fatalf("list = %q", got)
	}
}

func TestTextAreaRendersItsValue(t *testing.T) {
	for _, key := range []string{"value", "text", "content"} {
		got := string(RenderNode(node.Node{Kind: "textarea", Props: map[string]any{"name": "bio", key: "line one\n<b>&</b>"}}))
		if !strings.Contains(got, ">line one\n&lt;b&gt;&amp;&lt;/b&gt;</textarea>") || strings.Contains(got, key+"=") {
			t.Errorf("%s mismatch: %q", key, got)
		}
	}
	assertContainsAll(t, string(RenderNode(node.Node{Kind: "textarea", Props: map[string]any{"name": "bio", "value": "v", "text": "t", "content": "c"}})), ">v</textarea>")
}

func TestTextAreaIgnoresChildren(t *testing.T) {
	got := string(RenderNode(node.Node{Kind: "textarea", Props: map[string]any{"name": "bio"}, Children: []node.Node{
		{Kind: "textarea", Props: map[string]any{"name": "inner"}},
		{Kind: "button", Props: map[string]any{"label": "after"}},
	}}))
	if strings.Count(got, "<textarea") != 1 || strings.Contains(got, "<button") {
		t.Fatalf("children rendered into textarea: %q", got)
	}
}

func TestIRDropsBehaviorMarkers(t *testing.T) {
	props := map[string]any{"data-nr-probe": "/auth", "DATA-NR-MODE": "x", "data-nr-other": "kept", "text": "View invoice"}
	got := string(RenderKind("button", props, nil))
	if strings.Contains(strings.ToLower(got), "data-nr-probe") || strings.Contains(strings.ToLower(got), "data-nr-mode") || !strings.Contains(got, "data-nr-other") {
		t.Errorf("untrusted behavior marker mismatch: %s", got)
	}
	assertContainsAll(t, string(RenderTrustedKind("button", props, nil)), "data-nr-probe")
}

func TestIRDropsScriptAndURLGadgets(t *testing.T) {
	for _, g := range []struct {
		name  string
		props map[string]any
		bad   string
	}{
		{"data-behavior", map[string]any{"data-behavior": "https://evil.example/x.js"}, "data-behavior"},
		{"data-widget", map[string]any{"data-widget": "admin"}, "data-widget"},
		{"data-component", map[string]any{"data-component": "admin"}, "data-component"},
		{"data-bind", map[string]any{"data-bind": "secret"}, "data-bind"},
		{"data-cui-poll-src", map[string]any{"data-cui-poll-src": "https://evil.example/p"}, "data-cui-poll-src"},
		{"data-cui-rpc", map[string]any{"data-cui-rpc": "https://evil.example/r"}, "data-cui-rpc"},
		{"data-cui-signal-set", map[string]any{"data-cui-signal-set": "__proto__:x"}, "data-cui-signal-set"},
		{"style", map[string]any{"style": "background:url(x)"}, "style"},
		{"srcdoc", map[string]any{"srcdoc": "<script>alert(1)</script>"}, "srcdoc"},
		{"onclick", map[string]any{"onclick": "alert(1)"}, "onclick"},
		{"OnClick", map[string]any{"OnClick": "alert(1)"}, "alert(1)"},
		{"ONMOUSEOVER", map[string]any{"ONMOUSEOVER": "alert(1)"}, "alert(1)"},
	} {
		t.Run(g.name, func(t *testing.T) {
			g.props["data-testid"] = "sentinel"
			for _, got := range []string{string(RenderKind("div", maps.Clone(g.props), nil)), string(RenderNode(node.Node{Kind: "div", Props: g.props}))} {
				if !strings.Contains(got, `data-testid="sentinel"`) || strings.Contains(strings.ToLower(got), g.bad) {
					t.Errorf("SECURITY: gadget %s in %s", g.bad, got)
				}
			}
		})
	}
	for _, u := range []struct {
		kind  string
		props map[string]any
	}{
		{"a", map[string]any{"href": "javascript:alert(1)", "text": "x"}},
		{"img", map[string]any{"src": "data:text/html,<script>alert(1)</script>", "alt": "x"}},
		{"form", map[string]any{"action": "javascript:alert(1)", "method": "post"}},
		{"a", map[string]any{"href": "//evil.example/x", "text": "x"}},
	} {
		if got := string(RenderKind(u.kind, u.props, nil)); strings.Contains(got, "javascript:") || strings.Contains(got, "data:text/html") || strings.Contains(got, "//evil.example") {
			t.Errorf("SECURITY: unsafe URL in %s", got)
		}
	}
	assertContainsAll(t, string(RenderKind("div", map[string]any{
		"id": "card", "class": "row", "role": "region", "aria-label": "Card", "data-testid": "card", "title": "hi",
		"data-field": "title", "data-entity-list-body": "posts", "data-kiln-tool": "chat",
	}, nil)), `id="card"`, `class="row"`, `role="region"`, `aria-label="Card"`, `data-testid="card"`, `title="hi"`,
		`data-field="title"`, `data-entity-list-body="posts"`, `data-kiln-tool="chat"`)
}

func TestIRCannotFireActions(t *testing.T) {
	for _, attr := range []string{"data-island", "data-action", "data-action-mount", "data-action-type", "data-action-click", "data-action-submit", "data-param-id", "data-param-entity"} {
		t.Run(attr, func(t *testing.T) {
			props := map[string]any{attr: "deleteAllRecords", "data-testid": "sentinel"}
			for _, got := range []string{string(RenderKind("div", maps.Clone(props), nil)), string(RenderNode(node.Node{Kind: "div", Props: props}))} {
				if !strings.Contains(got, `data-testid="sentinel"`) || strings.Contains(strings.ToLower(got), attr) {
					t.Errorf("SECURITY: emitted %s in %s", attr, got)
				}
			}
		})
	}
}

func TestTrustedIRKeepsActions(t *testing.T) {
	props := map[string]any{
		"data-action": "refresh", "data-action-type": "submit", "data-action-click": "open",
		"data-action-mount": "hydrate", "data-param-id": "42", "data-param-entity": "posts",
	}
	for _, got := range []string{string(RenderTrustedKind("button", maps.Clone(props), nil)), string(RenderTrustedNode(node.Node{Kind: "div", Props: props}))} {
		assertContainsAll(t, got, `data-action="refresh"`, `data-action-type="submit"`, `data-action-click="open"`, `data-action-mount="hydrate"`, `data-param-id="42"`, `data-param-entity="posts"`)
	}
}

func TestUntrustedRenderLeavesPropsIntact(t *testing.T) {
	props := map[string]any{"data-action": "save", "class": "row"}
	_ = RenderKind("div", props, nil)
	if _, ok := props["data-action"]; !ok {
		t.Fatal("RenderKind mutated caller map")
	}
}

func TestRenderNodeStripsActionAttrsOnNestedChild(t *testing.T) {
	root := func() node.Node {
		return node.Node{Kind: "div", Props: map[string]any{"data-testid": "root"}, Children: []node.Node{
			{Kind: "div", Props: map[string]any{"data-action": "save", "data-param-id": "42", "data-testid": "child"}},
		}}
	}
	untrusted := string(RenderNode(root()))
	if !strings.Contains(untrusted, `data-testid="child"`) || strings.Contains(strings.ToLower(untrusted), "data-action") || strings.Contains(strings.ToLower(untrusted), "data-param") {
		t.Errorf("untrusted nested child mismatch: %s", untrusted)
	}
	assertContainsAll(t, string(RenderTrustedNode(root())), `data-action="save"`, `data-param-id="42"`)
}

func TestRenderNodeStripsActionAttrsCaseInsensitive(t *testing.T) {
	for _, key := range []string{"Data-Action", "DATA-ACTION", "OnClick", "ONMOUSEOVER"} {
		t.Run(key, func(t *testing.T) {
			got := string(RenderNode(node.Node{Kind: "div", Props: map[string]any{key: "alert(1)", "data-testid": "sentinel"}}))
			lowered := strings.ToLower(got)
			if !strings.Contains(got, `data-testid="sentinel"`) || strings.Contains(lowered, strings.ToLower(key)) || strings.Contains(lowered, "alert(1)") {
				t.Errorf("SECURITY: case trick leaked %q in %s", key, got)
			}
		})
	}
}

func BenchmarkRenderNode(b *testing.B) {
	rows := make([]node.Node, 30)
	for i := range rows {
		rows[i] = node.Node{Kind: "tr", Children: []node.Node{
			{Kind: "td", Props: map[string]any{"class": "cell", "text": "Widget"}},
			{Kind: "td", Props: map[string]any{"class": "cell"}, Children: []node.Node{
				{Kind: "link", Props: map[string]any{"href": "/items/1", "text": "Open"}},
			}},
			{Kind: "td", Props: map[string]any{"class": "cell"}, Children: []node.Node{
				{Kind: "button", Props: map[string]any{"label": "Edit", "class": "btn"}},
			}},
		}}
	}
	tree := node.Node{Kind: "main", Props: map[string]any{"class": "page"}, Children: []node.Node{
		{Kind: "heading", Props: map[string]any{"level": 1, "text": "Inventory"}},
		{Kind: "section", Props: map[string]any{"label": "Items"}, Children: []node.Node{
			{Kind: "table", Props: map[string]any{"class": "tbl"}, Children: []node.Node{
				{Kind: "tbody", Children: rows},
			}},
		}},
	}}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = RenderNode(tree)
	}
}

func TestRenderNodeListTextFragmentChildren(t *testing.T) {
	tree := node.Node{
		Kind: "ul",
		Children: []node.Node{
			{
				Kind: "text",
				Children: []node.Node{
					{Kind: "li", Children: []node.Node{{Kind: "text", Props: map[string]any{"text": "a"}}}},
					{Kind: "li", Children: []node.Node{{Kind: "text", Props: map[string]any{"text": "b"}}}},
				},
			},
			{
				Kind: "text",
				Children: []node.Node{
					{Kind: "span", Props: map[string]any{"text": "c"}},
				},
			},
		},
	}
	got := string(RenderNode(tree))
	want := `<ul role="list"><li>a</li><li>b</li><li><span>c</span></li></ul>`
	if got != want {
		t.Fatalf("RenderNode(ul/text) = %q, want %q", got, want)
	}
	if got := string(RenderKind("ul", nil, []render.HTML{"<li>x</li>", "<span>y</span>"})); got != `<ul role="list"><li>x</li><li><span>y</span></li></ul>` {
		t.Fatalf("RenderKind(ul) = %q", got)
	}
	if got := string(RenderKind("div", nil, []render.HTML{"<span>z</span>"})); got != `<div><span>z</span></div>` {
		t.Fatalf("RenderKind(div) = %q", got)
	}
	if got := string(RenderNode(node.Node{Kind: "heading", Props: map[string]any{"level": 2, "id": "custom", "text": "Hi"}})); got != `<h2 id="custom">Hi</h2>` {
		t.Fatalf("RenderNode(heading with id) = %q", got)
	}
	if got := string(RenderNode(node.Node{Kind: "option", Props: map[string]any{"text": "A", "selected": true}})); got != `<option selected="selected" value="A">A</option>` {
		t.Fatalf("RenderNode(selected option) = %q", got)
	}
}
