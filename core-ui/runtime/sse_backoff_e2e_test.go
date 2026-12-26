package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// checkStreams runs script, which returns what it found wrong, on a page
// with body whose EventSource only records itself in window.__streams.
func checkStreams(t *testing.T, body, script string) {
	t.Helper()
	base := startPollServer(t, `<!doctype html><html><head><title>Streams</title>
<meta name="gofastr-sse" content="/__gofastr/sse?session=dead"></head><body>`+body+`
<script>window.__streams=[];window.EventSource=class{constructor(){window.__streams.push(this)}addEventListener(){}close(){this.shut=true}};</script>
<script src="/__gofastr/runtime.js"></script></body></html>`, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	var failures []string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base),
		chromedp.Poll[chromedp.Void](`window.__streams.length && window.__gofastr?.loadedModules?.sse`),
		chromedptest.EvalInto(script, &failures),
	); err != nil {
		t.Fatal(err)
	}
	if len(failures) > 0 {
		t.Fatal(strings.Join(failures, "; "))
	}
}

func TestSSERetriesBackOffWithJitter(t *testing.T) {
	chromedptest.Parallel(t)
	checkStreams(t, `<div data-island="live" data-cui-push>Live</div>`, `(() => {
			const failures = [], G = window.__gofastr;
			const timeout = window.setTimeout, random = Math.random;
			function fail(draw) {
				let retry;
				window.setTimeout = (callback, delay) => {
					retry = {callback, delay};
					return timeout(() => {}, 10000000);
				};
				Math.random = () => draw;
				try { window.__streams.at(-1).onerror(); }
				finally { window.setTimeout = timeout; Math.random = random; }
				if (!retry) throw Error('missing retry timer');
				const count = window.__streams.length;
				G._moduleScanners.sse(document);
				if (window.__streams.length !== count) failures.push('DOM scan bypassed retry '+G.sseStatus.retryCount);
				return retry;
			}
			for (let attempt = 0; attempt < 12; attempt++) {
				const draw = attempt % 2 ? 0.999999 : 0;
				const retry = fail(draw);
				const ceiling = Math.min(60000, 3000 * 2 ** attempt);
				const expected = Math.round(ceiling * (0.5 + draw / 2));
				if (retry.delay !== expected) failures.push('attempt '+attempt+' delay '+retry.delay+', want '+expected);
				retry.callback();
			}
			window.__streams.at(-1).onopen();
			if (G.sseStatus.retryCount !== 0) failures.push('open did not reset retries');
			const reset = fail(0);
			if (reset.delay !== 1500) failures.push('retry after open did not reset its delay');
			const beforeRestore = window.__streams.length;
			window.dispatchEvent(new PageTransitionEvent('pagehide', {persisted: true}));
			G._moduleScanners.sse(document);
			G.sseRejoin();
			if (window.__streams.length !== beforeRestore) failures.push('a scan or rejoin reopened the stream of a hidden page');
			window.dispatchEvent(new PageTransitionEvent('pageshow', {persisted: true}));
			if (window.__streams.length !== beforeRestore + 1) failures.push('bfcache restore kept a cancelled retry pending');
			window.__streams.at(-1).onopen();
			return failures;
		})()`)
}
