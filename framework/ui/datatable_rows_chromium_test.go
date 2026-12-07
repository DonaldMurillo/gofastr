package ui_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// On a phone a rows-mode table is a list of two-line rows: the title
// over the subtitle, the meta over the detail at the end, the selection
// box before and the row menu after. Unslotted columns are not drawn
// and nothing scrolls sideways. On a wide screen it stays a table.
func TestDataTableRowsOnPhone(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteString("\n")
	}
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	table := ui.DataTable(ui.DataTableConfig{
		Columns: []ui.Column{
			{Key: "s", Fit: true, Phone: ui.PhoneLead},
			{Key: "name", Header: "Name", Phone: ui.PhoneTitle},
			{Key: "email", Header: "Email", Phone: ui.PhoneSubtitle},
			{Key: "company", Header: "Company"},
			{Key: "notes", Header: "Notes", Wrap: true},
			{Key: "status", Header: "Status", Phone: ui.PhoneMeta},
			{Key: "mrr", Header: "MRR", Align: "end", Phone: ui.PhoneDetail},
			{Key: "a", Fit: true, Align: "end", Phone: ui.PhoneEnd},
		},
		Responsive: ui.ResponsiveRows,
		Rows: []ui.Row{{Cells: map[string]render.HTML{
			"s":       ui.Checkbox(ui.ToggleConfig{Name: "ids", ID: "sel", Value: "1", Label: "Select Ada", LabelHidden: true}),
			"name":    render.HTML(`<a id="title" href="/c/1">Ada Lovelace of the Analytical Engine Company</a>`),
			"email":   render.HTML(`<span id="sub">ada@analytical-engine.example</span>`),
			"company": render.HTML(`<span id="co">Babbage Ltd</span>`),
			"notes":   render.Text(strings.Repeat("a long note ", 20)),
			"status":  render.HTML(`<span id="meta">active</span>`),
			"mrr":     render.HTML(`<span id="detail">$99.00</span>`),
			"a":       render.HTML(`<button id="menu">…</button>`),
		}}},
	})
	body := `<div id="t">` + string(table) + `</div>`
	srv := themeTestPageWithHead(t, head, body)
	geom := `(() => {
		const r = id => { const e = document.getElementById(id); return (e.closest("td") || e).getBoundingClientRect(); };
		const sc = document.querySelector("#t .fui-data-table__scroll");
		return {
			wide: sc.scrollWidth - sc.clientWidth,
			coShown: r("co").width > 0,
			titleBottom: r("title").bottom, subTop: r("sub").top,
			titleLeft: r("title").left, subLeft: r("sub").left,
			selRight: r("sel").right, metaLeft: r("meta").left,
			selWidth: document.getElementById("sel").getBoundingClientRect().width,
			selClipped: (() => { const b = document.getElementById("sel").getBoundingClientRect(), c = document.getElementById("sel").closest("td").getBoundingClientRect(); return b.left < c.left - 0.5 || b.right > c.right + 0.5; })(),
			titleRight: r("title").right, metaBottom: r("meta").bottom,
			detailTop: r("detail").top, menuLeft: r("menu").left,
			detailRight: r("detail").right,
			theadHidden: getComputedStyle(document.querySelector("#t thead")).position === "absolute",
		};
	})()`

	phone := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(375, 812), prefersScheme("light"))
	var png []byte
	if err := chromedp.Do(phone, chromedptest.Into(&png, chromedp.FullScreenshot(100))); err == nil {
		_ = os.WriteFile(filepath.Join(t.ArtifactDir(), "rows.png"), png, 0o600)
	}
	var got map[string]any
	chromedptest.MustDof(t, phone, "geometry", chromedptest.EvalInto(geom, &got))
	checkPhoneRows(t, got)

	desk := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 800), prefersScheme("light"))
	chromedptest.MustDof(t, desk, "geometry", chromedptest.EvalInto(geom, &got))
	if got["theadHidden"] == true || got["coShown"] != true {
		t.Errorf("a wide rows-mode table is not a table: %v", got)
	}
}

