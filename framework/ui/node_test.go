package ui

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

func assertNodeMatchesHTML(t *testing.T, name string, got, want render.HTML) {
	t.Helper()
	if got != want {
		t.Errorf("%s byte-for-byte mismatch:\ngot:  %s\nwant: %s", name, got, want)
	}
}

func assertPanics(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s: expected panic, got none", name)
		}
	}()
	fn()
}

func TestNodeBuildersMatchMarkupContracts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	testLayoutNodesParity(t)
	testActionNodesParity(t, ctx)
	testDataTableNodesParity(t, ctx)
	testHeroAndStatStripNodesParity(t)
}

func testLayoutNodesParity(t *testing.T) {
	t.Helper()
	childHTML := html.Paragraph(html.TextConfig{}, render.Text("hello"))
	childNode := html.ParagraphNode(html.TextConfig{}, render.TextNode("hello"))

	for _, cfg := range []ContainerConfig{
		{Width: ContainerPage},
		{Width: ContainerNarrow, Class: "x"},
		{Class: " wide "},
		{Pad: ContainerPadPage, Class: " wide "},
		{Start: true, Class: "   "},
		{Width: ContainerWide, Pad: ContainerPadPage, Start: true, ID: "c1", ExtraAttrs: html.Attrs{"aria-label": "Main", "data-z": "1"}},
		{As: "section", Pad: ContainerPadEnd},
		{As: "div onclick=alert(1)"},
		{As: "br"},
	} {
		assertNodeMatchesHTML(t, "ContainerNode", render.Render(ContainerNode(cfg, childNode)), Container(cfg, childHTML))
	}

	for _, cfg := range []StackConfig{
		{Gap: GapSM, Align: AlignCenter, Justify: JustifyBetween, TrimMargins: true, Screen: true, StickyHeader: true, Class: "custom", ID: "st1", ExtraAttrs: html.Attrs{"aria-label": "Col", "data-s": "1"}},
		{Gap: Gap(`sm" data-probe="injected`), Align: Align(`center" onclick="alert(1)`), Justify: Justify(`end" onmouseover="x`)},
		{Gap: Gap("md")},
	} {
		got := render.Render(StackNode(cfg, childNode))
		assertNodeMatchesHTML(t, "StackNode", got, Stack(cfg, childHTML))
		if strings.Contains(string(got), "data-probe=") || strings.Contains(string(got), "onclick=") {
			t.Errorf("StackNode allowed attribute injection: %s", got)
		}
	}

	for _, cfg := range []ClusterConfig{
		{Gap: GapXS, Align: AlignCenter, Justify: JustifyEnd, NoWrap: true, Shrink: true, Class: "row", ID: "cl1", ExtraAttrs: html.Attrs{"aria-label": "Row", "data-c": "2"}},
		{Gap: Gap(`xs" data-probe="injected`)},
	} {
		got := render.Render(ClusterNode(cfg, childNode))
		assertNodeMatchesHTML(t, "ClusterNode", got, Cluster(cfg, childHTML))
		if strings.Contains(string(got), "data-probe=") {
			t.Errorf("ClusterNode allowed attribute injection: %s", got)
		}
	}

	for _, cfg := range []GridConfig{
		{Gap: GapSM, Min: "12rem", Fill: true, Class: "cards", ID: "g1", ExtraAttrs: html.Attrs{"aria-label": "Grid", "data-g": "3"}},
		{Gap: Gap(`sm" data-probe="injected`)},
	} {
		got := render.Render(GridNode(cfg, childNode))
		assertNodeMatchesHTML(t, "GridNode", got, Grid(cfg, childHTML))
		if strings.Contains(string(got), "data-probe=") {
			t.Errorf("GridNode allowed attribute injection: %s", got)
		}
	}

	for _, cfg := range []StatusBadgeConfig{
		{Label: "healthy", Variant: StatusSuccess, Dot: true, Class: "pill", ID: "b1", ExtraAttrs: html.Attrs{"aria-label": "Status", "data-b": "1"}},
		{Label: "pending"},
		{Label: "spaced", Class: " x "},
		{Label: "blank", Class: "   "},
	} {
		assertNodeMatchesHTML(t, "StatusBadgeNode", render.Render(StatusBadgeNode(cfg)), StatusBadge(cfg))
	}
}

