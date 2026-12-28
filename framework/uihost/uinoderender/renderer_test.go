package uinoderender

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/uinodev1"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// mustContain fails t if want is not a substring of got.
func mustContain(t *testing.T, got render.HTML, want string) {
	t.Helper()
	if !strings.Contains(string(got), want) {
		t.Fatalf("expected output to contain %q\noutput: %s", want, got)
	}
}

// renderNode renders one single-node tree through a fresh renderer,
// failing the test on the error every happy-path mapping treats as
// fatal.
func renderNode(t *testing.T, n uinodev1.Node) render.HTML {
	t.Helper()
	h, err := New(context.Background(), nil).Render(tree(n))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return h
}

// staticResolver returns a resolver that maps every ref to a fixed namespaced
// URL; mirrors the shape the host's installed-route table produces.
func staticResolver(url string) ActionResolver {
	return func(ref string) (string, bool) {
		if ref == "" {
			return "", false
		}
		return url, true
	}
}

// keyResolver maps specific refs to specific URLs.
func keyResolver(m map[string]string) ActionResolver {
	return func(ref string) (string, bool) {
		u, ok := m[ref]
		return u, ok
	}
}

// --- Per-component golden-ish: assert on the real design-system marker ---

func TestRenderStackMapsToLayoutPrimitive(t *testing.T) {
	h := renderNode(t, uinodev1.Node{
		Component: uinodev1.CompStack,
		Props:     uinodev1.StackProps{Direction: "vertical", Gap: "md"},
	})
	mustContain(t, h, `data-cui-comp="ui-layout"`)
	mustContain(t, h, "fui-stack")
}

func TestRenderStackHorizontalMapsToCluster(t *testing.T) {
	h := renderNode(t, uinodev1.Node{
		Component: uinodev1.CompStack,
		Props:     uinodev1.StackProps{Direction: "horizontal"},
	})
	mustContain(t, h, "fui-cluster")
	mustContain(t, h, "fui-cluster--nowrap")
}

func TestRenderClusterMapsToLayoutPrimitive(t *testing.T) {
	h := renderNode(t, uinodev1.Node{
		Component: uinodev1.CompCluster, Props: uinodev1.ClusterProps{Gap: "sm"},
	})
	mustContain(t, h, "fui-cluster")
}

func TestRenderGridMapsToLayoutPrimitive(t *testing.T) {
	h := renderNode(t, uinodev1.Node{
		Component: uinodev1.CompGrid, Props: uinodev1.GridProps{Columns: 3, Gap: "md"},
	})
	mustContain(t, h, "fui-grid")
	mustContain(t, h, `data-min="18rem"`)
}

func TestRenderSectionMapsToHtmlSection(t *testing.T) {
	h := renderNode(t, uinodev1.Node{
		Component: uinodev1.CompSection,
		Props:     uinodev1.SectionProps{Title: "Dashboard", Subtitle: "sub"},
	})
	mustContain(t, h, "<section")
	mustContain(t, h, `aria-label="Dashboard"`)
	mustContain(t, h, `role="region"`)
}

func TestRenderSectionFallbackLabel(t *testing.T) {
	// A section with no title must still get an a11y label (html.Section
	// panics without one); the host supplies "Section".
	h := renderNode(t, uinodev1.Node{
		Component: uinodev1.CompSection, Props: uinodev1.SectionProps{},
	})
	mustContain(t, h, `aria-label="Section"`)
}

func TestRenderCardMapsToCardPrimitive(t *testing.T) {
	h := renderNode(t, uinodev1.Node{
		Component: uinodev1.CompCard, Props: uinodev1.CardProps{Title: "C", Elevation: "flat"},
	})
	mustContain(t, h, `data-cui-comp="ui-card"`)
	mustContain(t, h, ">C<")
}

func TestRenderDividerMapsToDividerPrimitive(t *testing.T) {
	h := renderNode(t, uinodev1.Node{Component: uinodev1.CompDivider, Props: uinodev1.DividerProps{}})
	mustContain(t, h, `data-cui-comp="ui-divider"`)
}

