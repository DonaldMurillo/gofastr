package live_test

import "testing"

// A region inside a form that is being sent waits for the answer. What
// the save itself changed, such as the time it just took, would
// otherwise read as an edit, and the page would not go on to the answer.
func TestLiveRegionInAFormWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return `<form id="book" method="post" action="/save" data-cui-spa>` + f.region("list", "list") + `<button id="go">Go</button></form>`
	})
	a := open(t, f)
	eval[any](t, a, `(() => {
		window.__results = []; window.__gofastr_transport = (u, init) => String(u).endsWith('/save') ? new Promise((r) => { window.__answer = r; }) : fetch(u, init);
		document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));
		document.getElementById('list').insertAdjacentHTML('beforeend', '<select id="slot" name="slot"><option>nine</option></select>');
		window.__taken = 0;
		const L = window.__gofastr._liveW, take = L.take;
		L.take = async (d, ...rest) => { await take(d, ...rest); if (Object.keys(d.regions || {}).length) window.__taken++; };
		document.getElementById('go').click();
	})()`)
	until(t, a, `!!window.__answer`)
	f.set("42", "priority", "urgent", true)
	until(t, a, `window.__taken > 0`)
	if !eval[bool](t, a, `!!document.getElementById('slot')`) {
		t.Fatal("the region was redrawn while its form was being sent")
	}
	// The answer is the saved record's page: the form takes it, unedited.
	eval[any](t, a, `(() => {
		const r = new Response('', { status: 200 });
		Object.defineProperties(r, { redirected: { value: true }, url: { value: location.origin + location.pathname + '#saved' } });
		window.__answer(r);
	})()`)
	until(t, a, `location.hash === '#saved' && window.__results.join() === 'true'`)
	if !eval[bool](t, a, `!!document.getElementById('slot')`) {
		t.Error("the region was redrawn while the page was on its way to the answer")
	}
	until(t, a, `!document.getElementById('slot')`)
}