func testActionNodesParity(t *testing.T, ctx context.Context) {
	t.Helper()
	for _, cfg := range []ToggleActionConfig{
		{Ctx: ctx, Endpoint: "/api/items/7/favorite", IdleLabel: "Star", CommittedLabel: "Starred", AllowUntoggle: true, Variant: ButtonSecondary, Size: ButtonSizeSmall, ExtraAttrs: html.Attrs{"data-bench-fav": "7", "data-action-mount": "blocked"}},
		{Ctx: ctx, Endpoint: "/api/items/7/favorite", UntoggleEndpoint: "/api/items/7/unfavorite", Method: "PUT", IdleLabel: "Pin", CommittedLabel: "Pinned", Committed: true, Group: "pins", Disabled: true, ID: "pin-7", Class: "extra", FailedText: "Failed!", ExtraAttrs: html.Attrs{"aria-label": "Pin item 7"}},
		{Ctx: ctx, Endpoint: "/api/items/7/star", IdleLabel: "Star", CommittedLabel: "Starred", IdleIcon: render.HTML("<svg></svg>"), CommittedIcon: render.HTML("<svg></svg>")},
	} {
		got := render.Render(ToggleActionNode(cfg))
		assertNodeMatchesHTML(t, "ToggleActionNode", got, ToggleAction(cfg))
		if !strings.Contains(string(got), `data-hui-action-status=""`) {
			t.Errorf("ToggleActionNode missing live status region: %s", got)
		}
	}

	act := interactive.Post("/api/items/7/archive").
		WithConfirmDialog(interactive.Confirm{
			Title:   "Archive svc?",
			Message: "Removes service.",
			Accept:  "Archive",
			Danger:  true,
		}).
		OnSuccessToast("Archived").
		OnSuccess(interactive.Navigate("/first"), interactive.Navigate("/catalog"))

	for _, cfg := range []ButtonConfig{
		{Label: "Archive", Variant: ButtonDanger, Size: ButtonSizeSmall, Action: act, ExtraAttrs: html.Attrs{"data-bench-archive": "7", "data-action-mount": "blocked", "onclick": "alert(1)", "type": "submit"}},
		{Label: "Save", Variant: ButtonPrimary, Type: "submit", QuietUntilDirty: true, Disabled: true, AriaLabel: "Save changes", ID: "save-btn", Class: " wide "},
		{Label: "Override", Variant: ButtonSecondary, Action: interactive.Post("/api/orig"), ExtraAttrs: html.Attrs{"data-cui-rpc": "/api/override", "data-test": "btn", "data-action-mount": "blocked"}},
		{Label: "DualAria", Variant: ButtonSecondary, ExtraAttrs: html.Attrs{"aria-label": "a", "Aria-Label": "b"}},
	} {
		got := render.Render(ButtonNode(cfg))
		assertNodeMatchesHTML(t, "ButtonNode", got, Button(cfg))
		if strings.Contains(string(got), "data-action-mount") || strings.Contains(string(got), "onclick=") {
			t.Errorf("ButtonNode leaked refused attribute: %s", got)
		}
	}
}

