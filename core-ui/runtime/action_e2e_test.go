package runtime

import (
	"context"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	cdruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// way the adapters drive it.

// actionSrv serves the runtime, every module by name, and two mutation endpoints: /ok settles 204 and /fail settles 422.
type actionSrv struct {
	srv  *httptest.Server
	ok   atomic.Int32
	fail atomic.Int32
	slow atomic.Int32
	// slowfail counts /slowfail: a failure that settles after /ok.
	slowfail atomic.Int32
}

// actionPage is the arm script every test body appends its buttons before.
const actionArm = `<script>
(function () {
  window.__fetches = [];
  var realFetch = window.fetch.bind(window);
  window.fetch = function () { window.__fetches.push(String(arguments[0])); return realFetch.apply(null, arguments); };
  function arm(id, spec) {
    var el = document.getElementById(id);
    window.__gofastr.action.bind(el, spec);
    return el;
  }
  window.__arm = arm;
  window.__gofastr.loadModule('action').then(function () { window.__ready = true; });
})();
</script>`

func startActionSrv(t *testing.T, body string) *actionSrv {
	t.Helper()

	s := &actionSrv{}
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Path[len("/__gofastr/runtime/"):]
		name = name[:len(name)-len(".js")]
		w.Header().Set("Content-Type", "application/javascript")
		if src, ok := Module(name); ok {
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {
		s.ok.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/fail", func(w http.ResponseWriter, r *http.Request) {
		s.fail.Add(1)
		http.Error(w, "no", http.StatusUnprocessableEntity)
	})
	// /slow holds the pending window open long enough to look at it.
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		s.slow.Add(1)
		time.Sleep(700 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	})
	// /slowfail settles 422 after the same wait as /slow: a refusal that
	// lands after a sibling's fast commit.
	mux.HandleFunc("/slowfail", func(w http.ResponseWriter, r *http.Request) {
		s.slowfail.Add(1)
		time.Sleep(700 * time.Millisecond)
		w.WriteHeader(http.StatusUnprocessableEntity)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>action</title></head><body>
  <main role="main"><span id="ready">ready</span>%s</main>
  <script src="/__gofastr/runtime.js"></script>
  %s
</body></html>`, body, actionArm)
	})
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

func actionPage(t *testing.T, s *actionSrv) context.Context {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	if !pollTrue(ctx, `window.__ready === true`) {
		t.Fatal("the action primitive never loaded")
	}
	return ctx
}

const actionBtn = `<button type="button" id="b" data-state="idle">
  <span id="idle">Follow</span><span id="done" hidden>Following</span>
</button>`

// A 2xx commits: the done part is shown, the idle part hidden, and the
// committed event fired on the button.
func TestActionCommitShowsTheDonePart(t *testing.T) {
	s := startActionSrv(t, actionBtn)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('b', { endpoint: '/ok', idle: document.getElementById('idle'), done: document.getElementById('done') }); document.addEventListener('action:committed', function () { window.__committed = true; }, { once: true });`), chromedp.Click(chromedp.ID(`b`)))
	if !pollTrue(ctx, `document.getElementById('b').getAttribute('data-state') === 'committed'`) {
		t.Fatal("the button never committed")
	}
	var doneShown, idleHidden, committed bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`!document.getElementById('done').hidden`, &doneShown), chromedptest.EvalInto(`document.getElementById('idle').hidden`, &idleHidden), chromedptest.EvalInto(`!!window.__committed`, &committed))
	if !doneShown || !idleHidden {
		t.Fatalf("label parts wrong after commit: done shown=%v idle hidden=%v", doneShown, idleHidden)
	}
	if !committed {
		t.Fatal("action:committed never fired")
	}
	if n := s.ok.Load(); n != 1 {
		t.Fatalf("endpoint hit %d times for one click, want 1", n)
	}
}

// A 422 rolls back: the rolled-back event fires, the state passes through error, and the 600ms timer returns the.
func TestActionFailureRollsBackThroughError(t *testing.T) {
	s := startActionSrv(t, actionBtn)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('b', { endpoint: '/fail', idle: document.getElementById('idle'), done: document.getElementById('done') }); document.addEventListener('action:rolled-back', function () { window.__rolled = true; }, { once: true });`), chromedp.Click(chromedp.ID(`b`)))
	if !pollTrue(ctx, `document.getElementById('b').getAttribute('data-state') === 'error'`) {
		t.Fatal("the button never entered the error state")
	}
	if !pollTrue(ctx, `window.__rolled === true`) {
		t.Fatal("action:rolled-back never fired")
	}
	if !pollTrue(ctx, `document.getElementById('b').getAttribute('data-state') === 'idle'`) {
		t.Fatal("the rollback timer never returned the button to idle")
	}
	var busyAttr string
	var disabled bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`document.getElementById('b').getAttribute('aria-busy')`, &busyAttr), chromedptest.EvalInto(`document.getElementById('b').disabled`, &disabled))
	if busyAttr != "" || disabled {
		t.Fatalf("settlement left the button busy or disabled: aria-busy=%q disabled=%v", busyAttr, disabled)
	}
}

// Committing one member of a group revokes the sibling that was
// committed, with no second request for the sibling.
func TestActionGroupRevokesTheSibling(t *testing.T) {
	s := startActionSrv(t, `<button type="button" id="g1" data-state="committed">
  <span id="g1i" hidden>Starter</span><span id="g1d">Starter ✓</span>
</button>
<button type="button" id="g2" data-state="idle">
  <span id="g2i">Pro</span><span id="g2d" hidden>Pro ✓</span>
</button>`)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('g1', { endpoint: '/ok', group: 'plan', idle: document.getElementById('g1i'), done: document.getElementById('g1d') });
            window.__arm('g2', { endpoint: '/ok', group: 'plan', idle: document.getElementById('g2i'), done: document.getElementById('g2d') });`), chromedp.Click(chromedp.ID(`g2`)))
	if !pollTrue(ctx, `document.getElementById('g2').getAttribute('data-state') === 'committed'`) {
		t.Fatal("the clicked button never committed")
	}
	var sibling string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`document.getElementById('g1').getAttribute('data-state')`, &sibling))
	if sibling != "idle" {
		t.Fatalf("sibling state = %q, want idle (revoked)", sibling)
	}
	if n := s.ok.Load(); n != 1 {
		t.Fatalf("endpoints hit %d times, want 1: the revoke is a local flip", n)
	}
}

// A committed button with an untoggle endpoint reverts on a second
// click, mirroring aria-pressed both ways when the spec asked for it.
func TestActionUntoggleReverts(t *testing.T) {
	s := startActionSrv(t, `<button type="button" id="t" data-state="committed" aria-pressed="true">
  <span id="ti" hidden>Watch</span><span id="td">Watching</span>
</button>`)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('t', { endpoint: '/ok', untoggle: '/ok', pressed: true, idle: document.getElementById('ti'), done: document.getElementById('td') }); document.addEventListener('action:untoggle', function () { window.__untoggled = true; }, { once: true });`), chromedp.Click(chromedp.ID(`t`)))
	if !pollTrue(ctx, `document.getElementById('t').getAttribute('data-state') === 'idle'`) {
		t.Fatal("the committed button never reverted")
	}
	var pressed string
	var untoggled, idleShown bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`document.getElementById('t').getAttribute('aria-pressed')`, &pressed), chromedptest.EvalInto(`!document.getElementById('ti').hidden`, &idleShown), chromedptest.EvalInto(`!!window.__untoggled`, &untoggled))
	if pressed != "false" {
		t.Fatalf("aria-pressed = %q after untoggle, want false", pressed)
	}
	if !idleShown {
		t.Fatal("the idle part is not shown after untoggle")
	}
	if !untoggled {
		t.Fatal("action:untoggle never fired")
	}
}

// Binding twice binds once: one click, one request.
func TestActionDoubleBindFiresOneRequest(t *testing.T) {
	s := startActionSrv(t, actionBtn)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('b', { endpoint: '/ok', idle: document.getElementById('idle'), done: document.getElementById('done') });
            window.__arm('b', { endpoint: '/ok', idle: document.getElementById('idle'), done: document.getElementById('done') });`), chromedp.Click(chromedp.ID(`b`)))
	if !pollTrue(ctx, `document.getElementById('b').getAttribute('data-state') === 'committed'`) {
		t.Fatal("the button never committed")
	}
	time.Sleep(300 * time.Millisecond)
	if n := s.ok.Load(); n != 1 {
		t.Fatalf("endpoint hit %d times for one click on a twice-bound button, want 1", n)
	}
}

