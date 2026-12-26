package main

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestIncidentCountsStayLive(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	var bound bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/live-dashboard"),
		pageReady(),
		chromedp.Poll[chromedp.Void](`typeof (window.__gofastr || {}).setSignal === 'function'`),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-signal="dash.incidentsOpen"]')`, &bound),
	); err != nil {
		t.Fatal(err)
	}
	if !bound {
		t.Fatal("open incident count has no live signal binding")
	}
	for _, step := range []struct {
		button string
		open   string
		ackd   string
	}{
		{"dash.incidentsOpen:1", "1", "0"},
		{"dash.incidentsOpen:1", "2", "0"},
		{"dash.incidentsOpen:-1", "1", "0"},
		{"dash.incidentsAckd:1", "1", "1"},
	} {
		var open, ackd string
		if err := chromedp.Do(ctx,
			chromedp.Click(chromedp.CSS(`button[data-cui-signal-inc="`+step.button+`"]`)),
			chromedptest.Into(&open, chromedp.Text(chromedp.CSS(`[data-cui-signal="dash.incidentsOpen"]`))),
			chromedptest.Into(&ackd, chromedp.Text(chromedp.CSS(`[data-cui-signal="dash.incidentsAckd"]`))),
		); err != nil {
			t.Fatal(err)
		}
		if open != step.open || ackd != step.ackd {
			t.Fatalf("after %s: open=%q acknowledged=%q, want %s/%s", step.button, open, ackd, step.open, step.ackd)
		}
	}
}