func testDataTableNodesParity(t *testing.T, ctx context.Context) {
	t.Helper()
	tableCols := []Column{
		{Key: "sel", Header: "Select", SelectAll: "svc-sel", Phone: PhoneLead},
		{Key: "name", Header: "Service", Sortable: true, RowHeader: true, Phone: PhoneTitle},
		{Key: "latency", Header: "Latency", Sortable: true, Align: "end", Phone: PhoneEnd},
	}
	q := map[string][]string{"q": {"alpha"}}
	for _, resp := range []ResponsiveMode{ResponsiveScroll, ResponsiveCards, ResponsiveRows} {
		htmlDT := DataTableRows(DataTableConfig{
			Ctx:        ctx,
			Caption:    "Services (Prod)",
			Summary:    "1–1 of 1",
			Path:       "/catalog",
			Query:      q,
			SortBy:     "name",
			SortDir:    SortAsc,
			Responsive: resp,
			Flush:      true,
			ID:         "tbl-1",
			Class:      "custom-tbl",
			ExtraAttrs: html.Attrs{"aria-label": "Tbl", "data-t": "1"},
		}, tableCols, []Row{{
			ID: "svc-7",
			Cells: map[string]render.HTML{
				"sel":     render.HTML(`<input type="checkbox">`),
				"name":    html.Link(html.LinkConfig{Href: "/items/7", Text: "Alpha"}),
				"latency": render.Text("12 ms"),
			},
		}})
		nodeDT := render.Render(DataTableNode(DataTableNodeConfig{
			Ctx:        ctx,
			Caption:    "Services (Prod)",
			Summary:    "1–1 of 1",
			Columns:    tableCols,
			Path:       "/catalog",
			Query:      q,
			SortBy:     "name",
			SortDir:    SortAsc,
			Responsive: resp,
			Flush:      true,
			ID:         "tbl-1",
			Class:      "custom-tbl",
			ExtraAttrs: html.Attrs{"aria-label": "Tbl", "data-t": "1"},
			Rows: []NodeRow{{
				ID: "svc-7",
				Cells: []render.Node{
					render.HTML(`<input type="checkbox">`),
					html.LinkNode(html.LinkConfig{Href: "/items/7", Text: "Alpha"}),
					render.Group(render.IntNode(12), render.TextNode(" ms")),
				},
			}},
		}))
		assertNodeMatchesHTML(t, "DataTableNode("+string(resp)+")", nodeDT, htmlDT)

		streamDT := render.Render(DataTableNode(DataTableNodeConfig{
			Ctx:        ctx,
			Caption:    "Services (Prod)",
			Summary:    "1–1 of 1",
			Columns:    tableCols,
			Path:       "/catalog",
			Query:      q,
			SortBy:     "name",
			SortDir:    SortAsc,
			Responsive: resp,
			Flush:      true,
			ID:         "tbl-1",
			Class:      "custom-tbl",
			ExtraAttrs: html.Attrs{"aria-label": "Tbl", "data-t": "1"},
			RowCount:   1,
			RenderRow: func(_ int, rw *DataTableRowWriter) {
				rw.Start("svc-7")
				rw.Cell(0, func(w *render.Buf) { w.WriteString(`<input type="checkbox">`) })
				rw.Cell(1, func(w *render.Buf) { html.LinkNode(html.LinkConfig{Href: "/items/7", Text: "Alpha"}).RenderTo(w) })
				rw.Cell(2, func(w *render.Buf) { w.WriteInt(12); w.WriteString(" ms") })
				rw.End()
			},
		}))
		assertNodeMatchesHTML(t, "DataTableNode.RenderRow("+string(resp)+")", streamDT, htmlDT)
	}
}

func testHeroAndStatStripNodesParity(t *testing.T) {
	t.Helper()
	assertNodeMatchesHTML(t, "HeroNode",
		render.Render(HeroNode(HeroNodeConfig{Eyebrow: "New", Title: "GoFastr &amp; Go", Subtitle: "Fast SSR", Lede: render.HTML(""), Media: render.HTML(""), Footer: render.HTML(""), ExtraAttrs: html.Attrs{"data-h": "1"}})),
		Hero(HeroConfig{Eyebrow: "New", Title: "GoFastr &amp; Go", Subtitle: "Fast SSR", Lede: "", Media: "", Footer: "", ExtraAttrs: html.Attrs{"data-h": "1"}}),
	)
	// ResponsiveCards with missing trailing cell must not emit empty value wrapper.
	missCols := []Column{{Key: "a", Header: "A"}, {Key: "b", Header: "B"}}
	assertNodeMatchesHTML(t, "DataTableNode ResponsiveCards missing cell",
		render.Render(DataTableNode(DataTableNodeConfig{
			Columns:    missCols,
			Responsive: ResponsiveCards,
			Rows:       []NodeRow{{ID: "r1", Cells: []render.Node{render.TextNode("only-a")}}},
		})),
		DataTableRows(DataTableConfig{
			Responsive: ResponsiveCards,
		}, missCols, []Row{{ID: "r1", Cells: map[string]render.HTML{"a": render.Text("only-a")}}}),
	)
	assertNodeMatchesHTML(t, "StatStripNode",
		render.Render(StatStripNode(StatStripNodeConfig{
			Label: "Metrics",
			ID:    "ss1",
			Cells: []render.Node{StatCardNode(StatCardConfig{Label: "RPS", Value: "1,591", Plain: true})},
		})),
		StatStrip(StatStripConfig{
			Label: "Metrics",
			ID:    "ss1",
			Cells: []render.HTML{StatCard(StatCardConfig{Label: "RPS", Value: "1,591", Plain: true})},
		}),
	)
}