// A truncated column holds its value to one capped line with an
// ellipsis; the table does not widen past its box for it.
func TestDataTableTruncatedColumn(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteString("\n")
	}
	head := "<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	table := ui.DataTable(ui.DataTableConfig{
		Columns: []ui.Column{{Key: "a", Header: "Job"}, {Key: "e", Header: "Last error", Truncate: true}},
		Rows: []ui.Row{{Cells: map[string]render.HTML{
			"a": render.Text("j1"),
			"e": ui.InlineCodeDanger("webhook: 502 Bad Gateway from " + strings.Repeat("https://hooks.example.com/billing/", 6)),
		}}},
	})
	srv := themeTestPageWithHead(t, head, `<div id="t" style="inline-size: 900px">`+string(table)+`</div>`)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 800), prefersScheme("light"))
	var got map[string]any
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const td = document.querySelector("#t td.is-truncate");
		const sc = document.querySelector("#t .fui-data-table__scroll");
		return {w: td.getBoundingClientRect().width, cut: td.scrollWidth > td.clientWidth, h: td.getBoundingClientRect().height, wide: sc.scrollWidth - sc.clientWidth};
	})()`, &got)); err != nil {
		t.Fatal(err)
	}
	if got["cut"] != true {
		t.Errorf("the value was not cut: %v", got)
	}
	if wide, _ := got["wide"].(float64); wide > 1 {
		t.Errorf("the table scrolls %vpx sideways", wide)
	}
}

// At 320px a phone row's meta badge, detail and row menu took their
// full widths and left the title a few pixels: "Cordless Drill" drew
// as "C…" and a short name could vanish. On a narrow row the title,
// subtitle, meta and detail each have a line of their own, so none is
// cut and the badge never runs over the price.
func TestDataTableRowsNarrowKeepTitle(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	// The backoffice example's spacing: row gaps of 24px.
	th := theme.Default()
	th.Spacing.SM = style.Spacing{Name: "sm", Value: 8}
	th.Spacing.MD = style.Spacing{Name: "md", Value: 12}
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteString("\n")
	}
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	table := ui.DataTable(ui.DataTableConfig{
		Columns: []ui.Column{
			{Key: "s", Fit: true, Phone: ui.PhoneLead},
			{Key: "name", Header: "Name", Phone: ui.PhoneTitle},
			{Key: "stock", Header: "In stock", Phone: ui.PhoneSubtitle},
			{Key: "category", Header: "Category", Phone: ui.PhoneMeta},
			{Key: "price", Header: "Price", Align: "end", Phone: ui.PhoneDetail},
			{Key: "a", Fit: true, Align: "end", Phone: ui.PhoneEnd},
		},
		Responsive: ui.ResponsiveRows,
		Rows: []ui.Row{{Cells: map[string]render.HTML{
			"s":        ui.Checkbox(ui.ToggleConfig{Name: "ids", ID: "sel", Value: "1", Label: "Select", LabelHidden: true}),
			"name":     render.HTML(`<a id="title" href="/p/1">Cordless Drill</a>`),
			"stock":    ui.StatusBadge(ui.StatusBadgeConfig{Label: "Yes", ID: "sub"}),
			"category": ui.StatusBadge(ui.StatusBadgeConfig{Label: "Accessories", Dot: true, ID: "meta"}),
			"price":    render.HTML(`<span id="detail">129.00</span>`),
			"a":        render.HTML(`<button id="menu" style="inline-size: 36px">…</button>`),
		}}},
	})
	srv := themeTestPageWithHead(t, head, `<div id="t" style="padding-inline: 24px">`+string(table)+`</div>`)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(320, 720), prefersScheme("light"))
	var got map[string]any
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const cell = id => document.getElementById(id).closest("td");
		const box = id => document.getElementById(id).getBoundingClientRect();
		const sc = document.querySelector("#t .fui-data-table__scroll");
		const t = cell("title"), m = cell("meta");
		return {
			titleCut: t.scrollWidth > t.clientWidth + 0.5, titleW: t.clientWidth,
			metaCut: m.scrollWidth > m.clientWidth + 0.5 || box("meta").right > m.getBoundingClientRect().right + 0.5,
			overlap: (() => { const a = box("meta"), b = box("detail");
				return a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom; })(),
			wide: sc.scrollWidth - sc.clientWidth,
			menuLeft: box("menu").left, detailRight: box("detail").right, metaRight: box("meta").right,
		};
	})()`, &got)); err != nil {
		t.Fatal(err)
	}
	f := func(k string) float64 { v, _ := got[k].(float64); return v }
	if got["titleCut"] == true {
		t.Errorf("the title is cut to %.0fpx at 320px: %v", f("titleW"), got)
	}
	if got["metaCut"] == true {
		t.Errorf("the meta badge is cut at 320px: %v", got)
	}
	if got["overlap"] == true {
		t.Errorf("the meta badge runs over the detail: %v", got)
	}
	if f("wide") > 1 {
		t.Errorf("the rows scroll %vpx sideways", f("wide"))
	}
	if f("menuLeft") < f("detailRight") || f("menuLeft") < f("metaRight") {
		t.Errorf("the row menu overlaps the meta or detail: %v", got)
	}
}

