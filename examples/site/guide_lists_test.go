package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func renderListGuide(guide func(context.Context) render.HTML, query string) string {
	request := httptest.NewRequest("GET", "/components/x"+query, nil)
	return string(guide(app.WithRequest(context.Background(), request)))
}

func TestPagerKeepsStatus(t *testing.T) {
	t.Parallel()
	for query, wants := range map[string][]string{
		"":                       {"1–4 of 12", `aria-current="page" href="?page=1"`, `href="?page=2"`},
		"?status=Paid&page=2":    {"5–6 of 6", `href="?page=1&amp;status=Paid"`, "Rowan Labs"},
		"?page=99":               {"9–12 of 12"},
		"?status=bogus&page=abc": {"1–4 of 12"},
	} {
		got := renderListGuide(guidePagination, query)
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("pagination %q: missing %q", query, want)
			}
		}
	}
}

func TestMarkPaidAndRestore(t *testing.T) {
	t.Parallel()
	start := renderListGuide(guideSelection, "")
	if strings.Count(start, `id="mark-paid-`) != 6 || strings.Contains(start, `id="paid-receipt"`) {
		t.Fatalf("selection start: want 6 unpaid rows and no receipt")
	}
	marked := renderListGuide(guideSelection, "?paid=1046&paid=1042&paid=1046&paid=1047&paid=fake")
	for _, want := range []string{"2 invoices marked paid", "$2,570.50 collected", `value="1046"`, `href="/components/selection"`} {
		if !strings.Contains(marked, want) {
			t.Errorf("selection marked: missing %q", want)
		}
	}
	if strings.Count(marked, `id="mark-paid-`) != 4 || strings.Contains(marked, "mark-paid-1046") {
		t.Errorf("selection marked: 1046 and 1042 should leave the unpaid rows")
	}
	all := renderListGuide(guideSelection, "?paid=1048&paid=1046&paid=1045&paid=1043&paid=1042&paid=1038")
	if !strings.Contains(all, "Every invoice is paid") {
		t.Errorf("selection all paid: missing empty state")
	}
}

func TestColumnPickerDrivesTable(t *testing.T) {
	t.Parallel()
	for query, want := range map[string]string{
		"": "Customer Invoice Due date Amount",
		"?col=amount&col=bogus&col=amount&col=status": "Customer Amount Status",
		"?col=": "Customer",
	} {
		got := renderListGuide(guideColumnPicker, query)
		_, head, _ := strings.Cut(got, "<thead")
		head, _, _ = strings.Cut(head, "</thead>")
		var headers []string
		for _, cell := range strings.Split(head, "</th>")[:max(0, strings.Count(head, "</th>"))] {
			headers = append(headers, strings.TrimSpace(cell[strings.LastIndex(cell, ">")+1:]))
		}
		if strings.Join(headers, " ") != want {
			t.Errorf("columns %q: headers %q, want %q", query, headers, want)
		}
	}
	moved := renderListGuide(guideColumnPicker, "")
	for _, want := range []string{`href="/components/columnpicker?col=due&amp;col=number&amp;col=amount"`, `href="/components/columnpicker?col=number&amp;col=due&amp;col=amount&amp;col=status"`} {
		if !strings.Contains(moved, want) {
			t.Errorf("column links: missing %q", want)
		}
	}
}