func TestNodeBuildersValidationParity(t *testing.T) {
	t.Parallel()
	assertPanics(t, "ToggleActionNode identical labels", func() {
		ToggleActionNode(ToggleActionConfig{Endpoint: "/api/a", IdleLabel: "Star", CommittedLabel: "star"})
	})
	assertPanics(t, "ToggleActionNode bad method", func() {
		ToggleActionNode(ToggleActionConfig{Endpoint: "/api/a", Method: "GET", IdleLabel: "Star", CommittedLabel: "Starred"})
	})
	assertPanics(t, "ToggleActionNode cross-origin endpoint", func() {
		ToggleActionNode(ToggleActionConfig{Endpoint: "https://evil.example/x", IdleLabel: "Star", CommittedLabel: "Starred"})
	})
	assertPanics(t, "ToggleActionNode cross-origin untoggle", func() {
		ToggleActionNode(ToggleActionConfig{Endpoint: "/api/a", UntoggleEndpoint: "https://evil.example/x", IdleLabel: "Star", CommittedLabel: "Starred"})
	})
	assertPanics(t, "ButtonNode cross-origin RPC", func() {
		render.Render(ButtonNode(ButtonConfig{Label: "Go", Action: interactive.Post("https://evil.example/rpc")}))
	})
	assertPanics(t, "ButtonNode disabled in ExtraAttrs", func() {
		render.Render(ButtonNode(ButtonConfig{Label: "Go", ExtraAttrs: html.Attrs{"disabled": ""}}))
	})
	assertPanics(t, "ButtonNode invalid RPC method in Action", func() {
		render.Render(ButtonNode(ButtonConfig{Label: "Go", ExtraAttrs: html.Attrs{"data-cui-rpc": "/api/a", "data-cui-rpc-method": "TRACE"}}))
	})
	assertPanics(t, "DataTableNode missing column key", func() {
		DataTableNode(DataTableNodeConfig{Columns: []Column{{Header: "NoKey"}}})
	})
	assertPanics(t, "DataTableNode CaptionHidden without Caption", func() {
		DataTableNode(DataTableNodeConfig{Columns: []Column{{Key: "a", Header: "A"}}, CaptionHidden: true})
	})
	assertPanics(t, "DataTableNode ResponsiveRows without PhoneTitle", func() {
		DataTableNode(DataTableNodeConfig{Columns: []Column{{Key: "a", Header: "A"}}, Responsive: ResponsiveRows})
	})
	assertPanics(t, "DataTableNode external Path", func() {
		DataTableNode(DataTableNodeConfig{Columns: []Column{{Key: "a", Header: "A", Sortable: true}}, Path: "https://evil.example/x"})
	})
	assertPanics(t, "DataTableNode Path with query", func() {
		DataTableNode(DataTableNodeConfig{Columns: []Column{{Key: "a", Header: "A", Sortable: true}}, Path: "/catalog?x=1"})
	})
	assertPanics(t, "DataTableNode duplicate column keys", func() {
		DataTableNode(DataTableNodeConfig{Columns: []Column{{Key: "a", Header: "A"}, {Key: "a", Header: "B"}}})
	})
	assertPanics(t, "CardNode HeadingLevel 7", func() {
		CardNode(CardNodeConfig{Heading: "Hi", HeadingLevel: 7})
	})
	assertPanics(t, "CollapsibleNode newline Name", func() {
		CollapsibleNode(CollapsibleConfig{Summary: "Specs", Name: "bad\nname"})
	})
	assertPanics(t, "StatCardNode invalid Direction", func() {
		StatCardNode(StatCardConfig{Label: "L", Value: "1", Direction: "sideways"})
	})
}

