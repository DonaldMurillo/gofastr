package hosttest

import (
	"fmt"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestNavigateRespectsDocumentBase(t *testing.T) {
	for _, base := range []string{"/birch", "cedar", "/birch?ignored=1#old"} {
		t.Run(base, func(t *testing.T) {
			navigateRespectsDocumentBase(t, base)
		})
	}
}

func navigateRespectsDocumentBase(t *testing.T, base string) {
	server := comboboxLinkSite(t, "ssr", "", "")
	ctx := comboboxLinkPage(t, server, "ssr", "")
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(server.URL+"/?view=tree"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.navigate`),
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`const base = document.createElement('base'); base.href = %q; document.head.prepend(base)`, base)),
	)
	recordComboboxHistory(t, ctx)
	var expected string
	var destination string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`new URL('?view=tree', document.baseURI).href`, &expected),
		chromedptest.EvalInto(`__gofastr.navigate('?view=tree'); location.href`, &destination),
	)
	if destination != expected {
		t.Fatalf("navigate with base=%q left %q, want %q", base, destination, expected)
	}
	var pushes int
	chromedptest.MustDo(t, ctx,
		chromedp.Poll[chromedp.Void](`navEvents === 1 && !!document.querySelector('#leaves,#needles')`),
		chromedptest.EvalInto(`__gofastr.navigate('?view=tree'); historyPushes`, &pushes),
	)
	if pushes != 1 {
		t.Errorf("base-relative navigation wrote %d entries, want 1", pushes)
	}
}
