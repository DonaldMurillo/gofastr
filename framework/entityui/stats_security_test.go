package entityui

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
)

// Stats and charts must refuse NoQuery columns and relation columns whose
// target the caller cannot read, across sum, group charts and filtered counts.
func TestStatsRefuseNoQueryAndGatedRel(t *testing.T) {
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Fields = append(inv.Fields, schema.Field{Name: "secret_cost", Type: schema.Decimal, NoQuery: true})
	ents["invoices"] = inv
	rows := invoiceRows()
	rows["invoices"][0]["secret_cost"] = "99.50"
	x := newTestUI(t, ents, rows, withAPI(map[string]string{"invoices": "/api/invoices"}))
	ctx := x.userCtx("/dash", "", "u1")

	if got := x.ui.StatValue(ctx, "invoices", "sum", "secret_cost", "", ""); got != "—" {
		t.Errorf("StatValue(sum, NoQuery secret_cost) = %q, want —", got)
	}
	if bars := x.ui.GroupBars(ctx, "invoices", "token"); len(bars) != 0 {
		t.Errorf("GroupBars(NoQuery token) leaked distinct values: %+v", bars)
	}
	if slices := x.ui.GroupSlices(ctx, "invoices", "token"); len(slices) != 0 {
		t.Errorf("GroupSlices(NoQuery token) leaked distinct values: %+v", slices)
	}

	y := usersPostsWorld(t, []map[string]any{{"id": "usr-7k2", "name": "Jane Author"}})
	anon := y.ctx("/dash", "")
	if bars := y.ui.GroupBars(anon, "posts", "author_id"); len(bars) != 0 {
		t.Errorf("GroupBars(refused relation author_id) leaked raw FK: %+v", bars)
	}
	if _, ok := y.ui.Count(anon, "posts", `author_id = "usr-7k2"`); ok {
		t.Errorf("Count(where refused relation author_id) allowed probing raw FK")
	}
	if _, _, ok := y.ui.CountUpTo(anon, "posts", `author_id = "usr-7k2"`, 5); ok {
		t.Errorf("CountUpTo(where refused relation author_id) allowed probing raw FK")
	}
	signed := y.userCtx("/dash", "", "u1")
	if bars := y.ui.GroupBars(signed, "posts", "author_id"); len(bars) != 1 {
		t.Errorf("allowed reader lost GroupBars on readable relation: %+v", bars)
	}
}
