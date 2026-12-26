package noderender

import (
	"maps"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/node"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
)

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

func TestRenderNodeUnknownKindLeavesTrace(t *testing.T) {
	assertContainsAll(t, string(RenderNode(node.Node{Kind: "mystery_kind"})), "mystery_kind")
}

func TestButtonNodeWithoutLabelDegrades(t *testing.T) {
	assertContainsAll(t, string(RenderNode(node.Node{Kind: "button"})), "<button", `aria-label="button"`)
	assertContainsAll(t, string(RenderNode(node.Node{Kind: "button", Props: map[string]any{"aria-label": "Close"}})), `aria-label="Close"`)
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
