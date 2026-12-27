package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestFilterGuidesReadTheQuery(t *testing.T) {
	t.Parallel()
	for target, wants := range map[string][]string{
		"/components/filtertoolbar?q=studio&status=Overdue&order=amount-desc": {"2 of 12 invoices", "<code", "amount-desc"},
		"/components/filtertoolbar?status=Lost&order=bogus":                   {"12 of 12 invoices"},
		"/components/filterchipbar?q=pier&status=Paid":                        {"Search: pier", "Status: Paid", `href="/components/filterchipbar?q=pier"`},
		"/components/filterchipbar":                                           {"Status: Overdue", "Sort: Highest amount", "3 of 12 invoices"},
		"/components/filterchipbar?q=":                                        {"12 of 12 invoices"},
		"/components/filterrows":                                              {"Status is not Paid", "Amount is over 500", "5 of 12 invoices"},
		"/components/filterrows?field=amount&op=contains&value=5&field=customer&op=contains&value=cedar": {"Skipped", "2 of 12 invoices"},
		"/components/filterrows?field=customer&op=is&value=nobody":                                       {"No matching invoices", `href="/components/filterrows?field="`},
		"/components/filterrows?field=":                                                                  {"No conditions", "12 of 12 invoices"},
	} {
		page := body(t, target)
		for _, want := range wants {
			if !strings.Contains(page, want) {
				t.Errorf("%s: missing %q", target, want)
			}
		}
	}
}

func TestFilterChipPostSwapsRegion(t *testing.T) {
	t.Parallel()
	rec := serve(t, http.MethodPost, "/components/filterchipbar?status=Paid&order=newest")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST: got %d", rec.Code)
	}
	if got := rec.Header().Get("X-Gofastr-Push-State"); got != "/components/filterchipbar?status=Paid" {
		t.Errorf("push state = %q", got)
	}
	fragment := rec.Body.String()
	if !strings.Contains(fragment, "Status: Paid") || !strings.Contains(fragment, "6 of 12 invoices") || strings.Contains(fragment, "<main") {
		t.Errorf("fragment is not the chip region: %.300s", fragment)
	}
}

func TestFeedbackGuideQueryFilteringAndHighlight(t *testing.T) {
	t.Parallel()
	sliceRegion := func(page, startMark, endMark string) string {
		i := strings.Index(page, startMark)
		if i < 0 {
			return ""
		}
		rest := page[i:]
		if j := strings.Index(rest, endMark); j >= 0 {
			return rest[:j+len(endMark)]
		}
		return rest
	}

	entryMina := body(t, "/components/entrylist?author=mina")
	entryMinaList := sliceRegion(entryMina, `id="guide-entry-list-ranked"`, "</ol>")
	if !strings.Contains(entryMina, "Active query filter: author=mina") ||
		!strings.Contains(entryMinaList, `id="guide-entry-11"`) ||
		strings.Contains(entryMinaList, `id="guide-entry-12"`) ||
		strings.Contains(entryMinaList, `id="guide-entry-13"`) {
		t.Errorf("/components/entrylist?author=mina did not filter list: %s", entryMinaList)
	}

	entryAudit := body(t, "/components/entrylist?topic=audit")
	entryAuditList := sliceRegion(entryAudit, `id="guide-entry-list-ranked"`, "</ol>")
	if !strings.Contains(entryAudit, "Active query filter: topic=audit") ||
		!strings.Contains(entryAuditList, `id="guide-entry-13"`) ||
		strings.Contains(entryAuditList, `id="guide-entry-11"`) ||
		strings.Contains(entryAuditList, `id="guide-entry-12"`) {
		t.Errorf("/components/entrylist?topic=audit did not filter list: %s", entryAuditList)
	}

	tlMina := body(t, "/components/timeline?actor=mina")
	tlList := sliceRegion(tlMina, `id="guide-timeline-deploy"`, "</ol>")
	if !strings.Contains(tlMina, "Filtering events by actor: mina") ||
		!strings.Contains(tlList, "Mina Chen") ||
		strings.Contains(tlList, "Production rollout completed") ||
		strings.Contains(tlList, "Canary paused for inspection") ||
		strings.Contains(tlList, "Prior attempt aborted") {
		t.Errorf("/components/timeline?actor=mina did not filter events: %s", tlList)
	}

	ctDevon := body(t, "/components/commentthread?user=devon")
	ct1 := sliceRegion(ctDevon, `id="guide-comment-1"`, "</article>")
	ct2 := sliceRegion(ctDevon, `id="guide-comment-2"`, "</article>")
	if !strings.Contains(ctDevon, "Viewing participant: @devon") ||
		!strings.Contains(ct2, "Selected") ||
		strings.Contains(ct1, "Selected") {
		t.Errorf("/components/commentthread?user=devon did not highlight only devon: ct1=%s ct2=%s", ct1, ct2)
	}
}

func TestE2E_FilterGuides(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx, chromedp.EmulateViewport(320, 720),
		chromedp.Navigate(base+"/components/filtertoolbar"), pageReady(),
		chromedp.Click(chromedp.CSS(`#filter-toolbar-demo input[name="status"][value="Overdue"] + *`)),
		chromedp.SetValue(chromedp.CSS(`#filter-toolbar-demo select[name="order"]`), "amount-desc"),
		chromedp.Click(chromedp.CSS(`#filter-toolbar-demo button[type="submit"]`)),
		waitFor(`location.search.includes('status=Overdue') && location.search.includes('order=amount-desc') &&
			document.querySelector('#filter-toolbar-results tbody tr:first-child').textContent.includes('Studio K')`),

		chromedp.Navigate(base+"/components/filterchipbar?q=studio&status=Overdue&order=amount-desc"), pageReady(),
		waitFor(`document.querySelectorAll('#filter-chip-bar .fui-tag__dismiss').length === 3 &&
			Array.from(document.querySelectorAll('#filter-chip-bar .fui-tag__dismiss')).every(link => {
			const target = getComputedStyle(link, '::after');
			return parseFloat(target.width) >= 44 && parseFloat(target.height) >= 44;
		})`),
		chromedp.Click(chromedp.CSS(`#filter-chip-bar a[aria-label*="Status"]`)),
		waitFor(`!location.search.includes('status') && location.search.includes('q=studio') &&
			document.querySelectorAll('#filter-chip-bar [data-cui-comp="ui-tag"]').length === 2 &&
			!document.querySelector('#filter-chip-toolbar input[value="Overdue"]').checked`),
		chromedp.Click(chromedp.CSS(`#filter-chip-bar .fui-filter-bar__clear`)),
		waitFor(`location.search === '?q=' && !document.querySelector('#filter-chip-bar').children.length &&
			document.querySelector('[data-cui-signal="invoice-filter-chips"]').textContent.includes('12 of 12 invoices')`),

		chromedp.Navigate(base+"/components/filterrows"), pageReady(),
		chromedp.SetValue(chromedp.CSS(`#invoice-conditions-2-v`), "1500"),
		chromedp.Click(chromedp.CSS(`#filter-rows-toolbar button[type="submit"]`)),
		waitFor(`location.search.includes('value=1500') &&
			document.querySelector('#filter-rows-results').textContent.includes('2 of 12 invoices')`),
	); err != nil {
		t.Fatal(err)
	}
}