func TestRenderHeadingUsesHtmlHeading(t *testing.T) {
	h := renderNode(t, uinodev1.Node{
		Component: uinodev1.CompHeading, Props: uinodev1.HeadingProps{Level: 3, Text: "Hi"},
	})
	mustContain(t, h, "<h3")
	mustContain(t, h, ">Hi<")
}

func TestRenderInlineTextPrimitives(t *testing.T) {
	r := New(context.Background(), nil)
	cases := []struct {
		name string
		node uinodev1.Node
		tag  string
	}{
		{"paragraph", node(uinodev1.CompParagraph, uinodev1.ParagraphProps{Text: "p"}), "p"},
		{"strong", node(uinodev1.CompStrong, uinodev1.StrongProps{Text: "s"}), "strong"},
		{"em", node(uinodev1.CompEm, uinodev1.EmProps{Text: "e"}), "em"},
		{"code", node(uinodev1.CompCode, uinodev1.CodeProps{Text: "c"}), "code"},
		{"small", node(uinodev1.CompSmall, uinodev1.SmallProps{Text: "sm"}), "small"},
		{"text", node(uinodev1.CompText, uinodev1.TextProps{Text: "t"}), "span"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, err := r.Render(tree(c.node))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			mustContain(t, h, "<"+c.tag)
		})
	}
}

func TestRenderBadgeToneMapsToStatusVariant(t *testing.T) {
	r := New(context.Background(), nil)
	cases := []struct {
		tone string
		cls  string
	}{
		{"positive", "fui-badge--success"},
		{"negative", "fui-badge--danger"},
		{"warning", "fui-badge--warning"},
		{"info", "fui-badge--info"},
		{"neutral", "fui-badge--neutral"},
		{"", "fui-badge--neutral"},
	}
	for _, c := range cases {
		t.Run(c.tone, func(t *testing.T) {
			h, err := r.Render(tree(node(uinodev1.CompBadge, uinodev1.BadgeProps{Text: "x", Tone: c.tone})))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			mustContain(t, h, c.cls)
		})
	}
}

func TestRenderDetailListMapsToPrimitive(t *testing.T) {
	h := renderNode(t, node(uinodev1.CompDetailList, uinodev1.DetailListProps{
		Items: []uinodev1.DetailItem{{Label: "Name", Value: "Ada"}},
	}))
	mustContain(t, h, `data-cui-comp="ui-detail-list"`)
	mustContain(t, h, ">Name<")
	mustContain(t, h, ">Ada<")
}

func TestRenderKeyValueReusesDetailList(t *testing.T) {
	// key-value reuses the <dl> DetailList primitive (no distinct KV
	// component exists; both render label/value description rows).
	h := renderNode(t, node(uinodev1.CompKeyValue, uinodev1.KeyValueProps{
		Items: []uinodev1.KeyValueItem{{Key: "K", Value: "V"}},
	}))
	mustContain(t, h, `data-cui-comp="ui-detail-list"`)
	mustContain(t, h, ">K<")
	mustContain(t, h, ">V<")
}

func TestRenderStatCardMapsToPrimitive(t *testing.T) {
	h := renderNode(t, node(uinodev1.CompStatCard, uinodev1.StatCardProps{
		Label: "MRR", Value: "$1k", Unit: "USD", Trend: "up",
	}))
	mustContain(t, h, `data-cui-comp="ui-stat-card"`)
	mustContain(t, h, ">MRR<")
	mustContain(t, h, ">$1k USD<")
	mustContain(t, h, "fui-stat-card__trend--up")
}

func TestRenderImageMapsToHtmlImage(t *testing.T) {
	h := renderNode(t, node(uinodev1.CompImage, uinodev1.ImageProps{
		Src: "/assets/logo.png", Alt: "Logo",
	}))
	mustContain(t, h, "<img")
	mustContain(t, h, `src="/assets/logo.png"`)
	mustContain(t, h, `alt="Logo"`)
}

// --- DataTable panic-safety (design §9 named hazard) --------------------

