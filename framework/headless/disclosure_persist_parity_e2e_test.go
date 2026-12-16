package headless

// A persistent disclosure's arrival state has one rule, applied by the
// runtime's boot pass and again when headless-disclosure hydrates: open
// while it holds the current page's data-cui-activelink link, else as the
// session stored it. The two passes once read different selectors, so a
// group holding a hand-marked aria-current link painted open at boot and
// shut when the module loaded.

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestE2E_PersistedDisclosureBootMatchesHydration(t *testing.T) {
	owned := Disclosure(DisclosureProps{ID: "owned", Summary: render.Text("Owned"), Open: true, PersistKey: "parity:owned",
		Content: render.Raw(`<a href="/" data-cui-activelink aria-current="page">Here</a>`)}, nil)
	hand := Disclosure(DisclosureProps{ID: "hand", Summary: render.Text("Hand"), Open: true, PersistKey: "parity:hand",
		Content: render.Raw(`<a href="/elsewhere" aria-current="page">Hand-marked</a>`)}, nil)
	// Every change to either group's open state, and whether
	// headless-disclosure had loaded when it happened.
	watch := `<script>window.__opens = []; new MutationObserver((ms) => { for (const m of ms) {` +
		`const was = m.oldValue !== null, now = m.target.hasAttribute('open');` +
		`if (was !== now) window.__opens.push({id: m.target.id, now, mod: !!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-disclosure'])});` +
		`} }).observe(document.querySelector('main'), {subtree: true, attributes: true, attributeFilter: ['open'], attributeOldValue: true});</script>`
	b := startBehaviorServer(t, string(owned)+string(hand)+watch)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, disclosureLoaded) {
		t.Fatal("module never loaded")
	}
	// The session stored both groups closed; reload so the boot pass and
	// the module both read it.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`sessionStorage.setItem('gofastr.disclosure.' + encodeURIComponent('parity:owned'), '0');`+
			`sessionStorage.setItem('gofastr.disclosure.' + encodeURIComponent('parity:hand'), '0')`),
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, disclosureLoaded) {
		t.Fatal("module never loaded after the reload")
	}
	time.Sleep(300 * time.Millisecond)
	var got struct {
		Owned bool             `json:"owned"`
		Hand  bool             `json:"hand"`
		Opens []map[string]any `json:"opens"`
	}
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`({owned: document.getElementById('owned').open, hand: document.getElementById('hand').open, opens: window.__opens})`, &got)); err != nil {
		t.Fatal(err)
	}
	if !got.Owned {
		t.Error("the group holding the current data-cui-activelink link is closed; want it open over the stored state")
	}
	if got.Hand {
		t.Error("the group holding only a hand-marked aria-current link is open; want the stored closed state")
	}
	for _, o := range got.Opens {
		if o["mod"] == true {
			t.Errorf("hydration changed group %v to open=%v after the boot pass settled it: the two passes disagree (changes: %v)", o["id"], o["now"], got.Opens)
		}
	}
}