func TestBlockNodesMatchHTMLBuilders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cardHTML := Card(CardConfig{
		Heading:      "Alpha",
		HeadingLevel: 1,
		Description:  "Compute service",
		ID:           "svc-card",
		ExtraAttrs:   html.Attrs{"aria-label": "Service", "data-card": "1"},
		Action:       StatusBadge(StatusBadgeConfig{Label: "live", Variant: StatusSuccess}),
	}, html.Paragraph(html.TextConfig{}, render.Text("hello")))
	cardNodeHTML := render.Render(CardNode(CardNodeConfig{
		Heading:      "Alpha",
		HeadingLevel: 1,
		Description:  "Compute service",
		ID:           "svc-card",
		ExtraAttrs:   html.Attrs{"aria-label": "Service", "data-card": "1"},
		Action:       StatusBadgeNode(StatusBadgeConfig{Label: "live", Variant: StatusSuccess}),
	}, html.ParagraphNode(html.TextConfig{}, render.TextNode("hello"))))
	assertNodeMatchesHTML(t, "CardNode", cardNodeHTML, cardHTML)
	assertNodeMatchesHTML(t, "CardNode empty slots",
		render.Render(CardNode(CardNodeConfig{Heading: "Empty", Action: render.HTML(""), Footer: render.HTML("")}, render.HTML(""))),
		Card(CardConfig{Heading: "Empty"}, ""),
	)
	for _, cls := range []string{" x ", "   "} {
		assertNodeMatchesHTML(t, "CardNode trimmed class",
			render.Render(CardNode(CardNodeConfig{Heading: "Trim", Class: cls}, render.TextNode("body"))),
			Card(CardConfig{Heading: "Trim", Class: cls}, render.Text("body")),
		)
		assertNodeMatchesHTML(t, "StatCardNode trimmed class",
			render.Render(StatCardNode(StatCardConfig{Label: "Latency", Value: "12 ms", Class: cls})),
			StatCard(StatCardConfig{Label: "Latency", Value: "12 ms", Class: cls}),
		)
	}

	colHTML := Collapsible(CollapsibleConfig{Summary: "Specs", ID: "spec-1", Open: true, Name: "grp", ExtraAttrs: html.Attrs{"aria-label": "Specs", "data-c": "1"}}, html.Paragraph(html.TextConfig{}, render.Text("details")))
	colNodeHTML := render.Render(CollapsibleNode(CollapsibleConfig{Summary: "Specs", ID: "spec-1", Open: true, Name: "grp", ExtraAttrs: html.Attrs{"aria-label": "Specs", "data-c": "1"}}, html.ParagraphNode(html.TextConfig{}, render.TextNode("details"))))
	assertNodeMatchesHTML(t, "CollapsibleNode", colNodeHTML, colHTML)
	assertNodeMatchesHTML(t, "CollapsibleNode empty",
		render.Render(CollapsibleNode(CollapsibleConfig{Summary: "Empty"}, render.HTML(""))),
		Collapsible(CollapsibleConfig{Summary: "Empty"}, ""),
	)
	assertNodeMatchesHTML(t, "CollapsibleNode owned",
		render.Render(CollapsibleNode(CollapsibleConfig{Summary: "Owned"}, headless.Own(render.HTML("<p>owned</p>")))),
		Collapsible(CollapsibleConfig{Summary: "Owned"}, headless.Own(render.HTML("<p>owned</p>"))),
	)

	scHTML := StatCard(StatCardConfig{Label: "Latency", Value: "12 ms", Plain: true, ID: "sc-1", ExtraAttrs: html.Attrs{"aria-label": "Latency", "data-sc": "1"}})
	scNodeHTML := render.Render(StatCardNode(StatCardConfig{Label: "Latency", Value: "12 ms", Plain: true, ID: "sc-1", ExtraAttrs: html.Attrs{"aria-label": "Latency", "data-sc": "1"}}))
	assertNodeMatchesHTML(t, "StatCardNode", scNodeHTML, scHTML)

	mdHTML := Markdown(MarkdownConfig{Ctx: ctx, Source: "# Title\n\nHello **world**."})
	mdNodeHTML := render.Render(MarkdownNode(MarkdownConfig{Ctx: ctx, Source: "# Title\n\nHello **world**."}))
	assertNodeMatchesHTML(t, "MarkdownNode", mdNodeHTML, mdHTML)

	codeBlockIDRe := regexp.MustCompile(`ui-code-block-[0-9]+`)
	mdCodeHTML := render.HTML(codeBlockIDRe.ReplaceAllString(string(Markdown(MarkdownConfig{Ctx: ctx, Source: "```go\nfmt.Println(1)\n```"})), "ui-code-block-N"))
	mdCodeNode := render.HTML(codeBlockIDRe.ReplaceAllString(string(render.Render(MarkdownNode(MarkdownConfig{Ctx: ctx, Source: "```go\nfmt.Println(1)\n```"}))), "ui-code-block-N"))
	assertNodeMatchesHTML(t, "MarkdownNode fenced code", mdCodeNode, mdCodeHTML)
}

