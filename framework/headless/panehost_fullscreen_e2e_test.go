package headless

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/chromedp/chromedp"
)

// Back can bring a page back with its fullscreen panel marked open. Closing
// that panel is a reaction to history, so it must not write history: a new
// entry would drop the page Forward leads to. The drawer the URL names stays.
// A reader's own exit still closes the drawer and takes it out of the URL.
func TestE2E_RestoredFullscreenKeepsThePaneInTheURL(t *testing.T) {
	host := PaneHost(PaneHostProps{
		ID: "h", Primary: "<p>List</p>", Secondary: "<p>Detail</p>", SecondaryOpen: true, DeepLinkParam: "pane",
	}, nil)
	b := startBehaviorServer(t, string(Fullscreen(FullscreenProps{ID: "fs", Title: "Workspace"}, nil, render.HTML(host)))+`<script>{
		// What a history snapshot of the open panel looks like.
		const q = s => document.querySelector('[data-hui-fullscreen-' + s + ']');
		q('body').append(q('content'));
		q('dialog').setAttribute('open', '');
		document.getElementById('h').setAttribute('data-hui-pane-mode', 'overlay');
		history.replaceState(history.state, '', '?pane=secondary');
		window.__entries = history.length;
	}</script>`)
	ctx := behaviorBrowserCtx(t)
	if err := chromedp.Do(ctx, chromedp.EmulateViewport(360, 700), chromedp.Navigate(b.srv.URL+"/")); err != nil {
		t.Fatal(err)
	}
	const (
		restored = `!document.querySelector('dialog[open]') && !!document.querySelector('[data-hui-fullscreen-slot] #h') && !!window.__gofastr?.loadedModules?.['headless-panehost']`
		state    = `[history.length - window.__entries, location.search, document.getElementById('h').getAttribute('data-hui-pane-open') || 'closed'].join('|')`
	)
	if !pollTrue(ctx, restored) {
		t.Fatal("the restored panel never closed")
	}
	if got := evalString(t, ctx, state); got != "0|?pane=secondary|secondary" {
		t.Errorf("new entries|URL|open panes = %s, want 0|?pane=secondary|secondary", got)
	}
	evalString(t, ctx, `(document.querySelector('[data-hui-fullscreen-trigger]').click(), document.querySelector('[data-hui-fullscreen-close]').click(), '')`)
	if !pollTrue(ctx, state+` === '1||closed'`) {
		t.Errorf("after the reader's own exit: %s, want 1||closed", evalString(t, ctx, state))
	}
}