// A Fit column narrows a wide table to its content with a 1% width. In
// a phone row its cell is a grid item, and the 1% held there too: a
// "just now" subtitle drew as "j" and a status badge as its left edge.
// Each slotted Fit cell is as wide as its content on a phone.
func TestDataTableRowsFitCellsKeepTheirContent(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteString("\n")
	}
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	table := ui.DataTable(ui.DataTableConfig{
		Columns: []ui.Column{
			{Key: "event", Header: "Event", Phone: ui.PhoneTitle},
			{Key: "status", Header: "Status", Fit: true, Phone: ui.PhoneMeta},
			{Key: "code", Header: "Response", Fit: true, Phone: ui.PhoneDetail},
			{Key: "when", Header: "When", Fit: true, Phone: ui.PhoneSubtitle},
		},
		Responsive: ui.ResponsiveRows,
		Rows: []ui.Row{{Cells: map[string]render.HTML{
			"event":  render.HTML(`<span id="title">webhook.test</span>`),
			"status": ui.StatusBadge(ui.StatusBadgeConfig{Label: "Retrying", ID: "meta"}),
			"code":   render.HTML(`<span id="detail">502</span>`),
			"when":   render.HTML(`<span id="sub">just now</span>`),
		}}},
	})
	for _, width := range []int64{375, 320} {
		srv := themeTestPageWithHead(t, head, `<div id="t">`+string(table)+`</div>`)
		ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(width, 720), prefersScheme("light"))
		var cut []string
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`["meta", "detail", "sub"].filter(id => {
			const e = document.getElementById(id), td = e.closest("td");
			return td.scrollWidth > td.clientWidth + 0.5 || td.getBoundingClientRect().width < e.scrollWidth - 0.5;
		})`, &cut)); err != nil {
			t.Fatal(err)
		}
		if len(cut) > 0 {
			t.Errorf("at %dpx these Fit cells are cut: %v", width, cut)
		}
	}
}

// checkPhoneRows checks a rows-mode table's geometry on a phone: no
// header row or sideways scroll, unslotted columns hidden, and each
// slotted cell where its slot puts it.
func checkPhoneRows(t *testing.T, got map[string]any) {
	t.Helper()
	f := func(k string) float64 { v, _ := got[k].(float64); return v }
	if got["theadHidden"] != true {
		t.Fatalf("the header row shows on a phone: %v", got)
	}
	if f("wide") > 1 {
		t.Errorf("the phone rows scroll %vpx sideways", f("wide"))
	}
	if got["coShown"] == true {
		t.Errorf("an unslotted column is drawn on a phone")
	}
	if f("subTop") < f("titleBottom")-1 || f("subLeft")-f("titleLeft") > 1 || f("titleLeft")-f("subLeft") > 1 {
		t.Errorf("the subtitle is not under the title: %v", got)
	}
	if f("selWidth") < 12 || got["selClipped"] == true {
		t.Errorf("the selection box is clipped on a phone: %v", got)
	}
	if f("titleLeft") < f("selRight") {
		t.Errorf("the selection box is not before the title: %v", got)
	}
	if f("metaLeft") < f("titleRight") {
		t.Errorf("the meta is not after the title: %v", got)
	}
	if f("detailTop") < f("metaBottom")-1 {
		t.Errorf("the detail is not under the meta: %v", got)
	}
	if f("menuLeft") < f("detailRight") {
		t.Errorf("the row menu is not at the end: %v", got)
	}
}