// A button replaced through innerHTML binds afresh and works, and the replaced button's rollback timer, if one was.
func TestActionRebindAfterSwap(t *testing.T) {
	s := startActionSrv(t, `<div id="region">`+actionBtn+`</div>`)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('b', { endpoint: '/fail', idle: document.getElementById('idle'), done: document.getElementById('done') });`), chromedp.Click(chromedp.ID(`b`)))
	if !pollTrue(ctx, `document.getElementById('b').getAttribute('data-state') === 'error'`) {
		t.Fatal("the first button never entered the error state (its timer is what the swap must survive)")
	}
	// Replace the whole region, bind the new button to the good endpoint, click it, and let the OLD button's 600ms timer.
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`document.getElementById('region').innerHTML = '<button type="button" id="b2" data-state="idle"><span id="i2">Go</span><span id="d2" hidden>Gone</span></button>';
            window.__arm('b2', { endpoint: '/ok', idle: document.getElementById('i2'), done: document.getElementById('d2') });`), chromedp.Click(chromedp.ID(`b2`)))
	if !pollTrue(ctx, `document.getElementById('b2').getAttribute('data-state') === 'committed'`) {
		t.Fatal("the replacement button never committed")
	}
	time.Sleep(700 * time.Millisecond)
	var state string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`document.getElementById('b2').getAttribute('data-state')`, &state))
	if state != "committed" {
		t.Fatalf("the replaced button's timer touched the new button: state = %q", state)
	}
}

// request refuses a cross-origin URL without fetching: the origin
// check runs before the fetch, so nothing leaves the page.
func TestActionRequestRefusesCrossOrigin(t *testing.T) {
	s := startActionSrv(t, actionBtn)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__gofastr.action.request('https://elsewhere.example/mutate', 'POST')
            .then(function (ok) { window.__cross = ok; });`))
	if !pollTrue(ctx, `window.__cross === false`) {
		t.Fatal("a cross-origin request did not resolve false")
	}
	var raw string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`JSON.stringify(window.__fetches)`, &raw))
	if raw != "[]" {
		t.Fatalf("the refused request still fetched: %s", raw)
	}
}

// Pending ignores re-entry without disabling the button: a second click during the window sends nothing, the button.
func TestActionPendingIgnoresReentryAndKeepsDisabledAlone(t *testing.T) {
	s := startActionSrv(t, actionBtn)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('b', { endpoint: '/slow', idle: document.getElementById('idle'), done: document.getElementById('done') })`), chromedp.Click(chromedp.ID(`b`)))
	if !pollTrue(ctx, `document.getElementById('b').getAttribute('data-state') === 'pending'`) {
		t.Fatal("the click never reached pending")
	}
	var probe struct {
		Busy     string `json:"busy"`
		Disabled bool   `json:"disabled"`
		Focused  bool   `json:"focused"`
	}
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Click(chromedp.ID(`b`)), chromedptest.EvalInto(`(() => { const b = document.getElementById('b'); return { busy: b.getAttribute('aria-busy'), disabled: b.disabled, focused: document.activeElement === b }; })()`, &probe))
	if probe.Busy != "true" || probe.Disabled || !probe.Focused {
		t.Fatalf("pending: aria-busy=%q disabled=%v focused=%v, want busy, not disabled, and focused", probe.Busy, probe.Disabled, probe.Focused)
	}
	if !pollTrue(ctx, `document.getElementById('b').getAttribute('data-state') === 'committed'`) {
		t.Fatal("the slow request never committed")
	}
	if n := s.slow.Load(); n != 1 {
		t.Fatalf("endpoint hit %d times for two clicks, want 1: pending must ignore re-entry", n)
	}
}

// A failed commit in a group puts the sibling it displaced back: the server never accepted the new member, so the.
func TestActionGroupFailureRestoresTheSibling(t *testing.T) {
	s := startActionSrv(t, `<button type="button" id="g1" data-state="committed">
  <span id="g1i" hidden>Starter</span><span id="g1d">Starter ✓</span>
</button>
<button type="button" id="g2" data-state="idle">
  <span id="g2i">Pro</span><span id="g2d" hidden>Pro ✓</span>
</button>`)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('g1', { endpoint: '/ok', group: 'plan', idle: document.getElementById('g1i'), done: document.getElementById('g1d') });
            window.__arm('g2', { endpoint: '/fail', group: 'plan', idle: document.getElementById('g2i'), done: document.getElementById('g2d') });`), chromedp.Click(chromedp.ID(`g2`)))
	if !pollTrue(ctx, `document.getElementById('g2').getAttribute('data-state') === 'idle' && document.getElementById('g1').getAttribute('data-state') === 'committed'`) {
		var states string
		chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('g1').getAttribute('data-state') + '/' + document.getElementById('g2').getAttribute('data-state')`, &states))
		t.Fatalf("after a failed commit the states were %s, want the sibling committed again and the clicked button idle", states)
	}
	if n := s.fail.Load(); n != 1 || s.ok.Load() != 0 {
		t.Fatalf("endpoints hit fail=%d ok=%d, want one failed request and no request for the sibling", n, s.ok.Load())
	}
}

// Two members of one group clicked inside one round trip both pass the per-element re-entry guard, and the.
func TestActionGroupConcurrentClicksConvergeOnOne(t *testing.T) {
	s := startActionSrv(t, `<button type="button" id="g1" data-state="idle" aria-pressed="false">
  <span id="g1i">Starter</span><span id="g1d" hidden>Starter ✓</span>
</button>
<button type="button" id="g2" data-state="idle" aria-pressed="false">
  <span id="g2i">Pro</span><span id="g2d" hidden>Pro ✓</span>
</button>`)
	ctx := actionPage(t, s)
	// /slow holds both requests open, so the two clicks land while both
	// buttons are pending — the race the settlement-time revoke closes.
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('g1', { endpoint: '/slow', group: 'plan', pressed: true, idle: document.getElementById('g1i'), done: document.getElementById('g1d') });
            window.__arm('g2', { endpoint: '/slow', group: 'plan', pressed: true, idle: document.getElementById('g2i'), done: document.getElementById('g2d') });`), chromedp.Click(chromedp.ID(`g1`)), chromedp.Click(chromedp.ID(`g2`)))
	// Wait for both requests to settle, not for the first commit: each /slow request sleeps from its own arrival, so the.
	if !pollTrue(ctx, `(() => {
  const s = ['g1','g2'].map(function (id) { return document.getElementById(id).getAttribute('data-state'); });
  return s.indexOf('pending') === -1 && s.filter(function (v) { return v === 'committed'; }).length >= 1;
})()`) {
		var states string
		chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('g1').getAttribute('data-state') + '/' + document.getElementById('g2').getAttribute('data-state')`, &states))
		t.Fatalf("after two concurrent commits the states were %s, want both settled with one committed", states)
	}
	var probe struct {
		Committed string `json:"committed"`
		Other     string `json:"other"`
		Pressed   int    `json:"pressed"`
	}
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`(() => {
  const a = document.getElementById('g1'), b = document.getElementById('g2');
  const c = a.getAttribute('data-state') === 'committed' ? a : b;
  const o = c === a ? b : a;
  return { committed: c.getAttribute('data-state'), other: o.getAttribute('data-state'),
           pressed: (c.getAttribute('aria-pressed') === 'true') + (o.getAttribute('aria-pressed') === 'true') };
})()`, &probe))
	if probe.Committed != "committed" || probe.Other != "idle" {
		t.Fatalf("group did not converge: committed=%q other=%q, want committed/idle", probe.Committed, probe.Other)
	}
	if probe.Pressed != 1 {
		t.Fatalf("exactly one button should carry aria-pressed=\"true\", got %d", probe.Pressed)
	}
	if n := s.slow.Load(); n != 2 {
		t.Fatalf("slow endpoint hit %d times, want 2: both clicks fire their own request", n)
	}
}

// A failed untoggle is the one silent arm: the button stays committed (the revert was refused, there is nothing to.
func TestActionUntoggleFailureStaysCommittedQuietly(t *testing.T) {
	s := startActionSrv(t, `<button type="button" id="t" data-state="committed" aria-pressed="true">
  <span id="ti" hidden>Watch</span><span id="td">Watching</span>
</button>`)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('t', { endpoint: '/ok', untoggle: '/fail', pressed: true, idle: document.getElementById('ti'), done: document.getElementById('td') });
            document.addEventListener('action:rolled-back', function () { window.__rolledBack = true; }, { once: true });`), chromedp.Click(chromedp.ID(`t`)))
	// Well past the 600ms rollback timer: a timer armed by the failure
	// would have flipped the button to idle by now.
	time.Sleep(900 * time.Millisecond)
	var probe struct {
		State   string `json:"state"`
		Pressed string `json:"pressed"`
		Rolled  bool   `json:"rolled"`
	}
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`(() => { const b = document.getElementById('t'); return { state: b.getAttribute('data-state'), pressed: b.getAttribute('aria-pressed'), rolled: !!window.__rolledBack }; })()`, &probe))
	if probe.State != "committed" {
		t.Fatalf("state = %q after a failed untoggle, want committed (the revert was refused)", probe.State)
	}
	if probe.Pressed != "true" {
		t.Fatalf("aria-pressed = %q after a failed untoggle, want true", probe.Pressed)
	}
	if probe.Rolled {
		t.Fatal("action:rolled-back was dispatched on a failed untoggle: there is nothing to roll back to")
	}
	if n := s.fail.Load(); n != 1 {
		t.Fatalf("fail endpoint hit %d times, want 1", n)
	}
}

