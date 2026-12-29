package seoaudit

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// Install before the first paint. Observe the top-level document only.
// CLS uses the largest shift burst (under 5 s, gaps under 1 s). Input-
// related shifts are excluded. A single trusted keyboard interaction gives
// us one lab latency sample, including delays through presentation.
const observeVitalsJS = `(() => {
  if (window !== top) return;
  const values = {lcpMs: null, cls: null, inpMs: null};
  const observers = [];
  function observe(type, handle) {
    if (!PerformanceObserver.supportedEntryTypes.includes(type)) return false;
    const observer = new PerformanceObserver(list => list.getEntries().forEach(handle));
    observer.observe({type, buffered: true, ...(type === "event" ? {durationThreshold: 16} : {})});
    observers.push(() => observer.takeRecords().forEach(handle));
    return true;
  }
  observe("largest-contentful-paint", entry => { values.lcpMs = entry.startTime; });
  let first = 0, last = 0, score = 0;
  if (observe("layout-shift", entry => {
    if (entry.hadRecentInput) return;
    const t = entry.startTime;
    if (!score || t - last >= 1000 || t - first >= 5000) {
      first = t;
      score = 0;
    }
    last = t;
    score += entry.value;
    values.cls = Math.max(values.cls, score);
  })) values.cls = 0;

  function keyboard(entry) {
    if (entry.name !== "keydown" && entry.name !== "keyup") return;
    values.inpMs = Math.max(values.inpMs || 0, entry.duration);
  }
  // Event Timing filters short events. first-input also reports a fast
  // first keydown. An absent event stays unmeasured.
  observe("first-input", keyboard);
  observe("event", keyboard);
  Object.defineProperty(window, "__gofastrAuditVitals", {value: () => {
    observers.forEach(flush => flush());
    return values;
  }});
})()`

func observeVitals(ctx context.Context) error {
	if _, err := chromedp.Call(ctx, page.BringToFront, cdp.Empty{}); err != nil {
		return err
	}
	if _, err := chromedp.Call(ctx, network.SetCacheDisabled, network.SetCacheDisabledParams{CacheDisabled: true}); err != nil {
		return err
	}
	_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: observeVitalsJS})
	return err
}

// Input ends LCP observation. Give late content a chance to cross
// the 2.5 s budget before reading the document and moving focus.
func waitForPaint() chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](`new Promise(resolve => setTimeout(() => resolve(true),
			Math.max(500, 3000 - performance.now())))`, chromedp.EvalAwaitPromise)
}

func measureVitals(ctx context.Context) (*contracts.CoreWebVitals, error) {
	if err := chromedp.Do(ctx, chromedp.KeyEvent(kb.Tab)); err != nil {
		return nil, err
	}
	values, err := chromedp.Run(ctx, chromedp.Evaluate[contracts.CoreWebVitals](`(async () => {
			const read = window.__gofastrAuditVitals;
			const until = performance.now() + 1500;
			do {
				await new Promise(resolve => setTimeout(resolve, 100));
			} while (read().inpMs === null && performance.now() < until);
			return read();
		})()`, chromedp.EvalAwaitPromise),
	)
	return &values, err
}