func TestContainerNodeTagSafetyAndWidths(t *testing.T) {
	t.Parallel()
	cases := []ContainerConfig{
		{Width: ContainerNarrow},
		{Width: ContainerWide, Pad: ContainerPadPage, Start: true, Class: "extra"},
		{Width: ContainerPage, As: "section", ID: "sec"},
		{As: "div onclick=alert(1)"},
	}
	for _, cfg := range cases {
		want := Container(cfg, render.HTML("<p>body</p>"))
		got := render.Render(ContainerNode(cfg, render.HTML("<p>body</p>")))
		assertNodeMatchesHTML(t, "ContainerNode", got, want)
		if strings.Contains(string(got), "onclick=") {
			t.Errorf("ContainerNode allowed unsafe tag injection: %s", got)
		}
	}
}

func TestButtonNodeActionExtraAttrsOverride(t *testing.T) {
	t.Parallel()
	cfg := ButtonConfig{
		Label:   "Save",
		Variant: ButtonPrimary,
		Action:  interactive.Post("/api/orig"),
		ExtraAttrs: html.Attrs{
			"data-cui-rpc": "/api/override",
			"data-test":    "btn",
		},
	}
	assertNodeMatchesHTML(t, "ButtonNode override", render.Render(ButtonNode(cfg)), Button(cfg))
}

func TestDataTableNodeSortableHeaders(t *testing.T) {
	t.Parallel()
	q := map[string][]string{"q": {"alpha"}}
	cols := []Column{
		{Key: "name", Header: "Name", Sortable: true, RowHeader: true},
		{Key: "latency", Header: "Latency", Sortable: true, Align: "right"},
	}
	want := DataTableRows(DataTableConfig{
		Caption: "Services",
		Path:    "/catalog",
		Query:   q,
		SortBy:  "name",
		SortDir: SortAsc,
	}, cols, []Row{
		{ID: "r1", Cells: map[string]render.HTML{"name": render.Text("Alpha"), "latency": render.Text("12ms")}},
	})
	got := render.Render(DataTableNode(DataTableNodeConfig{
		Caption: "Services",
		Columns: cols,
		Rows: []NodeRow{
			{ID: "r1", Cells: []render.Node{render.TextNode("Alpha"), render.TextNode("12ms")}},
		},
		Path:    "/catalog",
		Query:   q,
		SortBy:  "name",
		SortDir: SortAsc,
	}))
	assertNodeMatchesHTML(t, "DataTableNode sortable", got, want)

	assertPanics(t, "DataTableNode surplus cells", func() {
		_ = render.Render(DataTableNode(DataTableNodeConfig{
			Caption: "Services",
			Columns: cols,
			Rows: []NodeRow{
				{ID: "r1", Cells: []render.Node{render.TextNode("Alpha"), render.TextNode("12ms"), render.TextNode("extra")}},
			},
		}))
	})
}