// A refused untoggle returns its member to committed, and a sibling may have committed inside the same round trip:.
func TestActionRefusedUntoggleStillConvergesTheGroup(t *testing.T) {
	s := startActionSrv(t, `<button type="button" id="a" data-state="committed" aria-pressed="true">
  <span id="ai" hidden>Starter</span><span id="ad">Starter ✓</span>
</button>
<button type="button" id="b" data-state="idle" aria-pressed="false">
  <span id="bi">Pro</span><span id="bd" hidden>Pro ✓</span>
</button>`)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('a', { endpoint: '/ok', untoggle: '/slowfail', group: 'plan', pressed: true, idle: document.getElementById('ai'), done: document.getElementById('ad') });
            window.__arm('b', { endpoint: '/ok', group: 'plan', pressed: true, idle: document.getElementById('bi'), done: document.getElementById('bd') });`), chromedp.Click(chromedp.ID(`a`)), chromedp.Click(chromedp.ID(`b`)))
	if !pollTrue(ctx, `document.getElementById('b').getAttribute('data-state') === 'committed'`) {
		t.Fatal("b never committed while a's untoggle was in flight")
	}
	if !pollTrue(ctx, `document.getElementById('a').getAttribute('data-state') === 'committed'`) {
		t.Fatal("a never returned to committed after its refused untoggle")
	}
	var probe struct {
		A       string `json:"a"`
		B       string `json:"b"`
		Pressed int    `json:"pressed"`
	}
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`(() => {
  const a = document.getElementById('a'), b = document.getElementById('b');
  return { a: a.getAttribute('data-state'), b: b.getAttribute('data-state'),
           pressed: (a.getAttribute('aria-pressed') === 'true') + (b.getAttribute('aria-pressed') === 'true') };
})()`, &probe))
	if probe.A != "committed" || probe.B != "idle" || probe.Pressed != 1 {
		t.Fatalf("group did not converge after a refused untoggle: a=%s b=%s pressed=%d, want committed/idle/1", probe.A, probe.B, probe.Pressed)
	}
	if n := s.slowfail.Load(); n != 1 {
		t.Fatalf("slowfail hit %d times, want 1", n)
	}
}

// A settlement that arrives after an island swap replaced the group belongs to a button that is no longer on the.
func TestActionSettlementOfADetachedMemberRevokesNothing(t *testing.T) {
	s := startActionSrv(t, `<div id="grp"><button type="button" id="old" data-state="idle" aria-pressed="false">
  <span id="oi">Starter</span><span id="od" hidden>Starter ✓</span>
</button></div>`)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('old', { endpoint: '/slow', group: 'plan', pressed: true, idle: document.getElementById('oi'), done: document.getElementById('od') });`), chromedp.Click(chromedp.ID(`old`)), chromedp.Evaluate[chromedp.Void](`(() => {
  document.getElementById('grp').innerHTML = '<button type="button" id="fresh" data-state="committed" aria-pressed="true"><span id="fi" hidden>Pro</span><span id="fd">Pro ✓</span></button>';
  window.__arm('fresh', { endpoint: '/ok', group: 'plan', pressed: true, idle: document.getElementById('fi'), done: document.getElementById('fd') });
})()`))
	// Past the slow route's settlement.
	time.Sleep(1100 * time.Millisecond)
	var state string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`document.getElementById('fresh').getAttribute('data-state')`, &state))
	if state != "committed" {
		t.Fatalf("the fresh member is %q after the detached member settled, want committed: a settlement for a button that left the page revoked the new page's member", state)
	}
	if n := s.slow.Load(); n != 1 {
		t.Fatalf("slow hit %d times, want 1", n)
	}
}

// A refusal that lands after another member committed must not restore the member it displaced: the group would end.
func TestActionRefusalKeepsALaterCommit(t *testing.T) {
	s := startActionSrv(t, `<button type="button" id="g1" data-state="committed">
  <span id="g1i" hidden>Starter</span><span id="g1d">Starter ✓</span>
</button>
<button type="button" id="g2" data-state="idle">
  <span id="g2i">Pro</span><span id="g2d" hidden>Pro ✓</span>
</button>
<button type="button" id="g3" data-state="idle">
  <span id="g3i">Team</span><span id="g3d" hidden>Team ✓</span>
</button>`)
	ctx := actionPage(t, s)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('g1', { endpoint: '/ok', group: 'plan', idle: document.getElementById('g1i'), done: document.getElementById('g1d') });
            window.__arm('g2', { endpoint: '/slowfail', group: 'plan', idle: document.getElementById('g2i'), done: document.getElementById('g2d') });
            window.__arm('g3', { endpoint: '/ok', group: 'plan', idle: document.getElementById('g3i'), done: document.getElementById('g3d') });`), chromedp.Click(chromedp.ID(`g2`)), chromedp.Click(chromedp.ID(`g3`)))
	const states = `['g1','g2','g3'].map(function (id) { return document.getElementById(id).getAttribute('data-state'); }).join('/')`
	if !pollTrue(ctx, `(() => { const s = `+states+`; return s.indexOf('pending') === -1 && s.indexOf('error') === -1 && s.split('/')[1] === 'idle'; })()`) {
		var got string
		chromedp.Do(ctx, chromedptest.EvalInto(states, &got))
		t.Fatalf("the refused member never settled back to idle: %s", got)
	}
	var got string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(states, &got))
	if got != "idle/idle/committed" {
		t.Fatalf("states g1/g2/g3 = %s, want idle/idle/committed: the refusal restored the member it displaced over a later commit", got)
	}
	if s.slowfail.Load() != 1 || s.ok.Load() != 1 {
		t.Fatalf("endpoints hit slowfail=%d ok=%d, want 1/1", s.slowfail.Load(), s.ok.Load())
	}
}

// When the done label is shorter than the idle label (e.g.
func TestActionPendingKeepsInlineSize(t *testing.T) {
	s := startActionSrv(t, `<style>#b { min-inline-size: var(--cui-action-min-w, auto); }</style>
<button type="button" id="b" data-state="idle">
  <span id="idle">Sync (fails 422)</span><span id="done" hidden>Synced</span>
</button>`)
	ctx := actionPage(t, s)
	var before float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.__arm('b', { endpoint: '/slowfail', idle: document.getElementById('idle'), done: document.getElementById('done') })`), chromedptest.EvalInto(`document.getElementById('b').getBoundingClientRect().width`, &before), chromedp.Click(chromedp.ID(`b`)))
	if !pollTrue(ctx, `document.getElementById('b').getAttribute('data-state') === 'pending'`) {
		t.Fatal("click never entered pending")
	}
	var during float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`document.getElementById('b').getBoundingClientRect().width`, &during))
	if during+0.5 < before {
		t.Fatalf("pending collapsed button width from %.1fpx to %.1fpx", before, during)
	}
	if !pollTrue(ctx, `document.getElementById('b').getAttribute('data-state') === 'idle'`) {
		t.Fatal("slowfail never settled back to idle")
	}
	var minW string
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`document.getElementById('b').style.getPropertyValue('--cui-action-min-w')`, &minW))
	if minW != "" {
		t.Fatalf("idle left --cui-action-min-w=%q, want cleared", minW)
	}
}

// The action module's group registry (src/action.js) is a Map of Sets: the truth about what is bound.
func TestActionPrunesGroupMembersOnNavigate(t *testing.T) {
	srv := startGroupRetentionSrv(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	if !pollTrue(ctx, `window.__ready === true`) {
		t.Fatal("the action primitive never loaded")
	}
	if !pollTrue(ctx, `window.__gofastr.action._groupCount() === 1`) {
		t.Fatal("the grouped button never joined the group registry")
	}
	// Real SPA navigation: the runtime intercepts the anchor, swaps main's content, THEN dispatches gofastr:navigate —.
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Click(chromedp.ID(`nav`)), chromedp.WaitVisible(chromedp.ID(`bmark`)))
	if !pollTrue(ctx, `window.__gofastr.action._groupCount() === 0`) {
		t.Fatal("the group registry still holds the detached button after gofastr:navigate")
	}
}

