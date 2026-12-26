package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestNamedButtonInputDisabledInFlight: a named <input type="button"> inside a
// form still disables itself while its RPC POST is in flight so a double-click
// sends one POST, not two.
func TestNamedButtonInputDisabledInFlight(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `<div data-hui-field="">`,
		`<input id="act" type="button" name="save" value="Run" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var hits int
	var disabledInFlight, disabledAfter bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`act`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('act').click()`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`document.getElementById('act').disabled`, &disabledInFlight),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('act').click()`),
		chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(`window.__held.length`, &hits),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Sleep(250*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('act').disabled`, &disabledAfter),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if hits != 1 || !disabledInFlight || disabledAfter {
		t.Errorf("named button input: hits=%d disabledInFlight=%v disabledAfter=%v; want 1, true, false", hits, disabledInFlight, disabledAfter)
	}
}

func assertSignalNonEditableDoesNotCountAsEdit(t *testing.T, markup string) {
	t.Helper()
	form := strings.Replace(withAttrs(`data-cui-rpc-signal="box" data-cui-rpc-reset data-cui-rpc-navigate="/b"`),
		`<button type="submit" id="save">`,
		`<div data-cui-signal="box" data-cui-signal-mode="html"></div><button type="submit" id="save">`, 1)
	srv := commitSite(t, form, true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var val, did string
	htmlResp := `new Response('` + markup + `', { status: 200, headers: { 'Content-Type': 'text/html' } })`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(htmlResp)+`; `+spyEffects),
		setEmail("one"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`document.getElementById('email').value`, &val),
		chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if val != "" || did != `["/b"]` {
		t.Errorf("signal %s insert: email=%q, navigations=%s; want \"\", [\"/b\"]", markup, val, did)
	}
}

func TestSignalInsertingButtonDoesNotCountAsEdit(t *testing.T) {
	chromedptest.Parallel(t)
	assertSignalNonEditableDoesNotCountAsEdit(t, `<button type="button">Done</button>`)
}

// TestQueuedUploadKeepsFileContentsAfterInputRemoved: queueing a changed file
// upload and removing the <input type="file"> before the first save settles
// still sends multipart FormData carrying the queued file, not JSON.
func TestQueuedUploadKeepsFileContentsAfterInputRemoved(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(commitForm("rpc"), `<div data-hui-field="">`,
		`<input id="photo" type="file" name="photo"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var secondInfo string
	const setup = `(() => {
		const base = window.__gofastr_transport;
		window.__sent = []; window.__held = [];
		window.__gofastr_transport = (u, init) => {
			if (!String((u && u.url) || u).includes('/rpc/refuse')) return base(u, init);
			const b = init && init.body;
			const info = b instanceof FormData
				? 'fd:' + (b.get('photo') && b.get('photo').name) + ':' + (b.get('photo') && b.get('photo').size)
				: 'other:' + String(b);
			window.__sent.push(info);
			return new Promise((res) => window.__held.push(() => res(` + okAnswer + `)));
		};
		window.__setFile = (name, bytes) => {
			const dt = new DataTransfer();
			dt.items.add(new File([bytes], name, { lastModified: 1 }));
			document.getElementById('photo').files = dt.files;
		};
	})()`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](setup),
		chromedp.Evaluate[chromedp.Void](`window.__setFile('one.txt', 'a'); document.getElementById('save').click();`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__setFile('two.txt', 'bc'); document.getElementById('save').click(); document.getElementById('photo').remove(); window.__held[0]();`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`window.__sent[1] || ''`, &secondInfo),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if secondInfo != "fd:two.txt:2" {
		t.Errorf("queued upload after input removal = %q, want fd:two.txt:2", secondInfo)
	}
}

// TestDistinctFilesWithSameMetadataCompareDistinct: replacing a selected File
// with a distinct File having identical name, size and lastModified counts as
// a new edit (suppressing reset and navigation) and is not dropped as a
// duplicate POST.
func TestDistinctFilesWithSameMetadataCompareDistinct(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(withAttrs(`data-cui-rpc-reset data-cui-rpc-navigate="/b"`), `<div data-hui-field="">`,
		`<input id="photo" type="file" name="photo"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	const setFile = `window.__setFile = (bytes) => {
		const dt = new DataTransfer();
		dt.items.add(new File([bytes], 'same.txt', { lastModified: 1 }));
		document.getElementById('photo').files = dt.files;
	};`
	var keptBytes, did string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+spyEffects+`; `+setFile),
		chromedp.Evaluate[chromedp.Void](`window.__setFile('a'); document.getElementById('save').click();`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__setFile('b'); window.__held[0]();`),
		chromedp.Sleep(400*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`(async () => { const f = document.getElementById('photo').files[0]; window.__kept = f ? await f.text() : ''; })()`, chromedp.EvalAwaitPromise),
		chromedptest.EvalInto(`window.__kept`, &keptBytes),
		chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if keptBytes != "b" || did != `[]` {
		t.Errorf("distinct same-metadata file edit: kept=%q, navigations=%s; want \"b\", []", keptBytes, did)
	}
}

