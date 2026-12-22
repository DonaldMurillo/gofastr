package live_test

import "testing"

// A region whose form is being asked about waits for the answer: swapped
// out behind the dialog, the form would submit nothing.
func TestLiveRegionWaitsForAnOpenConfirm(t *testing.T) {
	f := newFake(t, listPage)
	a := open(t, f)
	eval[any](t, a, `(() => {
		document.body.insertAdjacentHTML('beforeend', '<template data-cui-confirm-dialog><dialog><p data-cui-confirm-part="message"></p><button type="button" data-cui-confirm-part="cancel">No</button><button type="button" data-cui-confirm-part="accept">Yes</button></dialog></template>');
		document.getElementById('list').insertAdjacentHTML('beforeend', '<form id="ask" method="post" action="/done" data-cui-confirm="Sure?"><button id="go">Go</button></form>');
		window.__sent = 0;
		document.addEventListener('submit', (e) => { if (!e.defaultPrevented && document.contains(e.target)) { window.__sent++; } e.preventDefault(); });
	})()`)
	for _, answer := range []string{"cancel", "accept"} {
		eval[any](t, a, `document.getElementById('go').click()`)
		until(t, a, `!!document.querySelector('body > dialog[open]')`)
		before := f.syncCount()
		f.set("42", "priority", map[string]string{"cancel": "low", "accept": "urgent"}[answer], true)
		waitFor(t, "the sync behind the dialog", func() bool { return f.syncCount() > before })
		until(t, a, `!!document.getElementById('ask')`)
		eval[any](t, a, `document.querySelector('body > dialog [data-cui-confirm-part="`+answer+`"]').click()`)
		if answer == "cancel" {
			until(t, a, `!document.getElementById('ask')`)
			eval[any](t, a, `document.getElementById('list').insertAdjacentHTML('beforeend', '<form id="ask" method="post" action="/done" data-cui-confirm="Sure?"><button id="go">Go</button></form>')`)
		}
	}
	until(t, a, `window.__sent === 1`)
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)
}