func startGroupRetentionSrv(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, `[]`)
	})
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	page := func(body string) string {
		return `<!doctype html><html><head><title>group retention</title>` +
			// Inline route manifest: without it the router does not intercept the anchor and the click becomes a full page load.
			`<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/b"}]</script>` +
			`</head><body>` + body +
			`<span id="ready">ready</span>` +
			`<script src="/__gofastr/runtime.js"></script>` +
			`<script>
(function () {
  window.__gofastr.loadModule('action').then(function () {
    var el = document.getElementById('g');
    if (el) window.__gofastr.action.bind(el, { endpoint: '/ok', group: 'plan',
      idle: document.getElementById('gi'), done: document.getElementById('gd') });
    window.__ready = true;
  });
})();
</script>` +
			`</body></html>`
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var body string
		if r.URL.Path == "/b" {
			body = `<main><p id="bmark">page B</p></main>`
		} else {
			body = `<main><button type="button" id="g" data-state="idle">
  <span id="gi">Follow</span><span id="gd" hidden>Following</span>
</button>
<a id="nav" href="/b">go to B</a></main>`
		}
		fmt.Fprint(w, page(body))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// An action's answer carries its message as a string, which the kernel hands to _toastOrFallback.
func TestStringActionMessageFallsBack(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name          string
		moduleFailing bool
	}{
		{name: "module unavailable", moduleFailing: true},
		{name: "no toast stack"},
	} {
		t.Run(arm.name, func(t *testing.T) {
			srv := stringMessageServer(t, arm.moduleFailing)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			var answer string
			chromedptest.MustDof(t, ctx, "no fallback notice for the action's string message",
				chromedp.Navigate(srv.URL+"/"),
				chromedp.WaitVisible(chromedp.ID(`m`)),
				chromedptest.EvalInto(`__gofastr._serverActionFor('orders', 'save').then((result) => result && result.message)`, &answer, chromedp.EvalAwaitPromise),
				chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-toast-fallback]')`, chromedp.WithPollingTimeout(10*time.Second)),
			)
			var text string
			var loaded bool
			chromedptest.MustDo(t, ctx,
				chromedptest.EvalInto(`document.querySelector('[data-cui-toast-fallback]').textContent`, &text),
				chromedptest.EvalInto(`!!(__gofastr.loadedModules || {})['headless-feedback']`, &loaded),
			)
			if loaded == arm.moduleFailing {
				t.Fatalf("feedback module loaded = %v, want %v: the arm did not run", loaded, !arm.moduleFailing)
			}
			if answer != "Order saved" || !strings.Contains(text, "Order saved") {
				t.Fatalf("action answered %q; fallback region reads %q, want the message", answer, text)
			}
		})
	}
}

// stringMessageServer serves a page whose action answers with a string
// message, failing the feedback module when moduleFailing.
func stringMessageServer(t *testing.T, moduleFailing bool) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/action", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, `{"status":"ok","message":"Order saved"}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head>`+
			`<script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>`+
			`</head><body><main role="main" tabindex="-1" id="m">m</main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if moduleFailing && strings.HasSuffix(r.URL.Path, "/headless-feedback.js") {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestActionMount_FiresOnHydration drives the data-action-mount contract in a real browser: a component action.
func TestActionMount_FiresOnHydration(t *testing.T) {
	t.Parallel()
	runActionMount(t, "")
}

// The host emits runtime.js and the action scripts with defer.
func TestActionMount_FiresWhenDeferred(t *testing.T) {
	t.Parallel()
	runActionMount(t, " defer")
}

func runActionMount(t *testing.T, attr string) {
	t.Helper()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	// actions.js as emitted by uihost.actionsToJS: register a handler keyed
	// by the action name. The handler fills #out so we can observe the fire.
	mux.HandleFunc("/__gofastr/actions.js", func(w http.ResponseWriter, r *http.Request) {
		writeJS(w, `(() => {
  const G = window.__gofastr;
  G.register("test-comp", {
    "fill-on-mount": (params) => { document.getElementById('out').textContent = 'mounted:' + (params.label || ''); }
  });
})();`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head></head><body>
  <div data-component="test-comp">
    <section data-action-mount="fill-on-mount" data-param-label="ok"></section>
    <span id="out">idle</span>
  </div>
  <script%[1]s src="/__gofastr/runtime.js"></script>
  <script%[1]s src="/__gofastr/actions.js"></script>
</body></html>`, attr)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var out string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`document.getElementById('out').textContent === 'mounted:ok'`), chromedptest.Into(&out, chromedp.Text(chromedp.ID(`out`))))
	if out != "mounted:ok" {
		t.Errorf("data-action-mount did not fire on hydration: out=%q", out)
	}
}

// A component inserted after load (an intercepted route's overlay, an island swap, a widget's chrome) carries the.
func TestActionMountFiresForInsertedComponent(t *testing.T) {
	t.Parallel()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	mux.HandleFunc("/__gofastr/widget/test-comp.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, `(() => { window.__fires = 0; window.__gofastr.register("test-comp", {
  "fill-on-mount": (params) => { window.__fires++; for (const o of document.querySelectorAll('[data-component="test-comp"] .out')) o.textContent = 'mounted:' + (params.label || ''); }
}); })();`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><script>window.__gofastr_actions = {"test-comp": "h"};</script></head><body><div id="host"></div>
  <script src="/__gofastr/runtime.js"></script><script src="/__gofastr/widget/test-comp.js?v=h"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	var fires int
	err = chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.Poll[chromedp.Void](`window.__fires === 0 && !!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.actionloader)`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML = '<div data-component="test-comp"><section data-action-mount="fill-on-mount" data-param-label="ok"></section><span class="out">idle</span></div>'; 0`),
		chromedp.Poll[chromedp.Void](`document.querySelector('.out').textContent === 'mounted:ok'`, chromedp.WithPollingTimeout(3*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`window.__fires`, &fires),
	)
	if err != nil {
		t.Fatalf("an inserted component's data-action-mount never fired: %v", err)
	}
	if fires != 1 {
		t.Errorf("mount fired %d times, want once", fires)
	}
	// A navigation swaps the DOM and dispatches gofastr:navigate in the
	// same task; the observer then sees the same nodes. One fire, still.
	err = chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__fires = 0;
document.getElementById('host').innerHTML = '<div data-component="test-comp"><section data-action-mount="fill-on-mount" data-param-label="nav"></section><span class="out">idle</span></div>';
window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: {} })); 0`),
		chromedp.Poll[chromedp.Void](`document.querySelector('.out').textContent === 'mounted:nav'`, chromedp.WithPollingTimeout(3*time.Second)),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`window.__fires`, &fires),
	)
	if err != nil {
		t.Fatal(err)
	}
	if fires != 1 {
		t.Errorf("a navigated swap fired its mount %d times, want once", fires)
	}
}

// A component inserted after load (an overlay, an island swap) whose compiled action script this page has not loaded.
func TestActionLoaderLoadsInsertedComponentScript(t *testing.T) {
	t.Parallel()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var lateHits, ctorHits atomic.Int32
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, js)
	})
	mux.HandleFunc("/__gofastr/widget/late-comp.js", func(w http.ResponseWriter, _ *http.Request) {
		if lateHits.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeJS(w, `window.__gofastr.register("late-comp", {
  "fill": () => { for (const o of document.querySelectorAll('[data-component="late-comp"] .out')) o.textContent = 'mounted'; }
});`)
	})
	mux.HandleFunc("/__gofastr/widget/constructor.js", func(w http.ResponseWriter, _ *http.Request) {
		ctorHits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><script>window.__gofastr_actions = {"late-comp": "h1"};</script></head>
<body><div id="host"></div><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	insert := `document.getElementById('host').innerHTML = '<div data-component="constructor"></div><div data-component="late-comp"><i data-action-mount="fill"></i><span class="out">idle</span></div>'; 0`
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.actionloader)`), chromedp.Evaluate[chromedp.Void](insert))
	deadline := time.Now().Add(5 * time.Second)
	for lateHits.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if lateHits.Load() < 1 {
		t.Fatal("the inserted component's action script was never requested")
	}
	time.Sleep(300 * time.Millisecond)
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML = ''; 0`),
		chromedp.Evaluate[chromedp.Void](insert),
		chromedp.Poll[chromedp.Void](`document.querySelector('[data-component="late-comp"] .out').textContent === 'mounted'`, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("after a failed load the script was not asked for again or the mount never fired (%d requests): %v", lateHits.Load(), err)
	}
	if n := ctorHits.Load(); n != 0 {
		t.Errorf("data-component=\"constructor\" requested its script %d times: a prototype member read as a manifest entry", n)
	}
}

// A component action script whose first load fails (a 5xx, a network blip) must load again on the next navigation.
func TestActionScriptReloadsAfterAFailure(t *testing.T) {
	testActionScriptRetry(t, false)
}

func TestSSRActionScriptRetries(t *testing.T) {
	testActionScriptRetry(t, true)
}

func testActionScriptRetry(t *testing.T, ssr bool) {
	t.Helper()
	var hits atomic.Int32
	srv := actionRetryServer(t, ssr, &hits)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	)
	if !pollTrue(ctx, `window.__ready === true`) {
		t.Fatal("the actionloader module never loaded")
	}
	// The first fetch answers 502; wait until the browser has given up on it.
	deadline := time.Now().Add(4 * time.Second)
	for hits.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !ssr && hits.Load() != 1 {
		t.Fatalf("the component script was fetched %d times on boot, want 1", hits.Load())
	}
	time.Sleep(300 * time.Millisecond)
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { root: document } }))`))
	if !pollTrue(ctx, `window.__cmpLoaded === 1`) {
		t.Fatalf("after a failed load the next navigation fetched the script %d times in total, want a second fetch that loads it", hits.Load())
	}
	var scripts int
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`document.querySelectorAll('script[src^="/__gofastr/widget/cmp.js"]').length`, &scripts))
	if scripts != 1 {
		t.Fatalf("%d component script elements on the page, want 1: the failed one is removed", scripts)
	}
}

