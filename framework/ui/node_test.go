package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestNodeBuildersMatchMarkupContracts(t *testing.T) {
	act := interactive.Post("/api/items/7/archive").
		WithConfirmDialog(interactive.Confirm{
			Title:   "Archive svc?",
			Message: "Removes service.",
			Accept:  "Archive",
			Danger:  true,
		}).
		OnSuccessToast("Archived").
		OnSuccess(interactive.Navigate("/catalog"))

	node := ContainerNode(ContainerConfig{Width: ContainerPage},
		StackNode(StackConfig{Gap: "md"},
			GridNode(GridConfig{Gap: "sm"},
				ClusterNode(ClusterConfig{Gap: "xs"},
					StatusBadgeNode(StatusBadgeConfig{Label: "healthy", Variant: StatusSuccess, Dot: true}),
					ToggleActionNode(ToggleActionConfig{
						Ctx:            context.Background(),
						Endpoint:       "/api/items/7/favorite",
						IdleLabel:      "Star",
						CommittedLabel: "Starred",
						AllowUntoggle:  true,
						Variant:        ButtonSecondary,
						Size:           ButtonSizeSmall,
						ExtraAttrs:     html.Attrs{"data-bench-fav": "7"},
					}),
					ButtonNode(ButtonConfig{
						Label:      "Archive",
						Variant:    ButtonDanger,
						Size:       ButtonSizeSmall,
						Action:     act,
						ExtraAttrs: html.Attrs{"data-bench-archive": "7"},
					}),
				),
			),
			DataTableNode(DataTableNodeConfig{
				Ctx:     context.Background(),
				Caption: "Services",
				Summary: "1–1 of 1",
				Columns: []Column{
					{Key: "name", Header: "Service", RowHeader: true},
					{Key: "latency", Header: "Latency", Align: "end"},
				},
				Rows: []NodeRow{
					{
						ID: "svc-7",
						Cells: []render.Node{
							html.LinkNode(html.LinkConfig{Href: "/items/7", Text: "Alpha"}),
							render.Group(render.IntNode(12), render.TextNode(" ms")),
						},
					},
				},
			}),
		),
	)

	got := string(render.Render(node))
	wants := []string{
		`class="fui-container fui-container--page"`,
		`data-cui-comp="ui-container"`,
		`class="fui-layout fui-stack fui-layout--gap-md"`,
		`data-cui-comp="ui-layout"`,
		`class="fui-badge fui-badge--success fui-badge--dot"`,
		`data-cui-comp="ui-toggle-action"`,
		`data-hui-action-endpoint="/api/items/7/favorite"`,
		`data-bench-fav="7"`,
		`data-cui-comp="ui-button"`,
		`data-cui-rpc="/api/items/7/archive"`,
		`data-cui-rpc-method="POST"`,
		`data-cui-confirm-title="Archive svc?"`,
		`data-cui-rpc-navigate="/catalog"`,
		`data-bench-archive="7"`,
		`data-cui-comp="ui-data-table"`,
		`<tr id="svc-7" role="row">`,
		`<th data-label="Service" role="rowheader" scope="row"><a href="/items/7">Alpha</a></th>`,
		`<td class="is-align-end" data-label="Latency" role="cell">12 ms</td>`,
	}
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("Render(node) missing %q\ngot: %s", want, got)
		}
	}
}

