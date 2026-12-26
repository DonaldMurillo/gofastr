package main

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestInvoiceGuideQueries(t *testing.T) {
	t.Parallel()
	for query, want := range map[string]string{
		"":                     "invoice-bulk--selected--row--1048",
		"?q=north&status=Paid": "invoice-bulk--selected--row--1039",
		"?q=absent":            "No matching invoices",
		"?selected=1048&selected=1048&selected=1047&selected=fake": "2 invoices · $1,725.00",
	} {
		live, _, found := strings.Cut(body(t, "/components/datatable"+query), `id="example"`)
		if !found || !strings.Contains(live, want) {
			t.Errorf("invoice guide %q: missing %q", query, want)
		}
	}
}

func TestE2E_InvoiceGuide(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	for _, width := range []int64{320, 390, 1280} {
		var layout struct{ Fits, Aligned, Columns bool }
		if err := chromedp.Do(ctx, chromedp.EmulateViewport(width, 844), chromedp.Navigate(base+"/components/datatable"), pageReady(),
			chromedptest.EvalInto(`(() => {
				const table = document.querySelector('#invoice-table table');
				const rows = [...table.tBodies[0].rows];
				return {
					fits: document.documentElement.scrollWidth <= innerWidth && table.parentElement.scrollWidth <= table.parentElement.clientWidth,
					aligned: rows.length === 5 && rows.every(row => {
						const name = row.querySelector('a').getBoundingClientRect();
						const amount = row.querySelector('strong').getBoundingClientRect();
						return name.right < amount.left && (innerWidth > 500 || Math.abs(name.top - amount.top) < 5) &&
							[...row.cells].every(cell => cell.scrollWidth <= cell.clientWidth + 1);
					}),
					columns: table.tHead.getBoundingClientRect().width > 1
				};
			})()`, &layout)); err != nil {
			t.Fatal(err)
		}
		if !layout.Fits || !layout.Aligned || layout.Columns != (width == 1280) {
			t.Fatalf("%dpx invoice layout: %+v", width, layout)
		}
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`#invoice-table thead a[href*="sort=amount"]`)),
		waitFor(`document.querySelector('#invoice-table tbody tr:first-child strong').textContent === '$85.00'`),
		chromedp.Click(chromedp.CSS(`#invoice-table a[href*="p=2"]`)),
		waitFor(`location.search.includes('p=2') && location.search.includes('sort=amount')`),
		chromedp.EmulateViewport(320, 710),
		chromedp.Click(chromedp.CSS(`#invoice-table tbody tr:first-child a`)),
		chromedp.WaitVisible(chromedp.CSS(`#invoice-detail`)),
		chromedp.Click(chromedp.CSS(`#invoice-detail a`)),
		chromedp.WaitVisible(chromedp.CSS(`#invoice-table a[aria-current="page"]`)),
		waitFor(`location.search.includes('p=2') && location.search.includes('sort=amount')`),
		chromedp.Click(chromedp.CSS(`#invoice-table tbody tr:first-child label`)),
		chromedp.Click(chromedp.CSS(`#invoice-table tbody tr:nth-child(2) label`)),
		chromedp.Click(chromedp.CSS(`#invoice-bulk button`)),
		waitFor(`document.querySelector('#invoice-review')?.textContent.includes('2 invoices')`),
		chromedp.Click(chromedp.CSS(`#invoice-review a`)),
		chromedp.Click(chromedp.CSS(`#invoice-filters summary`)),
		chromedp.SetValue(chromedp.CSS(`#invoice-filters select[name="status"]`), "Paid"),
		chromedp.SetValue(chromedp.CSS(`#invoice-filters select[name="order"]`), "amount-desc"),
		chromedp.Click(chromedp.CSS(`#invoice-filters button[type="submit"]`)),
		waitFor(`document.querySelector('#invoice-table tbody tr:first-child #invoice-bulk--selected--row--1039') !== null`),
		chromedp.SetValue(chromedp.CSS(`#invoice-filters input[name="q"]`), "absent"),
		chromedp.Click(chromedp.CSS(`#invoice-filters summary`)),
		chromedp.Click(chromedp.CSS(`#invoice-filters button[type="submit"]`)),
		chromedp.Click(chromedp.CSS(`#invoice-table [data-cui-comp="ui-empty-state"] a`)),
		waitFor(`!location.search && document.querySelector('#invoice-bulk--selected--row--1048') !== null`),
	); err != nil {
		t.Fatal(err)
	}
}