// actionRetryServer serves a page whose component script answers 502 on
// its first fetch, counting fetches in hits; ssr seeds the script tag.
func actionRetryServer(t *testing.T, ssr bool, hits *atomic.Int32) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Path[len("/__gofastr/runtime/"):]
		name = name[:len(name)-len(".js")]
		w.Header().Set("Content-Type", "application/javascript")
		if src, ok := Module(name); ok {
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/__gofastr/widget/cmp.js", func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		writeJS(w, `window.__cmpLoaded = (window.__cmpLoaded || 0) + 1;`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		seed := ""
		if ssr {
			seed = `<script defer src="/__gofastr/widget/cmp.js?v=h1"></script>`
		}
		writeHTML(w, `<!doctype html><html><head><title>loader</title>`+seed+`</head><body>
  <main role="main"><span id="ready">ready</span><div data-component="cmp">x</div></main>
  <script>window.__gofastr_actions = { cmp: 'h1' };</script>
  <script src="/__gofastr/runtime.js"></script>
  <script>window.__gofastr.loadModule('actionloader').then(function () { window.__ready = true; });</script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// Browser coverage for the behaviour seam (core-ui/ARCHITECTURE.md, "What must be tested" → browser, in core-ui/runtime).

// probeBehaviorJS is an IIFE keeping the module contract (spec section "The module contract"): binds only its own.
const probeBehaviorJS = `(function () {
  'use strict';
  var NAME = 'probe-beh';
  var NS = window.__gofastr = window.__gofastr || {};
  function wire(el) {
    if (el.getAttribute('data-probe-attached')) return;
    el.setAttribute('data-probe-attached', '1');
  }
  function scan(root) {
    var scope = root && root.querySelectorAll ? root : document;
    if (scope.matches && scope.matches('[data-probe]')) wire(scope);
    var nodes = scope.querySelectorAll('[data-probe]');
    for (var i = 0; i < nodes.length; i++) wire(nodes[i]);
  }
  scan(document);
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();`

// registerProbe isolates the registry and registers probe-beh with the
// given extra options (Markers("[data-probe]") is always applied).
func registerProbe(t *testing.T, opts ...registry.BehaviorOption) {
	t.Helper()
	registry.IsolateForTest(t)
	all := append([]registry.BehaviorOption{registry.Markers("[data-probe]")}, opts...)
	registry.RegisterBehavior("probe-beh", probeBehaviorJS, all...)
}

// probeServer serves runtime.js, the probe module (500 when fail is set) and one page built from head and body.
type probeServer struct {
	srv     *httptest.Server
	hits    atomic.Int32
	lastURL atomic.Value // string
}

func startProbeServer(t *testing.T, head, body string, fail bool) *probeServer {
	t.Helper()

	mod, ok := Module("probe-beh")
	if !ok {
		t.Fatal("probe-beh not served by runtime.Module after registration")
	}
	p := &probeServer{}
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/probe-beh.js", func(w http.ResponseWriter, r *http.Request) {
		p.hits.Add(1)
		p.lastURL.Store(r.URL.String())
		w.Header().Set("Content-Type", "application/javascript")
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Write([]byte(mod))
	})
	// Other embedded modules the kernel decides to load (activelink and friends) must get JavaScript, not the page HTML:.
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		w.Header().Set("Content-Type", "application/javascript")
		if src, ok := Module(name); ok {
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>probe</title>%s</head><body>
  <main role="main"><span id="ready">ready</span>%s</main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`, head, body)
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

// inlineBehaviorsBlock builds the #gofastr-behaviors block from BehaviorsJSON, the shape.
func inlineBehaviorsBlock(t *testing.T) string {
	t.Helper()
	buf := BehaviorsJSON()
	if buf == nil {
		t.Fatal("BehaviorsJSON returned nil for a registered behaviour")
	}
	return `<script type="application/json" id="gofastr-behaviors">` + string(buf) + `</script>`
}

// pollTrue evaluates js (a boolean expression) until it is true or the
// bounded budget runs out. Polls instead of sleeping a fixed settle.
func pollTrue(ctx context.Context, js string) bool {
	for range 40 {
		var v bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(js, &v)); err == nil && v {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

const attachedExpr = `!!(document.querySelector('[data-probe]') && document.querySelector('[data-probe]').getAttribute('data-probe-attached'))`

// A page whose DOM carries the marker fetches the registered module
// exactly once and the module attaches (writes its probe attribute).
func TestBehaviorLoadsOnMarker(t *testing.T) {
	registerProbe(t)
	p := startProbeServer(t, inlineBehaviorsBlock(t), `<p data-probe>probe target</p>`, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))

	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	if !pollTrue(ctx, attachedExpr) {
		t.Fatal("marker element never got data-probe-attached after module load")
	}
	if n := p.hits.Load(); n != 1 {
		t.Fatalf("module fetched %d times, want exactly 1", n)
	}
}

// A page without the marker never fetches the module.
func TestBehaviorNoMarkerNoFetch(t *testing.T) {
	registerProbe(t)
	p := startProbeServer(t, inlineBehaviorsBlock(t), ``, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))

	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(700*time.Millisecond))
	if n := p.hits.Load(); n != 0 {
		t.Fatalf("module fetched %d times without any marker, want 0", n)
	}
}

// A marker inserted after boot (island swap, widget mount) loads the
// module through the insertion scan and attaches.
func TestBehaviorLoadsOnInsertedMarker(t *testing.T) {
	registerProbe(t)
	p := startProbeServer(t, inlineBehaviorsBlock(t), ``, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))

	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`(() => {
            const el = document.createElement('p');
            el.setAttribute('data-probe', '1');
            el.id = 'inserted';
            el.textContent = 'late marker';
            document.body.appendChild(el);
        })()`))
	if !pollTrue(ctx, attachedExpr) {
		t.Fatal("inserted marker never attached — MutationObserver scan missed the registered behaviour")
	}
	if n := p.hits.Load(); n != 1 {
		t.Fatalf("module fetched %d times for inserted marker, want 1", n)
	}
}

// After a client navigation the module's registered scanner runs over the new document: the module is already loaded.
func TestBehaviorScannerRunsAfterNavigate(t *testing.T) {
	registerProbe(t)
	p := startProbeServer(t, inlineBehaviorsBlock(t), `<p data-probe>first page marker</p>`, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))

	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	if !pollTrue(ctx, attachedExpr) {
		t.Fatal("module never attached on the first page")
	}
	// Swap in a fresh document body (what a SPA nav does to <main>),
	// then fire the navigate event the runtime dispatches after a swap.
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`(() => {
            const main = document.querySelector('main');
            main.innerHTML = '<span id="ready">ready</span><p data-probe>new document marker</p>';
            window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { path: '/next' } }));
        })()`))
	if !pollTrue(ctx, attachedExpr) {
		t.Fatal("scanner never ran over the post-navigation document")
	}
	if n := p.hits.Load(); n != 1 {
		t.Fatalf("module fetched %d times across a client navigation, want 1 (scanner reuse, no refetch)", n)
	}
}

