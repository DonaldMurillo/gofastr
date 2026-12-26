package runtime

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestLoadingExitSurvivesSupersede(t *testing.T) {
	chromedptest.Parallel(t)
	rig := newGapRig(t, `<template data-cui-loading="l:x" data-cui-after="0"><span>Loading</span></template>`, "", "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	warmModule(t, ctx, rig)
	rig.hold("/x3")
	t.Cleanup(func() { rig.release("/x3") })
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('loading')`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr._navHooks.loading`),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const loading = window.__gofastr._navHooks.loading;
			const schedule = loading.schedule;
			window.__finished = 0;
			loading.schedule = options => {
				const state = schedule(options), finish = state.finish;
				state.finish = () => { window.__finished++; return finish(); };
				return state;
			};
			window.__gofastr.navigate('/x3');
		})()`),
		chromedp.Poll[chromedp.Void](`document.querySelector('[data-cui-loadstate="shown"]') !== null`),
	); err != nil {
		t.Fatal(err)
	}
	rig.release("/x3")
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](`document.querySelector('[data-cui-loadstate="exit"]') !== null`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/x')`),
		chromedp.Poll[chromedp.Void](`location.pathname === '/x' && window.__finished >= 2`, chromedp.WithPollingTimeout(3*time.Second)),
	); err != nil {
		t.Fatalf("superseded exit did not run both navigation finalizers: %v", err)
	}
}
