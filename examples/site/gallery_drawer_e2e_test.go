package main

import (
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestDrawerTriggerDemoOpens(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	var dialogName string
	if err := chromedp.Do(ctx, chromedp.EmulateViewport(700, 900),
		chromedp.Navigate(base+"/components/sidebardrawertrigger"), pageReady(),
		chromedp.Click(`main [data-cui-open="ui-sidebar-drawer"]`),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="ui-sidebar-drawer"]:not([hidden])')`, chromedp.WithPollingTimeout(3*time.Second)),
		chromedptest.EvalInto(`(() => {
			const dlg = document.querySelector('[data-cui-widget="ui-sidebar-drawer"]');
			if (!dlg) return '';
			const aria = (dlg.getAttribute('aria-label') || '').trim();
			if (aria) return aria;
			const ids = (dlg.getAttribute('aria-labelledby') || '').trim().split(/\s+/).filter(Boolean);
			return ids.map(id => document.getElementById(id)?.textContent?.trim() || '').filter(Boolean).join(' ');
		})()`, &dialogName),
	); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(dialogName) == "" {
		t.Fatal("opened sidebar drawer dialog has no accessible name")
	}
}