// TestFormSubmitCancelsPendingChildDebounce: submitting a form before a child
// input's debounce timer expires cancels that child timer so only the form's
// Save runs and completes its reset and navigation.
func TestFormSubmitCancelsPendingChildDebounce(t *testing.T) {
	chromedptest.Parallel(t)
	form := strings.Replace(withAttrs(`data-cui-rpc-reset data-cui-rpc-navigate="/b"`), `<div data-hui-field="">`,
		`<input id="q" name="q" value="alpha" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST" data-cui-rpc-trigger="input" data-cui-rpc-debounce-ms="80"><div data-hui-field="">`, 1)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var hits int
	var did string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)+`; `+spyEffects),
		chromedp.Evaluate[chromedp.Void](`const q = document.getElementById('q'); q.value = 'beta'; q.dispatchEvent(new Event('input', { bubbles: true })); document.getElementById('save').click();`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(180*time.Millisecond),
		chromedptest.EvalInto(`window.__held.length`, &hits),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__did)`, &did),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if hits != 1 || did != `["/b"]` {
		t.Errorf("child debounce cancel: hits=%d, navigations=%s; want 1, [\"/b\"]", hits, did)
	}
}

// TestColdSubmitSendsConfirmedPayloadAndKeepsLaterEdits: submitting a plain
// SPA form while rpc.js is still downloading sends the value at submit time
// and withholds formresult(true) when the reader types more before rpc.js arrives.
func TestColdSubmitSendsConfirmedPayloadAndKeepsLaterEdits(t *testing.T) {
	chromedptest.Parallel(t)
	srv := commitSite(t, commitForm("plain"), true, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var sentBody, val, results string
	const listenRes = `window.__res = []; document.getElementById('f').addEventListener('gofastr:formresult', (e) => window.__res.push(e.detail.ok));`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdRPCModule+`; `+holdSaves(okAnswer)+`; `+listenRes),
		setEmail("one"),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](`typeof window.__releaseRpc === 'function'`, chromedp.WithPollingTimeout(10*time.Second)),
		setEmail("not submitted"),
		chromedp.Evaluate[chromedp.Void](`window.__releaseRpc()`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__held[0]()`),
		chromedp.Sleep(350*time.Millisecond),
		chromedptest.EvalInto(`window.__bodies[0] || ''`, &sentBody),
		chromedptest.EvalInto(`document.getElementById('email').value`, &val),
		chromedptest.EvalInto(`JSON.stringify(window.__res)`, &results),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if sentBody != "email=one" || val != "not submitted" || results != `[]` {
		t.Errorf("cold submit: body=%q, field=%q, formresult=%s; want email=one, \"not submitted\", []", sentBody, val, results)
	}
}

// TestQueuedFixedBodyKeepsConfirmedAttribute: mutating data-cui-rpc-body after
// queueing a second fixed-body save must still send the queued body, not the
// newer unsubmitted attribute value.
func TestQueuedFixedBodyKeepsConfirmedAttribute(t *testing.T) {
	chromedptest.Parallel(t)
	form := withAttrs(`data-cui-rpc-body='{"v":1}'`)
	srv := commitSite(t, form, false, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var bodies string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/a"),
		chromedp.WaitVisible(chromedp.ID(`save`)),
		chromedp.Evaluate[chromedp.Void](holdSaves(okAnswer)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('save').click()`),
		chromedp.Poll[chromedp.Void](`window.__held.length === 1`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`(async () => {
			const f = document.getElementById('f');
			f.setAttribute('data-cui-rpc-body', '{"v":2}');
			document.getElementById('save').click();
			await new Promise((r) => setTimeout(r, 30));
			f.setAttribute('data-cui-rpc-body', '{"v":3}');
			window.__held[0]();
		})()`, chromedp.EvalAwaitPromise),
		chromedp.Poll[chromedp.Void](`window.__held.length === 2`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`JSON.stringify(window.__bodies)`, &bodies),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if bodies != `["{\"v\":1}","{\"v\":2}"]` {
		t.Errorf("queued fixed bodies = %s, want [\"{\\\"v\\\":1}\",\"{\\\"v\\\":2}\"]", bodies)
	}
}