// LoadIdle defers the load through requestIdleCallback and the module
// still attaches.
func TestBehaviorLoadIdleAttaches(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		name, head := "idle", ""
		if fallback {
			name, head = "timeout", `<script>window.requestIdleCallback = undefined;</script>`
		}
		t.Run(name, func(t *testing.T) {
			registerProbe(t, registry.LoadIdle())
			p := startProbeServer(t, head+inlineBehaviorsBlock(t), `<p data-probe>idle target</p>`, false)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
			if !pollTrue(ctx, attachedExpr) {
				t.Fatal("idle behaviour never attached after the idle callback ran")
			}
			if n := p.hits.Load(); n != 1 {
				t.Fatalf("module fetched %d times, want 1", n)
			}
		})
	}
}

// data-cui-prefetch="<name>" on hover fetches the registered module
// before any click, the warm-the-cache path.
func TestBehaviorHoverPrefetch(t *testing.T) {
	registerProbe(t)
	p := startProbeServer(t, inlineBehaviorsBlock(t), ``, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))

	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`(() => {
            const btn = document.createElement('button');
            btn.setAttribute('data-cui-prefetch', 'probe-beh');
            btn.textContent = 'prefetch probe';
            document.body.appendChild(btn);
            btn.dispatchEvent(new PointerEvent('pointerover', { bubbles: true }));
        })()`))
	if !pollTrue(ctx, `!!window.__gofastr.loadedModules['probe-beh']`) {
		t.Fatal("hover on data-cui-prefetch never loaded the registered module")
	}
	if n := p.hits.Load(); n != 1 {
		t.Fatalf("module fetched %d times on hover prefetch, want 1", n)
	}
}

// A failing fetch (500 on the module URL) leaves the page usable: the marker element stays, loadedModules stays.
func TestBehaviorFailedFetchLeavesPageUsable(t *testing.T) {
	registerProbe(t)
	p := startProbeServer(t, inlineBehaviorsBlock(t), `<p data-probe>doomed</p>`, true)

	var exceptions atomic.Int32
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedp.Listen(ctx, func(ev any) {
		if _, ok := ev.(*cdruntime.EventExceptionThrown); ok {
			exceptions.Add(1)
		}
	})

	var stillThere, loaded, alive bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.Send(cdruntime.Enable, cdp.Empty{}), chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(800*time.Millisecond), chromedptest.EvalInto(`!!document.querySelector('[data-probe]')`, &stillThere), chromedptest.EvalInto(`!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules['probe-beh'])`, &loaded), chromedptest.EvalInto(`1 + 1 === 2`, &alive))
	if p.hits.Load() == 0 {
		t.Fatal("module was never requested — failure path not exercised")
	}
	if !stillThere {
		t.Error("marker element disappeared after a failed module fetch")
	}
	if loaded {
		t.Error("loadedModules['probe-beh'] is truthy after a failed fetch")
	}
	if !alive {
		t.Error("page stopped evaluating scripts after a failed module fetch")
	}
	if n := exceptions.Load(); n != 0 {
		t.Fatalf("%d uncaught exceptions after a failed module fetch", n)
	}
}

// The global path: window.__gofastr_behaviors assigned by a classic
// script BEFORE runtime.js is honoured when no inline block exists.
func TestBehaviorGlobalManifestPath(t *testing.T) {
	registerProbe(t)
	head := `<script>window.__gofastr_behaviors = {"probe-beh":{"s":["[data-probe]"]}};</script>`
	p := startProbeServer(t, head, `<p data-probe>global path</p>`, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))

	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	if !pollTrue(ctx, attachedExpr) {
		t.Fatal("behaviour declared only through window.__gofastr_behaviors never attached")
	}
	if n := p.hits.Load(); n != 1 {
		t.Fatalf("module fetched %d times, want 1", n)
	}
}

// The module is fetched with the ?v=<hash> the module manifest carries:
// the fetched URL must carry the hash runtime.ModuleHash computed.
func TestBehaviorFetchCarriesManifestHash(t *testing.T) {
	registerProbe(t)
	hash := ModuleHash("probe-beh")
	if hash == "" {
		t.Fatal("ModuleHash returned empty for a registered behaviour")
	}
	head := inlineBehaviorsBlock(t) +
		`<script type="application/json" id="gofastr-runtime-modules">{"probe-beh":"` + hash + `"}</script>`
	p := startProbeServer(t, head, `<p data-probe>versioned</p>`, false)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))

	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	if !pollTrue(ctx, attachedExpr) {
		t.Fatal("module never attached; hash-bearing manifest test setup broken")
	}
	got, _ := p.lastURL.Load().(string)
	want := "/__gofastr/runtime/probe-beh.js?v=" + hash
	if got != want {
		t.Fatalf("fetched module URL = %q, want %q", got, want)
	}
}

// depBehaviorJS records, at its own evaluation time, whether its requirement had already registered.
const depBehaviorJS = `(function () {
  'use strict';
  var NS = window.__gofastr = window.__gofastr || {};
  var lm = NS.loadedModules = NS.loadedModules || {};
  window.__depReadyAtEval = !!(Object.prototype.hasOwnProperty.call(lm, 'probe-dep') && lm['probe-dep']);
  lm['probe-beh'] = true;
})();`

const depRequirementJS = `(function () {
  'use strict';
  var NS = window.__gofastr = window.__gofastr || {};
  (NS.loadedModules = NS.loadedModules || {})['probe-dep'] = true;
})();`

// depProbeServer counts fetches per module name, delays the requirement's script by 300ms (so a dependent that does.
type depProbeServer struct {
	srv    *httptest.Server
	hits   map[string]*atomic.Int32
	broken atomic.Bool
}

func startDepProbeServer(t *testing.T, head, body string) *depProbeServer {
	t.Helper()

	p := &depProbeServer{hits: map[string]*atomic.Int32{"probe-dep": {}, "probe-beh": {}}}
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/probe-dep.js", func(w http.ResponseWriter, r *http.Request) {
		p.hits["probe-dep"].Add(1)
		w.Header().Set("Content-Type", "application/javascript")
		time.Sleep(300 * time.Millisecond)
		w.Write([]byte(depRequirementJS))
	})
	mux.HandleFunc("/__gofastr/runtime/probe-beh.js", func(w http.ResponseWriter, r *http.Request) {
		p.hits["probe-beh"].Add(1)
		w.Header().Set("Content-Type", "application/javascript")
		if p.broken.Load() {
			w.Write([]byte(`throw new Error('probe exploded before registering');`))
			return
		}
		w.Write([]byte(depBehaviorJS))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		w.Header().Set("Content-Type", "application/javascript")
		if src, ok := Module(name); ok {
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>deps</title>%s</head><body>
  <main role="main"><span id="ready">ready</span>%s</main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`, head, body)
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

// A behaviour with Requires loads its requirement first: the dependent's script evaluates only after the requirement.
func TestBehaviorRequiresLoadsTheRequirementFirst(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("probe-dep", depRequirementJS, registry.Markers("[data-probe-dep]"))
	registry.RegisterBehavior("probe-beh", depBehaviorJS,
		registry.Markers("[data-probe]"), registry.Requires("probe-dep"))

	p := startDepProbeServer(t, inlineBehaviorsBlock(t), `<p data-probe>dependent</p>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	if !pollTrue(ctx, `window.__depReadyAtEval === true`) {
		t.Fatal("the dependent evaluated before its requirement had registered")
	}
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules['probe-beh'])`) {
		// This fixture's dependent sets no probe attribute; its
		// registration flag is the attachment signal.
		t.Fatal("the dependent never registered")
	}
	if n := p.hits["probe-dep"].Load(); n != 1 {
		t.Fatalf("requirement fetched %d times, want 1", n)
	}
	if n := p.hits["probe-beh"].Load(); n != 1 {
		t.Fatalf("dependent fetched %d times, want 1", n)
	}
}

// A module whose script runs and never registers is not loaded: the loader rejects with 'module failed to register',.
func TestBehaviorThatNeverRegistersRejectsAndRetries(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("probe-beh", depBehaviorJS, registry.Markers("[data-probe]"))

	// No marker on the page: the only loads are the two the test makes,
	// so the fetch counts say exactly what the loader did.
	p := startDepProbeServer(t, inlineBehaviorsBlock(t), `<p>no marker</p>`)
	p.broken.Store(true)
	var armed string
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedptest.EvalInto(`(() => {
            window.__gofastr.loadModule('probe-beh')
              .then(() => { window.__retry = 'resolved'; },
                    (e) => { window.__retry = 'rejected:' + e.message; });
            return 'armed';
        })()`, &armed))
	if !pollTrue(ctx, `window.__retry === 'rejected:module failed to register'`) {
		t.Fatal("a script that ran and never registered did not reject with 'module failed to register'")
	}
	if n := p.hits["probe-beh"].Load(); n != 1 {
		t.Fatalf("module fetched %d times before the retry, want 1", n)
	}
	// Serve the good body and load again: the dropped cached promise means a fresh fetch, not a fulfilled promise for.
	p.broken.Store(false)
	chromedptest.MustDof(t, ctx, "chromedp", chromedptest.EvalInto(`(() => {
            window.__retry = '';
            window.__gofastr.loadModule('probe-beh')
              .then(() => { window.__retry = 'resolved'; },
                    (e) => { window.__retry = 'rejected:' + e.message; });
            return 'armed';
        })()`, &armed))
	if !pollTrue(ctx, `window.__retry === 'resolved'`) {
		t.Fatal("the retry after the server recovered did not resolve")
	}
	if n := p.hits["probe-beh"].Load(); n != 2 {
		t.Fatalf("module fetched %d times after the retry, want 2", n)
	}
}

// data-cui-prefetch on the dependent warms the requirement too, because prefetch goes through loadModule and.
func TestBehaviorPrefetchWarmsRequirements(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("probe-dep", depRequirementJS, registry.Markers("[data-probe-dep]"))
	registry.RegisterBehavior("probe-beh", depBehaviorJS,
		registry.Markers("[data-probe]"), registry.Requires("probe-dep"))

	p := startDepProbeServer(t, inlineBehaviorsBlock(t), ``)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`(() => {
            const btn = document.createElement('button');
            btn.setAttribute('data-cui-prefetch', 'probe-beh');
            btn.textContent = 'prefetch';
            document.body.appendChild(btn);
            btn.dispatchEvent(new PointerEvent('pointerover', { bubbles: true }));
        })()`))
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules['probe-beh'])`) {
		t.Fatal("hover prefetch never loaded the dependent")
	}
	if n := p.hits["probe-dep"].Load(); n != 1 {
		t.Fatalf("requirement fetched %d times on hover prefetch, want 1", n)
	}
	if n := p.hits["probe-beh"].Load(); n != 1 {
		t.Fatalf("dependent fetched %d times on hover prefetch, want 1", n)
	}
}