func TestRenderDataTableMapsToPrimitive(t *testing.T) {
	h := renderNode(t, node(uinodev1.CompDataTable, uinodev1.DataTableProps{
		Columns: []uinodev1.DataColumn{{Key: "name", Label: "Name"}},
		Rows:    []uinodev1.DataRow{{Cells: []uinodev1.DataCell{{Text: "Ada"}}}},
	}))
	mustContain(t, h, `data-cui-comp="ui-data-table"`)
	mustContain(t, h, ">Name<")
	mustContain(t, h, ">Ada<")
}

func TestRenderDataTableEmptyColumns(t *testing.T) {
	// The validator rejects empty columns, but the renderer must be
	// panic-safe for a hand-built Tree too: empty columns render an
	// empty-state, never a panic (datatable.go:154).
	h := renderNode(t, node(uinodev1.CompDataTable, uinodev1.DataTableProps{
		Columns: nil,
	}))
	mustContain(t, h, "fui-empty-state")
}

func TestDataTableDupKeysErrNoPanic(t *testing.T) {
	// A hand-built Tree skips the validator; a repeated or empty column
	// key would panic inside headless.Table, so the renderer refuses it.
	for _, cols := range [][]uinodev1.DataColumn{
		{{Key: "a", Label: "First"}, {Key: "a", Label: "Second"}},
		{{Key: "", Label: "Blank"}},
	} {
		r := New(context.Background(), nil)
		_, err := r.Render(tree(node(uinodev1.CompDataTable, uinodev1.DataTableProps{
			Columns: cols,
			Rows:    []uinodev1.DataRow{{Cells: []uinodev1.DataCell{{Text: "x"}, {Text: "y"}}}},
		})))
		if err == nil {
			t.Fatalf("columns %v: want an error, got nil", cols)
		}
	}
}

func TestRenderDataTableEmptyRows(t *testing.T) {
	// Empty rows are handled by ui.DataTable itself; the renderer passes
	// them through and must not panic.
	h := renderNode(t, node(uinodev1.CompDataTable, uinodev1.DataTableProps{
		Columns: []uinodev1.DataColumn{{Key: "name", Label: "Name"}},
	}))
	mustContain(t, h, "ui-data-table")
	mustContain(t, h, "is-empty")
}

// The table's own words follow New's ctx, not only the renderer's.
func TestRenderDataTableEmptyInLocale(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", i18nui.TableNoResults.Key(), i18n.Message{Text: "Aucun résultat"})
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(cat, "en"))
	h, err := New(ctx, nil).Render(tree(node(uinodev1.CompDataTable, uinodev1.DataTableProps{
		Columns: []uinodev1.DataColumn{{Key: "name", Label: "Name"}},
	})))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	mustContain(t, h, "Aucun résultat")
}

// --- ActionRef resolution seam (design §9) -------------------------------