func TestBlockNodesMatchHTMLBuilders(t *testing.T) {
	ctx := context.Background()
	cardHTML := Card(CardConfig{
		Heading:      "Alpha",
		HeadingLevel: 1,
		Description:  "Compute service",
		ID:           "svc-card",
		Action:       StatusBadge(StatusBadgeConfig{Label: "live", Variant: StatusSuccess}),
	}, html.Paragraph(html.TextConfig{}, render.Text("hello")))
	cardNodeHTML := render.Render(CardNode(CardNodeConfig{
		Heading:      "Alpha",
		HeadingLevel: 1,
		Description:  "Compute service",
		ID:           "svc-card",
		Action:       StatusBadgeNode(StatusBadgeConfig{Label: "live", Variant: StatusSuccess}),
	}, html.ParagraphNode(html.TextConfig{}, render.TextNode("hello"))))
	if cardNodeHTML != cardHTML {
		t.Errorf("CardNode mismatch:\ngot:  %s\nwant: %s", cardNodeHTML, cardHTML)
	}

	colHTML := Collapsible(CollapsibleConfig{Summary: "Specs", ID: "spec-1"}, html.Paragraph(html.TextConfig{}, render.Text("details")))
	colNodeHTML := render.Render(CollapsibleNode(CollapsibleConfig{Summary: "Specs", ID: "spec-1"}, html.ParagraphNode(html.TextConfig{}, render.TextNode("details"))))
	if colNodeHTML != colHTML {
		t.Errorf("CollapsibleNode mismatch:\ngot:  %s\nwant: %s", colNodeHTML, colHTML)
	}

	scHTML := StatCard(StatCardConfig{Label: "Latency", Value: "12 ms", Plain: true})
	scNodeHTML := render.Render(StatCardNode(StatCardConfig{Label: "Latency", Value: "12 ms", Plain: true}))
	if scNodeHTML != scHTML {
		t.Errorf("StatCardNode mismatch:\ngot:  %s\nwant: %s", scNodeHTML, scHTML)
	}

	mdHTML := Markdown(MarkdownConfig{Ctx: ctx, Source: "# Title\n\nHello **world**."})
	mdNodeHTML := render.Render(MarkdownNode(MarkdownConfig{Ctx: ctx, Source: "# Title\n\nHello **world**."}))
	if mdNodeHTML != mdHTML {
		t.Errorf("MarkdownNode mismatch:\ngot:  %s\nwant: %s", mdNodeHTML, mdHTML)
	}
	mdCode := string(render.Render(MarkdownNode(MarkdownConfig{Ctx: ctx, Source: "```go\nfmt.Println(1)\n```"})))
	if !strings.Contains(mdCode, `data-cui-comp="ui-markdown"`) || !strings.Contains(mdCode, `data-cui-comp="ui-code-block"`) {
		t.Errorf("MarkdownNode fenced code missing markers: %s", mdCode)
	}
}

func TestContainerNodeTagSafetyAndWidths(t *testing.T) {
	cases := []ContainerConfig{
		{Width: ContainerNarrow},
		{Width: ContainerWide, Pad: ContainerPadPage, Start: true, Class: "extra"},
		{Width: ContainerPage, As: "section", ID: "sec"},
		{As: "div onclick=alert(1)"},
	}
	for _, cfg := range cases {
		want := Container(cfg, render.HTML("<p>body</p>"))
		got := render.Render(ContainerNode(cfg, render.HTML("<p>body</p>")))
		if got != want {
			t.Errorf("ContainerNode(%+v) mismatch:\ngot:  %s\nwant: %s", cfg, got, want)
		}
		if strings.Contains(string(got), "onclick=") {
			t.Errorf("ContainerNode allowed unsafe tag injection: %s", got)
		}
	}
}

func TestButtonNodeActionExtraAttrsOverride(t *testing.T) {
	cfg := ButtonConfig{
		Label:   "Save",
		Variant: ButtonPrimary,
		Action:  interactive.Post("/api/orig"),
		ExtraAttrs: html.Attrs{
			"data-cui-rpc": "/api/override",
			"data-test":    "btn",
		},
	}
	got := string(render.Render(ButtonNode(cfg)))
	if strings.Count(got, "data-cui-rpc=") != 1 {
		t.Fatalf("expected exactly one data-cui-rpc attribute, got: %s", got)
	}
	if !strings.Contains(got, `data-cui-rpc="/api/override"`) {
		t.Fatalf("expected ExtraAttrs override to win over Action, got: %s", got)
	}
	if strings.Contains(got, `/api/orig`) {
		t.Fatalf("stale Action endpoint leaked into ButtonNode: %s", got)
	}
}

func TestDataTableNodeSortableHeaders(t *testing.T) {
	q := map[string][]string{"q": {"alpha"}}
	cols := []Column{
		{Key: "name", Header: "Name", Sortable: true, RowHeader: true},
		{Key: "latency", Header: "Latency", Sortable: true, Align: "right"},
	}
	got := string(render.Render(DataTableNode(DataTableNodeConfig{
		Caption: "Services",
		Columns: cols,
		Rows: []NodeRow{
			{ID: "r1", Cells: []render.Node{render.TextNode("Alpha"), render.TextNode("12ms")}},
		},
		Path:    "/catalog",
		Query:   q,
		SortBy:  "name",
		SortDir: SortAsc,
	})))
	for _, want := range []string{
		`data-hui-table-announcement="Sorted by Name, ascending"`,
		`aria-sort="ascending"`,
		`href="/catalog?dir=desc&amp;q=alpha&amp;sort=name"`,
		`href="/catalog?dir=asc&amp;q=alpha&amp;sort=latency"`,
		`class="fui-data-table__sort"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("DataTableNode missing sortable header %q\ngot: %s", want, got)
		}
	}
}