func TestEmptyLazyNodesMatchHTMLBuildersAndRenderOnce(t *testing.T) {
	t.Parallel()
	noop := render.Func(func(*render.Buf) {})
	heroWant := Hero(HeroConfig{
		Eyebrow:  "Ops",
		Title:    "Fallback Hero",
		Subtitle: "Fallback subtitle",
	})
	heroGot := render.Render(HeroNode(HeroNodeConfig{
		Eyebrow:  "Ops",
		Title:    "Fallback Hero",
		Subtitle: "Fallback subtitle",
		Lede:     render.Group(),
		Media:    render.TextNode(""),
		Actions:  []render.Node{noop, render.Group()},
		Footer:   noop,
	}))
	assertNodeMatchesHTML(t, "HeroNode empty lazy slots", heroGot, heroWant)

	calls := 0
	ledeOnce := render.Func(func(w *render.Buf) {
		calls++
		w.WriteString("once")
	})
	_ = render.Render(HeroNode(HeroNodeConfig{Title: "Once", Lede: ledeOnce}))
	if calls != 1 {
		t.Errorf("HeroNode rendered lazy Lede %d times, want 1", calls)
	}

	cardWant := Card(CardConfig{Heading: "Empty Lazy", Description: "Desc"})
	cardGot := render.Render(CardNode(CardNodeConfig{
		Heading:        "Empty Lazy",
		Description:    "Desc",
		Header:         render.Group(),
		HeadingContent: render.TextNode(""),
		Action:         noop,
		Footer:         render.Group(),
	}))
	assertNodeMatchesHTML(t, "CardNode empty lazy slots", cardGot, cardWant)

	statCfg := StatCardConfig{Label: "Latency", Value: "4ms", Plain: true, Tile: false, Class: "metric"}
	assertNodeMatchesHTML(t, "StatCardNode plain+class", render.Render(StatCardNode(statCfg)), StatCard(statCfg))
}

func TestDataTableNodeOwnership(t *testing.T) {
	t.Parallel()
	cols := []Column{{Key: "a", Header: "A", Phone: PhoneTitle}, {Key: "b", Header: "B"}}
	for _, mode := range []ResponsiveMode{"", ResponsiveCards, ResponsiveRows} {
		for _, value := range []render.HTML{"", "filled"} {
			cfg := DataTableConfig{Caption: "Records", Responsive: mode}
			want := DataTableRows(cfg, cols, []Row{
				{ID: "blank"}, {ID: "explicit", Cells: map[string]render.HTML{"a": "", "b": ""}},
				{ID: "partial", Cells: map[string]render.HTML{"b": value}},
			})
			calls := 0
			empty := render.Func(func(*render.Buf) { calls++ })
			node := DataTableNodeConfig{Caption: cfg.Caption, Responsive: mode, Columns: cols, Rows: []NodeRow{
				{ID: "blank"}, {ID: "explicit", Cells: []render.Node{render.HTML(""), empty}},
				{ID: "partial", Cells: []render.Node{nil, value}},
			}}
			assertNodeMatchesHTML(t, "declarative "+string(mode), render.Render(DataTableNode(node)), want)
			node.RowCount = len(node.Rows)
			node.RenderRow = func(i int, rw *DataTableRowWriter) {
				rw.Start(node.Rows[i].ID)
				for j, cell := range node.Rows[i].Cells {
					if cell != nil {
						rw.Cell(j, cell.RenderTo)
					}
				}
				rw.End()
			}
			assertNodeMatchesHTML(t, "streamed "+string(mode), render.Render(DataTableNode(node)), want)
			if calls != 2 {
				t.Errorf("rendered empty lazy cells %d times, want once per table", calls)
			}
		}
	}
}
