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