// A malformed behaviours manifest must not take the page down: the kernel's _registered reader catches the bad.
func TestBehaviorMalformedManifestsLeaveTheKernelStanding(t *testing.T) {
	cases := []struct {
		name string
		head string
	}{
		{
			name: "global is not a descriptor map",
			head: `<script>window.__gofastr_behaviors = 'certainly not json';</script>`,
		},
		{
			name: "inline block is not JSON",
			head: `<script type="application/json" id="gofastr-behaviors">{"probe-beh": oops</script>`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			registerProbe(t)
			p := startProbeServer(t, tc.head, `<p data-probe>probe marker</p><p data-cui-reveal="fade-up" id="rev">reveal marker</p>`, false)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(p.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
			// The kernel booted far enough to run its own module
			// table: the reveal marker drives a real module load.
			if !pollTrue(ctx, `!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.reveal)`) {
				t.Fatal("the kernel's own module table stopped loading after a malformed behaviours manifest")
			}
			// And the broken registry loaded nothing.
			time.Sleep(300 * time.Millisecond)
			if n := p.hits.Load(); n != 0 {
				t.Fatalf("the malformed manifest still loaded the probe module: %d fetches, want 0", n)
			}
			if el := pollTrue(ctx, `!!document.querySelector('[data-probe]')`); !el {
				t.Fatal("the marker element left the page")
			}
		})
	}
}

// Browser coverage for the interaction bridge's registered-descriptor path (core-ui/ARCHITECTURE.md, "Dependencies.

// probeInteractionJS is a registered behaviour keeping the module contract: loadedModules flag FIRST, then the.
const probeInteractionJS = `(function () {
  'use strict';
  var NAME = 'probe-ia';
  var NS = window.__gofastr = window.__gofastr || {};
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;
  document.addEventListener('click', function (e) {
    var t = e.target && e.target.closest ? e.target.closest('[data-ia-go]') : null;
    if (!t) return;
    window.__iaClicks = (window.__iaClicks || 0) + 1;
    window.__iaClicked = t.id;
  });
  document.addEventListener('keydown', function (e) {
    var t = e.target && e.target.closest ? e.target.closest('[data-ia-scope]') : null;
    if (!t) return;
    window.__iaKeys = window.__iaKeys || [];
    window.__iaKeys.push(e.key);
  });
})();`

// registerInteractionProbe isolates the registry and registers
// probe-ia with the given options beside its marker.
func registerInteractionProbe(t *testing.T, opts ...registry.BehaviorOption) {
	t.Helper()
	registry.IsolateForTest(t)
	all := append([]registry.BehaviorOption{registry.Markers("[data-ia]")}, opts...)
	registry.RegisterBehavior("probe-ia", probeInteractionJS, all...)
}

// iaServer serves the composed runtime, the probe module behind a gate (the cold-cache window the bridge exists.
type iaServer struct {
	srv        *httptest.Server
	hits       atomic.Int32
	requested  chan struct{}
	gate       chan struct{}
	releaseOne sync.Once
}

func (s *iaServer) release() { s.releaseOne.Do(func() { close(s.gate) }) }

func startIAServer(t *testing.T, head, body, tail string) *iaServer {
	t.Helper()

	mod, ok := Module("probe-ia")
	if !ok {
		t.Fatal("probe-ia not served by runtime.Module after registration")
	}
	s := &iaServer{requested: make(chan struct{}), gate: make(chan struct{})}
	requestedOnce := sync.Once{}
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/probe-ia.js", func(w http.ResponseWriter, _ *http.Request) {
		s.hits.Add(1)
		requestedOnce.Do(func() { close(s.requested) })
		<-s.gate
		writeJS(w, mod)
	})
	// Other embedded modules the kernel decides to load must get
	// JavaScript, not the page HTML.
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		w.Header().Set("Content-Type", "application/javascript")
		if src, ok := Module(name); ok {
			_, _ = w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>ia</title>%s</head><body>
  <main role="main"><span id="ready">ready</span>%s</main>
  <script src="/__gofastr/runtime.js"></script>
  <script>%s</script>
</body></html>`, head, body, tail)
	})
	s.srv = httptest.NewServer(mux)
	// LIFO: the gate opens before the server closes, so Close never
	// waits on a held response.
	t.Cleanup(s.srv.Close)
	t.Cleanup(s.release)
	return s
}

// iaGoto navigates without waiting for the load event the held module
// would stall.
func iaGoto(t *testing.T, ctx context.Context, url string) {
	t.Helper()
	chromedptest.MustDof(t, ctx, "chromedp setup", chromedp.Evaluate[chromedp.Void](fmt.Sprintf("location.href = %q", url)), chromedp.WaitVisible(chromedp.ID(`ready`)))
}

// iaWaitRequested blocks until the kernel's marker scan has fetched the (held) probe module, so the interaction that.
func iaWaitRequested(t *testing.T, s *iaServer) {
	t.Helper()
	select {
	case <-s.requested:
	case <-time.After(10 * time.Second):
		t.Fatal("the marker scan never fetched the probe module")
	}
}

const iaLoadedExpr = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['probe-ia'])`

// The tail observers: record, for the control under test, whether the event arrived already prevented — a listener.
const iaClickObserver = `
  window.__clickPrevented = null;
  document.addEventListener('click', function (e) {
    if (e.target && e.target.closest && e.target.closest('#go')) {
      window.__clickPrevented = e.defaultPrevented;
    }
  });`

const iaKeyObserver = `
  window.__keyPrevented = null;
  document.addEventListener('keydown', function (e) {
    if (e.target && e.target.id === 'in') window.__keyPrevented = e.defaultPrevented;
  });`

// A click on a registered behaviour's control during its module's cold-cache fetch is prevented synchronously,.
func TestBehaviorInteractionClickRetainedAndReplayed(t *testing.T) {
	registerInteractionProbe(t, registry.Interactions(
		registry.Interaction{Event: "click", Selector: "[data-ia-go]"},
	))
	s := startIAServer(t, inlineBehaviorsBlock(t), `
<p data-ia>probe target</p>
<button id="go" type="button" data-ia-go="first">Go</button>`, iaClickObserver)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	iaGoto(t, ctx, s.srv.URL+"/")
	iaWaitRequested(t, s)

	var prevented bool
	chromedptest.MustDof(t, ctx, "chromedp cold-cache click", chromedp.Click(chromedp.ID(`go`)), chromedptest.EvalInto(`window.__clickPrevented`, &prevented))
	if !prevented {
		t.Fatal("the click was not prevented synchronously while the registered module was still fetching")
	}

	s.release()
	if !pollTrue(ctx, iaLoadedExpr) {
		t.Fatal("the registered module never loaded after the gate opened")
	}
	if !pollTrue(ctx, `window.__iaClicks === 1`) {
		t.Fatal("the retained click was not replayed through the module's own handler")
	}
	var clicked string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.__iaClicked`, &clicked)); err != nil || clicked != "go" {
		t.Fatalf("the replay missed the original node: __iaClicked = %q (err %v)", clicked, err)
	}
	// Not doubled: one more real click, exactly one more call.
	chromedptest.MustDof(t, ctx, "chromedp second click", chromedp.Evaluate[chromedp.Void](`document.getElementById('go').click()`))
	if !pollTrue(ctx, `window.__iaClicks === 2`) {
		t.Fatal("a real click after load was replayed or counted twice")
	}
}

// A keydown on a registered behaviour's key is retained the same way, gated by the scope selector: armed while the.
func TestBehaviorInteractionKeydownScopeGatesRetention(t *testing.T) {
	registerInteractionProbe(t, registry.Interactions(
		registry.Interaction{Event: "keydown", Keys: []string{"Enter"}, Scope: "[data-ia-scope]"},
	))
	head := inlineBehaviorsBlock(t)

	t.Run("armed while the scope exists", func(t *testing.T) {
		s, ctx, prevented := iaPressEnter(t, head, `
<p data-ia>probe target</p>
<div data-ia-scope><input id="in" type="text"></div>`, "", "cold-cache keydown")
		if !prevented {
			t.Fatal("the keydown was not prevented while the scope matched and the module was fetching")
		}
		iaReleaseLoads(t, ctx, s)
		if !pollTrue(ctx, `window.__iaKeys && window.__iaKeys.join(',') === 'Enter'`) {
			t.Fatal("the retained keydown was not replayed through the module's own handler")
		}
	})

	t.Run("inert while the scope does not", func(t *testing.T) {
		s, ctx, prevented := iaPressEnter(t, head, `
<p data-ia>probe target</p>
<input id="in" type="text">`, "", "scopeless keydown")
		if prevented {
			t.Fatal("the keydown was prevented although the scope selector matched nothing")
		}
		iaReleaseLoads(t, ctx, s)
		// Nothing was retained, so nothing replays: the module's own
		// keydown handler never fires.
		if pollTrue(ctx, `window.__iaKeys !== undefined`) {
			t.Fatal("a keydown the scope refused was replayed anyway")
		}
	})

	// A declared key held with a modifier is a browser or OS shortcut (Alt+Arrow is history, Ctrl+Arrow a word jump),.
	for _, mod := range []string{"altKey", "ctrlKey", "metaKey", "shiftKey"} {
		t.Run("modified key passes "+mod, func(t *testing.T) {
			s, ctx, prevented := iaPressEnter(t, head, `
<p data-ia>probe target</p>
<div data-ia-scope><input id="in" type="text"></div>`, mod+`: true, `, "modified keydown")
			if prevented {
				t.Fatalf("the bridge prevented Enter with %s held", mod)
			}
			iaReleaseLoads(t, ctx, s)
			if pollTrue(ctx, `window.__iaKeys !== undefined`) {
				t.Fatalf("Enter with %s held was replayed", mod)
			}
		})
	}
}

// iaPressEnter loads body with the probe module held, dispatches Enter on #in with the extra KeyboardEvent init.
func iaPressEnter(t *testing.T, head, body, init, what string) (*iaServer, context.Context, bool) {
	t.Helper()
	s := startIAServer(t, head, body, iaKeyObserver)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	iaGoto(t, ctx, s.srv.URL+"/")
	iaWaitRequested(t, s)

	var prevented bool
	chromedptest.MustDof(t, ctx, "chromedp "+what,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('in').focus(); document.getElementById('in').dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', `+init+`bubbles: true, cancelable: true}))`),
		chromedptest.EvalInto(`window.__keyPrevented`, &prevented),
	)
	return s, ctx, prevented
}

