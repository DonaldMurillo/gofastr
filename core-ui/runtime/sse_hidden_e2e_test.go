package runtime

import "testing"

// A browser opens six connections to a host over HTTP/1.1, and every
// tab shares them: a tab nobody is looking at gives its stream back.
func TestATabOutOfSightHoldsNoStream(t *testing.T) {
	checkStreams(t, `<div data-hui-system-offline></div>`, `(() => {
		const bad = [], G = window.__gofastr, all = window.__streams;
		const want = (n, why) => { const open = all.filter((s) => !s.shut).length; if (open !== n) bad.push(why + ': ' + open + ' open'); };
		const see = (on) => {
			Object.defineProperty(document, 'hidden', { configurable: true, get: () => !on });
			document.dispatchEvent(new Event('visibilitychange'));
		};
		want(1, 'in sight');
		see(false);
		want(0, 'out of sight');
		G._moduleScanners.sse(document);
		G.sseRejoin();
		want(0, 'a scan or a rejoin out of sight');
		see(true);
		want(1, 'seen again');
		see(true);
		want(1, 'seen twice');
		// A pushed island cannot read itself again, so its page keeps the stream.
		document.body.insertAdjacentHTML('beforeend', '<div data-island="live" data-cui-push></div>');
		const made = all.length;
		see(false);
		want(1, 'out of sight with a pushed island');
		if (all.length !== made) bad.push('the stream was replaced');
		return bad;
	})()`)
}