func TestE2E_ListGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	fits := func(path string, width int64) {
		var ok bool
		if err := chromedp.Do(ctx, chromedp.EmulateViewport(width, 760), chromedp.Navigate(base+path), pageReady(),
			chromedptest.EvalInto(`(() => {
				const article = document.getElementById('docs-article');
				const scopeStyle = article && getComputedStyle(article.parentElement);
				const focusRoom = !article || getComputedStyle(article).overflowX === 'visible' &&
					(innerWidth >= 900 || (parseFloat(scopeStyle.paddingLeft) >= 4 && parseFloat(scopeStyle.paddingRight) >= 4));
				return focusRoom && document.documentElement.scrollWidth <= innerWidth &&
					(document.querySelector('#example table').tHead.getBoundingClientRect().width > 1) === (innerWidth === 1280) &&
					[...document.querySelectorAll('[data-cui-comp="ui-data-table"] .fui-data-table__scroll')].every(box => box.scrollWidth <= box.clientWidth);
			})()`, &ok)); err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Fatalf("%s overflows, clips focus rings, or uses the wrong table layout at %dpx", path, width)
		}
	}
	for _, width := range []int64{320, 390, 444, 1280} {
		fits("/components/pagination", width)
		checkLedgerAlignment(t, ctx, width)
		if err := chromedp.Do(ctx,
			chromedp.Click(chromedp.CSS(`[data-cui-comp="ui-segmented-links"] a[href$="status=Paid"]`)),
			waitFor(`location.search === '?status=Paid' && document.querySelectorAll('#pager-invoices tbody tr').length === 4`),
			chromedp.Click(chromedp.CSS(`#pager-invoices .pagination a[href="?page=2&status=Paid"]`)),
			waitFor(`location.search === '?page=2&status=Paid' && document.querySelector('#pager-invoices tbody').textContent.includes('Rowan Labs')`),
		); err != nil {
			t.Fatalf("%dpx pagination: %v", width, err)
		}
		fits("/components/selection", width)
		checkLedgerAlignment(t, ctx, width)
		if err := chromedp.Do(ctx,
			chromedp.Click(chromedp.CSS(`#paid-invoices tbody tr:first-child label`)),
			chromedp.Click(chromedp.CSS(`#paid-invoices tbody tr:nth-child(2) label`)),
			chromedp.Click(chromedp.CSS(`#mark-paid button[type="submit"]`)),
			waitFor(`document.querySelector('#paid-receipt')?.textContent.includes('2 invoices marked paid') && document.querySelectorAll('#paid-invoices tbody tr').length === 4`),
			chromedp.Click(chromedp.CSS(`#paid-invoices tbody tr:first-child label`)),
			chromedp.Click(chromedp.CSS(`#mark-paid button[type="submit"]`)),
			waitFor(`document.querySelector('#paid-receipt')?.textContent.includes('3 invoices marked paid') && document.querySelectorAll('#paid-invoices tbody tr').length === 3`),
			chromedp.Click(chromedp.CSS(`#paid-receipt a`)),
			waitFor(`!location.search && !document.querySelector('#paid-receipt') && document.querySelectorAll('#paid-invoices tbody tr').length === 6`),
		); err != nil {
			t.Fatalf("%dpx selection: %v", width, err)
		}
		if width == 1280 {
			if err := chromedp.Do(ctx,
				chromedp.Click(chromedp.CSS(`#paid-invoices thead input[data-hui-table-select-all="paid"]`)),
				waitFor(`document.querySelector('#paid-selection .fui-selection__count')?.textContent.trim() === '6 selected'`),
				chromedp.Click(chromedp.CSS(`#mark-paid button[type="submit"]`)),
				waitFor(`document.querySelector('#paid-invoices')?.textContent.includes('Every invoice is paid')`),
				chromedp.Click(chromedp.CSS(`#paid-receipt a`)),
				waitFor(`!location.search && document.querySelectorAll('#paid-invoices tbody tr').length === 6`),
				chromedp.Click(chromedp.CSS(`#avatar-selection label:has(#avatar-invite--member--item--ada)`)),
				chromedp.Click(chromedp.CSS(`#avatar-selection label:has(#avatar-invite--member--item--grace)`)),
				waitFor(`document.querySelector('#avatar-invite')?.textContent.includes('2 reviewers selected')`),
				chromedp.Click(chromedp.CSS(`#avatar-invite button[type="reset"]`)),
				waitFor(`document.querySelector('#avatar-selection .fui-selection__bar').offsetParent === null`),
			); err != nil {
				t.Fatalf("1280px selection select-all and avatars: %v", err)
			}
		}
		fits("/components/columnpicker", width)
		if err := chromedp.Do(ctx,
			chromedp.Click(chromedp.CSS(`#invoice-columns summary`)),
			chromedp.Click(chromedp.CSS(`#invoice-columns a[href$="col=status"]`)),
			waitFor(`document.querySelector('#column-invoices thead').textContent.includes('Status') && document.querySelector('#column-invoices tbody .is-phone-meta') !== null`),
			waitFor(`innerWidth > 500 || [...document.querySelectorAll('#column-invoices tbody tr')].every(row => {
				const date = row.querySelector('.is-phone-subtitle');
				const range = document.createRange();
				range.selectNodeContents(date);
				const customer = row.querySelector('th').getBoundingClientRect();
				const amount = row.querySelector('strong').getBoundingClientRect();
				const badge = row.querySelector('.fui-badge').getBoundingClientRect();
				return Math.abs(customer.left - range.getBoundingClientRect().left) < 1 &&
					Math.abs(customer.top - amount.top) < 3 && Math.abs(amount.right - badge.right) < 1;
			})`),
		); err != nil {
			t.Fatalf("%dpx column picker: %v", width, err)
		}
	}
}

func checkLedgerAlignment(t *testing.T, ctx context.Context, width int64) {
	t.Helper()
	if width > 500 {
		return
	}
	var aligned bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const rows = [...document.querySelectorAll('#example tbody tr')];
		return rows.length > 1 && rows.every(row => {
			const name = row.querySelector('th').getBoundingClientRect();
			const number = row.querySelector('.is-phone-subtitle').getBoundingClientRect();
			const badge = row.querySelector('.fui-badge').getBoundingClientRect();
			const price = row.querySelector('strong').getBoundingClientRect();
			return Math.abs(name.top - price.top) < 3 && Math.abs(number.top - badge.top) < 3 &&
				Math.abs(badge.right - price.right) < 1 && price.bottom <= badge.top &&
				[...row.cells].every(cell => cell.scrollWidth <= cell.clientWidth + 1);
		});
	})()`, &aligned)); err != nil {
		t.Fatal(err)
	}
	if !aligned {
		t.Fatalf("%dpx: expected customer opposite amount and invoice number opposite right-aligned badge", width)
	}
}