// iaReleaseLoads opens the module gate and waits for the module to load.
func iaReleaseLoads(t *testing.T, ctx context.Context, s *iaServer) {
	t.Helper()
	s.release()
	if !pollTrue(ctx, iaLoadedExpr) {
		t.Fatal("the registered module never loaded after the gate opened")
	}
}

// The bridge costs a behaviour that declares no interactions nothing: during the same held fetch, a click on the.
func TestBehaviorWithoutInteractionsGetsNoBridgeListener(t *testing.T) {
	registerInteractionProbe(t) // markers only, no Interactions
	s := startIAServer(t, inlineBehaviorsBlock(t), `
<p data-ia>probe target</p>
<button id="go" type="button" data-ia-go="first">Go</button>`, iaClickObserver)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	iaGoto(t, ctx, s.srv.URL+"/")
	iaWaitRequested(t, s)

	var prevented bool
	chromedptest.MustDof(t, ctx, "chromedp cold-cache click", chromedp.Click(chromedp.ID(`go`)), chromedptest.EvalInto(`window.__clickPrevented`, &prevented))
	if prevented {
		t.Fatal("the bridge prevented a click for a behaviour that declares no interactions")
	}
	if n := s.hits.Load(); n != 1 {
		t.Fatalf("module fetched %d times during the held window, want the single marker-scan fetch", n)
	}
	s.release()
	if !pollTrue(ctx, iaLoadedExpr) {
		t.Fatal("the registered module never loaded after the gate opened")
	}
	if pollTrue(ctx, `window.__iaClicks !== undefined`) {
		t.Fatal("a click that was never retained reached the module after load")
	}
}

// A malformed interactions field must not take the page down.
func TestBehaviorMalformedInteractionsLeaveKernelStanding(t *testing.T) {
	registerInteractionProbe(t, registry.Interactions(
		registry.Interaction{Event: "click", Selector: "[data-ia-go]"},
	))
	head := `<script>window.__gofastr_behaviors = {"probe-ia": {"s": ["[data-ia]"], "x": "garbage"}};</script>`
	s := startIAServer(t, head, `
<p data-ia>probe target</p>
<p data-cui-reveal="fade-up" id="rev">reveal marker</p>`, "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	iaGoto(t, ctx, s.srv.URL+"/")

	// The kernel booted far enough to run its own module table.
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.reveal)`) {
		t.Fatal("the kernel's own module table stopped loading after a malformed interactions field")
	}
	if n := s.hits.Load(); n != 0 {
		t.Fatalf("the malformed interactions field still loaded the probe module: %d fetches, want 0", n)
	}
}

// A well-shaped entry whose selector the browser refuses is the case the reader's filter cannot catch: the shape is.
func TestBehaviorUnresolvableSelectorLeavesThePageWorking(t *testing.T) {
	registerInteractionProbe(t, registry.Interactions(
		registry.Interaction{Event: "click", Selector: "[data-ia-go]"},
	))
	// Two entries the Go registry would have refused: a click whose selector querySelector throws on, and a keydown with.
	head := `<script>window.__gofastr_behaviors = {"probe-ia": {"s": ["[data-ia]"], "x": [` +
		`{"event": "click", "selector": "!!!"},` +
		`{"event": "keydown", "keys": ["Enter"]}` +
		`]}};</script>`
	s := startIAServer(t, head, `
<p data-ia>probe target</p>
<button id="go" data-ia-go>go</button>
<input id="k">
<p data-cui-reveal="fade-up" id="rev">reveal marker</p>`, "")
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	iaGoto(t, ctx, s.srv.URL+"/")

	// The kernel boots and its own table still works.
	if !pollTrue(ctx, `!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.reveal)`) {
		t.Fatal("the kernel stopped loading its own modules after an unresolvable selector")
	}
	// Record anything the listeners throw, then drive both events.
	chromedptest.MustDof(t, ctx, "install the error sink", chromedp.Evaluate[chromedp.Void](`
		window.__iaErrors = [];
		window.addEventListener('error', (e) => window.__iaErrors.push(String(e.message)));
		window.addEventListener('unhandledrejection', (e) => window.__iaErrors.push(String(e.reason)));
		true;`))
	chromedptest.MustDof(t, ctx, "drive the events", chromedp.Click(chromedp.ID("go")), chromedp.SendKeys(chromedp.ID("k"), "\r"))
	// The bridge's listener is async, so a throw inside it is a rejected promise, and unhandledrejection is reported a.
	var errs []string
	for i := 0; i < 40; i++ {
		chromedptest.MustDof(t, ctx, "read the error sink", chromedp.Sleep(50*time.Millisecond), chromedptest.EvalInto(`window.__iaErrors`, &errs))
		if len(errs) != 0 {
			break
		}
	}
	if len(errs) != 0 {
		t.Fatalf("an unresolvable selector threw in the bridge: %v", errs)
	}
	// And the page is still live: the kernel's own reveal module
	// answers a rescan, which a dead boot pass could not.
	if !pollTrue(ctx, `typeof window.__gofastr.loadModule === 'function'`) {
		t.Fatal("the kernel's loader is gone after an unresolvable selector")
	}
}