func TestRenderButtonActionRefResolves(t *testing.T) {
	r := New(context.Background(), keyResolver(map[string]string{"save": "/m/mod/save"}))
	h, err := r.Render(tree(uinodev1.Node{
		Component: uinodev1.CompButton,
		Props:     uinodev1.ButtonProps{Label: "Save", Variant: "primary"},
		ActionRef: "save",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	mustContain(t, h, `data-cui-rpc="/m/mod/save"`)
	mustContain(t, h, "fui-button--primary")
}

// TestRenderButtonDefaultVariantPrimary pins the site default: a
// button with no variant renders as primary.
func TestRenderButtonDefaultVariantPrimary(t *testing.T) {
	r := New(context.Background(), keyResolver(map[string]string{"save": "/m/mod/save"}))
	h, err := r.Render(tree(uinodev1.Node{
		Component: uinodev1.CompButton,
		Props:     uinodev1.ButtonProps{Label: "Save"},
		ActionRef: "save",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	mustContain(t, h, "fui-button--primary")
}

func TestRenderLinkActionRefResolvedToRpcURL(t *testing.T) {
	r := New(context.Background(), keyResolver(map[string]string{"act": "/m/mod/act"}))
	h, err := r.Render(tree(uinodev1.Node{
		Component: uinodev1.CompLink,
		Props:     uinodev1.LinkProps{Text: "Act"},
		ActionRef: "act",
	}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	mustContain(t, h, `data-cui-rpc="/m/mod/act"`)
	mustContain(t, h, `href="/m/mod/act"`)
}

func TestRenderLinkToPropIsHostRelativeHref(t *testing.T) {
	r := New(context.Background(), nil)
	h, err := r.Render(tree(node(uinodev1.CompLink, uinodev1.LinkProps{Text: "Home", To: "/home"})))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	mustContain(t, h, `href="/home"`)
	if strings.Contains(string(h), "data-cui-rpc") {
		t.Fatalf("a To-prop link must NOT carry data-cui-rpc (pure nav):\n%s", h)
	}
}

func TestRenderButtonUnresolvedFailsClosed(t *testing.T) {
	r := New(context.Background(), keyResolver(map[string]string{})) // resolves nothing
	_, err := r.Render(tree(uinodev1.Node{
		Component: uinodev1.CompButton,
		Props:     uinodev1.ButtonProps{Label: "Save"},
		ActionRef: "ghost",
	}))
	if err == nil {
		t.Fatal("unresolved action_ref must fail closed")
	}
	if !strings.Contains(err.Error(), "action_ref") {
		t.Fatalf("error should reference action_ref, got: %v", err)
	}
}

func TestRenderNilResolverFailsClosed(t *testing.T) {
	r := New(context.Background(), nil)
	_, err := r.Render(tree(uinodev1.Node{
		Component: uinodev1.CompButton,
		Props:     uinodev1.ButtonProps{Label: "Save"},
		ActionRef: "save",
	}))
	if err == nil {
		t.Fatal("nil resolver must fail closed on every ActionRef")
	}
}

// --- Full round trip: no module-supplied attribute survives -------------

func TestRoundTripRejectsForgedAttrs(t *testing.T) {
	// A module tries to forge data-cui-rpc + onclick + id. Validate
	// rejects the whole tree (DisallowUnknownFields), so Render is never
	// reached. This is the core §9 property: forged attrs are
	// unrepresentable, not merely dropped.
	bad := []string{
		`{"component":"heading","props":{"level":1,"text":"x","data-cui-rpc":"/evil"}}`,
		`{"component":"button","props":{"label":"x","onclick":"evil()"},"action_ref":"a"}`,
		`{"component":"divider","id":"evil","class":"evil"}`,
	}
	for _, j := range bad {
		_, err := uinodev1.Validate([]byte(j), uinodev1.DefaultLimits())
		if err == nil {
			t.Fatalf("forged-attr tree must be rejected by Validate: %s", j)
		}
	}
}

func TestRoundTripNoModuleAttrInOutput(t *testing.T) {
	// A clean, valid tree renders to markup where every id/class/aria is
	// host-assigned. No module-supplied id/class/data-*/on* can appear
	// because the wire type cannot carry them.
	r := New(context.Background(), staticResolver("/m/mod/x"))
	treeJSON := `{
		"component": "section",
		"props": {"title": "Dashboard"},
		"children": [
			{"component": "heading", "props": {"level": 2, "text": "Stats"}},
			{"component": "card", "props": {"title": "Revenue"}, "children": [
				{"component": "stat-card", "props": {"label": "MRR", "value": "$1k", "trend": "up"}},
				{"component": "button", "props": {"label": "Refresh"}, "action_ref": "refresh"}
			]}
		]
	}`
	tt, err := uinodev1.Validate([]byte(treeJSON), uinodev1.DefaultLimits())
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	h, err := r.Render(tt)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	out := string(h)
	for _, banned := range []string{
		"onclick", // on* handlers
		"onload",
		"data-cui-", // the only legit data-cui-rpc comes from our resolver;
		// presence of OTHER data-cui-* would be a forge, but our output
		// legitimately has data-cui-comp (component markers) and the one
		// data-cui-rpc we assigned. We assert the FORGED value is absent
		// below instead.
		"javascript:",
	} {
		if strings.Contains(out, banned) {
			// data-cui-comp / data-cui-rpc are host-emitted; only flag
			// truly forged keys. Re-check precisely:
			if banned == "data-cui-" {
				continue // handled by the precise checks below
			}
			t.Fatalf("output must not contain %q:\n%s", banned, out)
		}
	}
	// The one data-cui-rpc present must be OUR assigned URL, nothing else.
	if !strings.Contains(out, `data-cui-rpc="/m/mod/x"`) {
		t.Fatalf("the button's action_ref must resolve to the host URL:\n%s", out)
	}
	// No module-supplied id leaked (ids in output are host-derived from
	// heading text via slugify, those are fine; assert no id="evil").
	if strings.Contains(out, `id="evil"`) {
		t.Fatalf("module-supplied id leaked into output:\n%s", out)
	}
}

// --- Fuzz-ish: every component with minimal valid props, no panic --------

func TestRenderAllComponentsNoPanic(t *testing.T) {
	r := New(context.Background(), staticResolver("/m/mod/rpc"))
	nodes := []uinodev1.Node{
		node(uinodev1.CompStack, uinodev1.StackProps{}),
		node(uinodev1.CompCluster, uinodev1.ClusterProps{}),
		node(uinodev1.CompGrid, uinodev1.GridProps{}),
		node(uinodev1.CompSection, uinodev1.SectionProps{}),
		node(uinodev1.CompCard, uinodev1.CardProps{}),
		node(uinodev1.CompDivider, uinodev1.DividerProps{}),
		node(uinodev1.CompHeading, uinodev1.HeadingProps{Level: 1, Text: "x"}),
		node(uinodev1.CompParagraph, uinodev1.ParagraphProps{Text: "x"}),
		node(uinodev1.CompText, uinodev1.TextProps{Text: "x"}),
		node(uinodev1.CompStrong, uinodev1.StrongProps{Text: "x"}),
		node(uinodev1.CompEm, uinodev1.EmProps{Text: "x"}),
		node(uinodev1.CompCode, uinodev1.CodeProps{Text: "x"}),
		node(uinodev1.CompSmall, uinodev1.SmallProps{Text: "x"}),
		node(uinodev1.CompBadge, uinodev1.BadgeProps{Text: "x"}),
		node(uinodev1.CompDetailList, uinodev1.DetailListProps{
			Items: []uinodev1.DetailItem{{Label: "L", Value: "V"}},
		}),
		node(uinodev1.CompKeyValue, uinodev1.KeyValueProps{
			Items: []uinodev1.KeyValueItem{{Key: "K", Value: "V"}},
		}),
		node(uinodev1.CompStatCard, uinodev1.StatCardProps{Label: "L", Value: "V"}),
		// Empty-columns data-table is the named panic hazard; must NOT panic.
		node(uinodev1.CompDataTable, uinodev1.DataTableProps{}),
		node(uinodev1.CompDataTable, uinodev1.DataTableProps{
			Columns: []uinodev1.DataColumn{{Key: "k", Label: "L"}},
		}),
		{Component: uinodev1.CompButton, Props: uinodev1.ButtonProps{Label: "x"}, ActionRef: "a"},
		node(uinodev1.CompLink, uinodev1.LinkProps{Text: "x", To: "/x"}),
		{Component: uinodev1.CompLink, Props: uinodev1.LinkProps{Text: "x"}, ActionRef: "a"},
		node(uinodev1.CompImage, uinodev1.ImageProps{Src: "/x.png", Alt: "x"}),
	}
	for i, n := range nodes {
		t.Run(string(n.Component)+"#"+strconv.Itoa(i), func(t *testing.T) {
			// If a framework/ui primitive panics on a minimal-but-valid
			// node, this test fails, surfacing the bug rather than
			// masking it. The datatable empty-columns case is the
			// specific hazard §9 names; the renderer guards it.
			h, err := r.Render(tree(n))
			if err != nil {
				// An error is acceptable ONLY for unresolved action_refs.
				// Here every action_ref resolves via staticResolver, so
				// no error is expected.
				t.Fatalf("unexpected error for %s: %v", n.Component, err)
			}
			if len(h) == 0 {
				t.Fatalf("empty output for %s", n.Component)
			}
		})
	}
}

// --- helpers -------------------------------------------------------------

func tree(root uinodev1.Node) *uinodev1.Tree { return &uinodev1.Tree{Root: root} }

func node(c uinodev1.Component, p uinodev1.Props) uinodev1.Node {
	return uinodev1.Node{Component: c, Props: p}
}

func TestSweepSeoUnknownComponentErrors(t *testing.T) {
	h, err := New(context.Background(), nil).Render(tree(uinodev1.Node{Component: uinodev1.Component("marquee")}))
	if err == nil || h != "" {
		t.Fatalf("unknown component: html %q, err %v; want no html and an error", h, err)
	}
}

func TestSweepSeoNilTreeErrors(t *testing.T) {
	if _, err := New(context.Background(), nil).Render(nil); err == nil {
		t.Fatal("a nil tree rendered without an error")
	}
}

func TestSweepSeoChildErrorRejectsWholeTree(t *testing.T) {
	root := uinodev1.Node{
		Component: uinodev1.CompStack,
		Props:     uinodev1.StackProps{Direction: "vertical"},
		Children: []uinodev1.Node{
			node(uinodev1.CompParagraph, uinodev1.ParagraphProps{Text: "kept?"}),
			{Component: uinodev1.CompButton, Props: uinodev1.ButtonProps{Label: "Go"}, ActionRef: "ghost"},
		},
	}
	h, err := New(context.Background(), staticResolver("")).Render(tree(root))
	if err == nil || h != "" {
		t.Fatalf("a failing child: html %q, err %v; want no html and an error", h, err)
	}
}

func TestSweepSeoEmptyOrBlankActionRefErrors(t *testing.T) {
	always := func(string) (string, bool) { return "/m/x", true }
	blank := func(string) (string, bool) { return "", true }
	refused := func(string) (string, bool) { return "/m/x", false }
	for name, c := range map[string]struct {
		ref     string
		resolve ActionResolver
	}{"empty ref": {"", always}, "blank url": {"save", blank}, "refused": {"save", refused}} {
		_, err := New(context.Background(), c.resolve).Render(tree(uinodev1.Node{
			Component: uinodev1.CompButton, Props: uinodev1.ButtonProps{Label: "Save"}, ActionRef: c.ref,
		}))
		if err == nil {
			t.Errorf("%s: rendered a button with no URL", name)
		}
	}
}

func TestSweepSeoDataTableDropsExtraCells(t *testing.T) {
	h, err := New(context.Background(), nil).Render(tree(node(uinodev1.CompDataTable, uinodev1.DataTableProps{
		Columns: []uinodev1.DataColumn{{Key: "a", Label: "A"}},
		Rows:    []uinodev1.DataRow{{Cells: []uinodev1.DataCell{{Text: "first"}, {Text: "overflow"}}}},
	})))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(h), ">first<") || strings.Contains(string(h), "overflow") {
		t.Fatalf("want the first cell only:\n%s", h)
	}
}

func TestSweepSeoKeyValueKeyIsTheLabel(t *testing.T) {
	h, err := New(context.Background(), nil).Render(tree(node(uinodev1.CompKeyValue, uinodev1.KeyValueProps{
		Items: []uinodev1.KeyValueItem{{Key: "Kterm", Value: "Vvalue"}},
	})))
	if err != nil {
		t.Fatal(err)
	}
	if k, v := strings.Index(string(h), ">Kterm<"), strings.Index(string(h), ">Vvalue<"); k < 0 || v < k {
		t.Fatalf("the key is not the row's term:\n%s", h)
	}
}

func TestSweepSeoGridColumnsMapToMin(t *testing.T) {
	for cols, want := range map[int]string{0: "", -1: "", 1: "60rem", 3: "18rem", 5: "10rem", 6: "8rem", 12: "8rem"} {
		if got := gridMinForColumns(cols); got != want {
			t.Errorf("gridMinForColumns(%d) = %q, want %q", cols, got, want)
		}
	}
}

func TestSweepSeoCardAndTrendMapping(t *testing.T) {
	if cardVariant("flat") == cardVariant("high") || cardVariant("low") != cardVariant("") {
		t.Error("card elevation: flat must differ from the elevated default that low, high and empty share")
	}
	if statDirection("up") == statDirection("") || statDirection("down") == statDirection("") || statDirection("flat") != statDirection("") {
		t.Error("stat trend: up and down must differ from the flat default")
	}
}
