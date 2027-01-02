//gofastr:test-reads core-ui/runtime/colorscheme.js core-ui/runtime/embed-loader.js core-ui/runtime/lazy-loader.js core-ui/runtime/frag/*.js core-ui/runtime/src/*.js

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	cdruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
	srv := startGroupRetentionSrv(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	for _, arm := range []struct {
		name          string
		moduleFailing bool
	}{
		{name: "module unavailable", moduleFailing: true},
		{name: "no toast stack"},
	} {
		t.Run(arm.name, func(t *testing.T) {
			srv := stringMessageServer(t, arm.moduleFailing)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	chromedptest.Parallel(t)
	runActionMount(t, "")
}

// The host emits runtime.js and the action scripts with defer.
func TestActionMount_FiresWhenDeferred(t *testing.T) {
	chromedptest.Parallel(t)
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

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var out string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`document.getElementById('out').textContent === 'mounted:ok'`), chromedptest.Into(&out, chromedp.Text(chromedp.ID(`out`))))
	if out != "mounted:ok" {
		t.Errorf("data-action-mount did not fire on hydration: out=%q", out)
	}
}

// A component inserted after load (an intercepted route's overlay, an island swap, a widget's chrome) carries the.
func TestActionMountFiresForInsertedComponent(t *testing.T) {
	chromedptest.Parallel(t)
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

func TestActionMountRefiresPersistentNodesOnNavigate(t *testing.T) {
	chromedptest.Parallel(t)
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/widget/hdr.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, `window.__hdrFires = 0; window.__gofastr.register("hdr", { go: () => { window.__hdrFires++; } });`)
	})
	mux.HandleFunc("/__gofastr/widget/page.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, `window.__pageFires = 0; window.__gofastr.register("page", { go: () => { window.__pageFires++; } });`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><script>window.__gofastr_actions={"hdr":"1","page":"1"};</script></head><body>
  <header data-component="hdr"><i data-action-mount="go"></i></header>
  <main id="m"><div data-component="page"><i data-action-mount="go"></i></div></main>
  <script src="/__gofastr/runtime.js"></script><script src="/__gofastr/widget/hdr.js?v=1"></script><script src="/__gofastr/widget/page.js?v=1"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())

	var counts []int
	chromedptest.MustDof(t, ctx, "boot",
		chromedp.Navigate(srv.URL+"/"),
		chromedp.Poll[chromedp.Void](`window.__hdrFires === 1 && window.__pageFires === 1 && !!window.__gofastr.loadedModules.actionloader`),
		chromedptest.EvalInto(`[window.__hdrFires, window.__pageFires]`, &counts),
	)
	steps := []struct {
		name, js string
		want     []int
	}{
		{"scoped-1", `const m = document.getElementById('m'); m.innerHTML = '<div data-component="page"><i data-action-mount="go"></i></div>'; window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { root: m } })); 0`, []int{2, 2}},
		{"scoped-2", `const m = document.getElementById('m'); m.innerHTML = '<div data-component="page"><i data-action-mount="go"></i></div>'; window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { root: m } })); 0`, []int{3, 3}},
		{"rootless", `window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: {} })); 0`, []int{4, 4}},
	}
	for _, st := range steps {
		chromedptest.MustDof(t, ctx, st.name,
			chromedp.Evaluate[chromedp.Void](`(() => { `+st.js+` })()`),
			chromedp.Sleep(150*time.Millisecond),
			chromedptest.EvalInto(`[window.__hdrFires, window.__pageFires]`, &counts),
		)
		if !slices.Equal(counts, st.want) {
			t.Fatalf("%s: [hdrFires, pageFires] = %v, want %v", st.name, counts, st.want)
		}
	}
}

func TestHydrateMutationOrderDetachBeforeScan(t *testing.T) {
	chromedptest.Parallel(t)
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head></head><body>
  <div id="old">old</div><div id="slot" data-cui-signal="box" data-cui-signal-mode="html"></div><div id="host"></div>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())

	var order []string
	chromedptest.MustDof(t, ctx, "detach-before-scan",
		chromedp.Navigate(srv.URL+"/"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?._detach`),
		chromedp.Evaluate[chromedp.Void](`(() => {
  const G = window.__gofastr;
  window.__order = [];
  let once = false;
  G._detach.add(() => {
    if (once) return;
    once = true;
    window.__order.push('detach:' + (document.getElementById('old') ? 'present' : 'gone'));
    document.getElementById('ephemeral')?.remove();
  });
  G.loadedModules.orderprobe = true;
  (G._moduleScanners ||= {}).orderprobe = (r) => { if (r && r.id) window.__order.push('scan:' + r.id); };
  document.getElementById('old').remove();
  document.getElementById('host').innerHTML = '<div id="ephemeral">x</div>';
  G.setSignal('box', '<div id="inserted">hi</div>');
})()`),
		chromedp.Poll[chromedp.Void](`window.__order.length >= 2`, chromedp.WithPollingTimeout(3*time.Second)),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`window.__order`, &order),
	)
	if want := []string{"detach:gone", "scan:inserted"}; !slices.Equal(order, want) {
		t.Fatalf("mutation order = %v, want %v", order, want)
	}
	chromedptest.MustDof(t, ctx, "ancestor-dedup",
		chromedp.Evaluate[chromedp.Void](`(() => {
  window.__order = [];
  const o = document.createElement('div'); o.id = 'outer';
  const i = document.createElement('div'); i.id = 'inner';
  o.appendChild(i);
  document.getElementById('host').appendChild(o);
  const i2 = document.createElement('div'); i2.id = 'inner2';
  o.appendChild(i2);
})()`),
		chromedp.Poll[chromedp.Void](`window.__order.length >= 1`, chromedp.WithPollingTimeout(3*time.Second)),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`window.__order`, &order),
	)
	if want := []string{"scan:outer"}; !slices.Equal(order, want) {
		t.Fatalf("ancestor-dedup order = %v, want %v", order, want)
	}
}

func TestNavigateScansDocumentWideBeforeMounts(t *testing.T) {
	chromedptest.Parallel(t)
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head></head><body>
  <aside id="outlet"></aside>
  <form id="f" data-cui-disable-when-invalid>
    <main id="m"><input id="req" required></main>
    <button id="sub" type="submit">Go</button>
  </form>
  <script src="/__gofastr/runtime.js"></script>
  <script>
    const G = window.__gofastr;
    G._reducers = { answer: () => 42 };
    G.register('reader', { read: () => { window.__mountRead = G.getSignal('ans'); } });
    G.loadedModules.docprobe = true;
    (G._moduleScanners ||= {}).docprobe = (r) => { if (r === document) window.__scanSawDoc = true; };
  </script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())

	var res struct {
		Role       string `json:"role"`
		Atomic     string `json:"atomic"`
		ScanIsDoc  bool   `json:"scanIsDoc"`
		SubEnabled bool   `json:"subEnabled"`
		MountRead  int    `json:"mountRead"`
	}
	chromedptest.MustDof(t, ctx, "nav-doc-wide",
		chromedp.Navigate(srv.URL+"/"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.widgethelpers && document.getElementById('sub').disabled === true`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('computed')`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.computed`),
		chromedp.Evaluate[chromedp.Void](`(() => {
  window.__scanSawDoc = false;
  window.__mountRead = -1;
  document.getElementById('outlet').innerHTML = '<span id="outsig" data-cui-signal="o">hi</span>';
  const m = document.getElementById('m');
  m.innerHTML = '<div data-component="reader"><span data-cui-computed="answer" data-cui-signal="ans"></span><i data-action-mount="read"></i></div>';
  window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { root: m } }));
})()`),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`({
  role: document.getElementById('outsig').getAttribute('role') || '',
  atomic: document.getElementById('outsig').getAttribute('aria-atomic') || '',
  scanIsDoc: !!window.__scanSawDoc,
  subEnabled: !document.getElementById('sub').disabled,
  mountRead: Number(window.__mountRead),
})`, &res),
	)
	if res.Role != "status" || res.Atomic != "true" || !res.ScanIsDoc || !res.SubEnabled || res.MountRead != 42 {
		t.Fatalf("post-nav doc-wide contract mismatch: %+v", res)
	}
}

func TestHydrateInvalidSelectorFlashAndWarmEnv(t *testing.T) {
	chromedptest.Parallel(t)
	var envHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime/envelope.js", func(w http.ResponseWriter, _ *http.Request) {
		envHits.Add(1)
		writeJS(w, `(window.__gofastr.loadedModules ||= {}).envelope = true;`)
	})
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head>
  <style>@keyframes p{from{opacity:.5}to{opacity:1}}.cui-flash{animation:p 1s linear}</style>
  <script type="application/json" id="gofastr-routes">[{"path":"/next"}]</script>
  <script type="application/json" id="gofastr-behaviors">{"bad":{"s":[":::invalid"]}}</script>
</head><body>
  <span id="comp" data-cui-computed="double" data-cui-signal="dbl"></span>
  <span id="f0" data-cui-signal="tick" data-cui-flash-on-update></span>
  <span id="f1" data-cui-signal="tick" data-cui-flash-on-update></span>
  <a id="lnk" href="/next">next</a>
  <script src="/__gofastr/runtime.js"></script>
  <script>window.__gofastr._reducers = { double: () => 42 };</script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())

	var flash struct {
		SyncOn    bool `json:"syncOn"`
		Restarted bool `json:"restarted"`
	}
	chromedptest.MustDof(t, ctx, "invalid-sel-and-flash",
		chromedp.Navigate(srv.URL+"/"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.computed && document.getElementById('comp').textContent === '42'`),
		chromedptest.EvalInto(`(() => {
  const G = window.__gofastr, f0 = document.getElementById('f0'), f1 = document.getElementById('f1');
  G.setSignal('tick', '1');
  const syncOn = f1.classList.contains('cui-flash');
  const a1 = f1.getAnimations()[0];
  const orig = G._renderSignal;
  G._renderSignal = function(n, s, v) {
    const r = orig.call(this, n, s, v);
    if (n === f1 && v === '2') f0.remove();
    return r;
  };
  G.setSignal('tick', '2');
  const a2 = f1.getAnimations()[0];
  return { syncOn, restarted: f1.classList.contains('cui-flash') && !f0.isConnected && !!a1 && !!a2 && a1 !== a2 };
})()`, &flash),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('lnk').dispatchEvent(new PointerEvent('pointerover', { bubbles: true }))`),
		chromedp.Sleep(150*time.Millisecond),
	)
	if !flash.SyncOn || !flash.Restarted {
		t.Fatalf("flash contract failed: %+v", flash)
	}
	if n := envHits.Load(); n != 0 {
		t.Fatalf("envelope fetched %d times before outlet existed, want 0", n)
	}
	chromedptest.MustDof(t, ctx, "warm-env-after-dynamic-outlet",
		chromedp.Evaluate[chromedp.Void](`(() => {
  const d = document.createElement('div'); d.setAttribute('data-cui-outlet', 'main'); document.body.appendChild(d);
  document.getElementById('lnk').dispatchEvent(new PointerEvent('pointerover', { bubbles: true }));
})()`),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.envelope`, chromedp.WithPollingTimeout(3*time.Second)),
	)
	if n := envHits.Load(); n != 1 {
		t.Fatalf("envelope fetched %d times after dynamic outlet, want 1", n)
	}
}

// A component inserted after load (an overlay, an island swap) whose compiled action script this page has not loaded.
func TestActionLoaderLoadsInsertedComponentScript(t *testing.T) {
	chromedptest.Parallel(t)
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
	chromedptest.Parallel(t)
	testActionScriptRetry(t, false)
}

func TestSSRActionScriptRetries(t *testing.T) {
	chromedptest.Parallel(t)
	testActionScriptRetry(t, true)
}

func testActionScriptRetry(t *testing.T, ssr bool) {
	t.Helper()
	var hits atomic.Int32
	srv := actionRetryServer(t, ssr, &hits)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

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
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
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

const (
	navLanded        = `location.pathname === '/settings' && !!(window.__gofastr && window.__gofastr._navigated)`
	activelinkLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.activelink)`
)

func ariaCurrent(id string) string {
	return fmt.Sprintf(`document.getElementById(%q).getAttribute('aria-current') || ''`, id)
}

func activelinkSite(t *testing.T, body string) string {
	t.Helper()
	return newRuntimeSite(t, pageRoute("/", body))
}

func assertActiveLinkMarks(t *testing.T, body string, ids []string, paths []string, want map[string]string) {
	t.Helper()
	tab := openTab(t, activelinkSite(t, body)+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	tab.waitJS(`window.__gofastr && window.__gofastr._updateActiveLink`)
	idsJS, _ := json.Marshal(ids)
	pathsJS, _ := json.Marshal(paths)
	var got map[string]string
	tab.evalJSON(`(() => {
		const u = window.__gofastr._updateActiveLink, out = {};
		for (const p of `+string(pathsJS)+`) {
			u(p, true);
			out[p] = `+string(idsJS)+`.map((id) => document.getElementById(id).getAttribute('aria-current') || '-').join(' ');
		}
		return out;
	})()`, &got)
	for p, w := range want {
		if got[p] != w {
			t.Errorf("at %s: %v marks = %q, want %q", p, ids, got[p], w)
		}
	}
}

func mountHeldActiveLink(mux *http.ServeMux, hold <-chan struct{}) {
	mux.HandleFunc("/__gofastr/runtime/activelink.js", func(w http.ResponseWriter, r *http.Request) {
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		src, _ := Module("activelink")
		writeJS(w, src)
	})
}

func activelinkSweepURL(t *testing.T, hold <-chan struct{}) string {
	t.Helper()
	return newRuntimeServer(t, func(mux *http.ServeMux) {
		mountHeldActiveLink(mux, hold)
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", r.URL.Path)
				body := r.URL.Path
				if r.URL.Path == "/settings" {
					body += `<nav aria-label="Settings"><a id="fresh" href="/settings/profile" data-cui-activelink aria-current="page">Profile</a></nav>`
				}
				writeHTML(w, body)
				return
			}
			orders, settings := "", ""
			if r.URL.Path == "/orders" {
				orders = ` aria-current="page"`
			} else if r.URL.Path == "/settings" {
				settings = ` aria-current="page"`
			}
			writeHTML(w, htmlDoc("<title>"+r.URL.Path+"</title>", fmt.Sprintf(`
  <nav aria-label="Sidebar">
    <a id="orders" href="/orders"%s data-cui-activelink>Orders</a>
    <a id="settings" href="/settings"%s data-cui-activelink>Settings</a>
  </nav>
  <main id="main"><a id="go-settings" href="/settings">Go to settings</a> %s</main>
  <script>window.__gofastr_routes = [{path: "/orders"}, {path: "/settings"}];</script>`, orders, settings, r.URL.Path)))
		})
	})
}

func activelinkSkipURL(t *testing.T) string {
	t.Helper()
	page := htmlDoc(`<title>activelink</title><script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/other"}]</script>`, `
  <nav aria-label="Primary">
    <a id="home" href="/">Home</a>
    <a id="other" href="/other">Other</a>
    <a id="pinned" href="/somewhere" data-cui-activelink-skip aria-current="location" class="active">Pinned</a>
    <a id="bare" href="/elsewhere" data-cui-activelink-skip>Bare</a>
  </nav>
  <div data-hui-rail data-hui-rail-observe="main">
    <nav aria-label="On this page">
      <a id="rail1" href="#s1" aria-current="true" class="is-active">Section one</a>
      <a id="rail2" href="#s2">Section two</a>
    </nav>
  </div>
  <nav aria-label="pagination">
    <a id="page1" href="?page=1" aria-current="page">1</a>
    <a id="page2" href="?page=2">2</a>
  </nav>
  <main>home screen <span id="ready">ready</span></main>`)
	return newRuntimeSite(t, route("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "other")
			writeHTML(w, `<p>other screen</p>`)
			return
		}
		writeHTML(w, page)
	}))
}

func TestActiveLinkClearsHandedOverMarks(t *testing.T) {
	chromedptest.Parallel(t)
	url := activelinkSite(t, `
  <nav aria-label="Primary">
    <a id="home" href="/" data-cui-match-prefix="/">Home</a>
    <a id="other" href="/other" aria-current="page" data-cui-match-prefix="/other">Other</a>
    <a id="owned" href="/owned" aria-current="page">Owned</a>
    <a id="leaf" href="/leaf" aria-current="page" data-cui-activelink>Leaf</a>
  </nav><main id="main">ready</main>`)
	tab := openTab(t, url+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	time.Sleep(600 * time.Millisecond)

	var marks map[string]string
	tab.evalJSON(`(() => {
		const g = (id) => document.getElementById(id).getAttribute('aria-current') || '';
		return { home: g('home'), other: g('other'), owned: g('owned'), leaf: g('leaf') };
	})()`, &marks)
	if marks["home"] != "page" {
		t.Errorf("the current link's mark = %q, want page", marks["home"])
	}
	if marks["other"] != "" {
		t.Errorf("the handed-over STALE mark survived on /other (aria-current=%q)", marks["other"])
	}
	if marks["owned"] != "page" {
		t.Errorf("the host-owned mark was stripped (aria-current=%q)", marks["owned"])
	}
	if marks["leaf"] != "page" {
		t.Errorf("the load-time sweep cleared a data-cui-activelink leaf with no navigation (aria-current=%q)", marks["leaf"])
	}
}

func TestActiveLinkTrimsHrefEnds(t *testing.T) {
	chromedptest.Parallel(t)
	assertActiveLinkMarks(t,
		`<nav><a id="sec" href=" #sec" data-cui-activelink>s</a><a id="orders" href=" /orders" data-cui-activelink>o</a></nav><main id="main">ready</main>`,
		[]string{"sec", "orders"}, []string{"/", "/orders"},
		map[string]string{"/": "- -", "/orders": "- page"})
}

func TestActiveLinkTrimsAsTheURLParser(t *testing.T) {
	chromedptest.Parallel(t)
	assertActiveLinkMarks(t,
		`<nav><a id="ctl" href="`+"\x1f"+`#sec" data-cui-activelink>c</a><a id="nbsp" href="`+"\u00a0"+`#sec" data-cui-activelink>n</a></nav><main id="main">ready</main>`,
		[]string{"ctl", "nbsp"}, []string{"/", "/orders", "/%C2%A0"},
		map[string]string{"/": "- -", "/orders": "- -", "/%C2%A0": "- page"})
}

func TestActiveLinkOptInOutsideNav(t *testing.T) {
	chromedptest.Parallel(t)
	url := newRuntimeSite(t, route("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, htmlPage(`<header>
			<a id="issues" href="/issues" data-cui-match-prefix="">Issues</a>
			<a id="board" href="/board" data-cui-activelink>Board</a>
			<a id="plain" href="/issues/42">Plain</a>
		</header><main>`+r.URL.Path+`</main>`))
	}))
	tab := openTab(t, url+"/issues/42")
	tab.waitVisible("#issues")
	tab.waitJS(`document.getElementById('issues').getAttribute('aria-current') === 'page'`)
	if got := tab.evalStr(ariaCurrent("plain")); got == "page" {
		t.Errorf("plain link outside nav must stay untouched, got aria-current=%q", got)
	}
	tab.navigate(url + "/board")
	tab.waitVisible("#board")
	tab.waitJS(`document.getElementById('board').getAttribute('aria-current') === 'page'`)
}

func TestActiveLinkIgnoresScreenQuery(t *testing.T) {
	chromedptest.Parallel(t)
	assertActiveLinkMarks(t,
		`<nav><a id="ask" href="/ask" data-cui-activelink>ask</a><a id="all" href="/orders">all</a><a id="open" href="/orders?status=open" data-cui-activelink>open</a></nav><main id="main">ready</main>`,
		[]string{"ask", "all", "open"},
		[]string{"/ask?page=2", "/orders", "/orders?status=closed", "/orders?status=open", "/orders?status=open&page=2"},
		map[string]string{
			"/ask?page=2":                "page - -",
			"/orders":                    "- page -",
			"/orders?status=closed":      "- - -",
			"/orders?status=open":        "- - page",
			"/orders?status=open&page=2": "- - -",
		})
}

func TestActiveLinkIgnoresTrailingSlash(t *testing.T) {
	chromedptest.Parallel(t)
	assertActiveLinkMarks(t,
		`<nav><a id="root" href="/">home</a><a id="about" href="/about/">about</a><a id="docs" href="/docs">docs</a></nav>`+
			`<nav><a id="all" href="/orders/">all</a><a id="open" href="/orders/?status=open">open</a></nav><main id="main">ready</main>`,
		[]string{"root", "about", "docs", "all", "open"},
		[]string{"/about", "/about/", "/docs/", "/", "/about/team", "/orders", "/orders?status=open", "/orders/?status=open"},
		map[string]string{
			"/about":               "- page - - -",
			"/about/":              "- page - - -",
			"/docs/":               "- - page - -",
			"/":                    "page - - - -",
			"/about/team":          "- - - - -",
			"/orders":              "- - - page -",
			"/orders?status=open":  "- - - - page",
			"/orders/?status=open": "- - - - page",
		})
}

func TestActiveLinkClearsAllTabOnPagedView(t *testing.T) {
	chromedptest.Parallel(t)
	url := activelinkSite(t, `<main id="main"><nav aria-label="Orders">
		<a id="all" href="/orders" data-cui-activelink aria-current="page" class="is-active">all</a>
		<a id="open" href="/orders?status=open" data-cui-activelink>open</a>
	</nav></main>`)
	tab := openTab(t, url+"/orders?page=2", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	tab.waitJS(activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second))
	if atLoad := tab.evalStr(`document.getElementById('all').getAttribute('aria-current') || '-'`); atLoad != "-" {
		t.Errorf("load sweep on /orders?page=2 left All marked %q, want none", atLoad)
	}
	afterSwap := tab.evalStr(`(() => {
		const all = document.getElementById('all');
		all.setAttribute('aria-current', 'page');
		window.__gofastr._updateActiveLink('/orders?page=2', true, null, document.getElementById('main'));
		return all.getAttribute('aria-current') || '-';
	})()`)
	if afterSwap != "-" {
		t.Errorf("navigation fresh markup kept All marked %q on /orders?page=2, want none", afterSwap)
	}
}

func TestActiveLinkIgnoresFragment(t *testing.T) {
	chromedptest.Parallel(t)
	assertActiveLinkMarks(t,
		`<nav><a id="all" href="/orders#list">all</a><a id="open" href="/orders?status=open#details">open</a></nav><main id="main">ready</main>`,
		[]string{"all", "open"}, []string{"/orders", "/orders?status=open", "/orders?page=2"},
		map[string]string{"/orders": "page -", "/orders?status=open": "- page", "/orders?page=2": "- -"})
}

func TestActiveLinkFragmentQuestionIsNoQuery(t *testing.T) {
	chromedptest.Parallel(t)
	assertActiveLinkMarks(t,
		`<nav><a id="details" href="/orders#details?spec">details</a><a id="ask" href="/ask">ask</a></nav><main id="main">ready</main>`,
		[]string{"details", "ask"}, []string{"/orders?page=2", "/orders", "/ask"},
		map[string]string{"/orders?page=2": "page -", "/orders": "page -", "/ask": "- page"})
}

func TestActiveLinkResolvesHrefsLikeTheBrowser(t *testing.T) {
	chromedptest.Parallel(t)
	assertActiveLinkMarks(t,
		`<nav><a id="open" href="?status=open">open</a><a id="all" href="/orders">all</a><a id="cafe" href="/search?q=café">café</a><a id="here" href="/docs/../here">here</a></nav><main id="main">ready</main>`,
		[]string{"open", "all", "cafe", "here"}, []string{"/orders?status=open", "/orders", "/search?q=caf%C3%A9", "/here"},
		map[string]string{
			"/orders?status=open": "page - - -",
			"/orders":             "- page - -",
			"/search?q=caf%C3%A9": "- - page -",
			"/here":               "- - - page",
		})
}

func TestActiveLinkKeysTheParsedURL(t *testing.T) {
	chromedptest.Parallel(t)
	assertActiveLinkMarks(t,
		`<nav><a id="dbl" href="/orders//">orders</a></nav><nav><a id="open" href="/orders?status=open">open</a><a id="spaced" href="/orders?status=open #x">spaced</a></nav><main id="main">ready</main>`,
		[]string{"dbl", "open", "spaced"}, []string{"/orders?page=2", "/orders?status=open", "/orders?status=open%20"},
		map[string]string{"/orders?page=2": "- - -", "/orders?status=open": "- page -", "/orders?status=open%20": "- - page"})
}

func activelinkRollbackURL(t *testing.T, hold <-chan struct{}, outlet, script string) string {
	t.Helper()
	return newRuntimeServer(t, func(mux *http.ServeMux) {
		mountHeldActiveLink(mux, hold)
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			orders, settings := ` aria-current="page"`, ""
			if r.URL.Path == "/settings" {
				orders, settings = "", ` aria-current="page"`
			}
			head := `<title>rollback</title>
<script type="application/json" id="gofastr-routes">[{"path":"/orders","layouts":["l:site"]},{"path":"/settings","layouts":["l:site"]}]</script>
<script>window.__gofastr_transport=(i,n)=>{const u=String((i&&i.url)||i);return u.endsWith('/settings')?new Promise((_,j)=>{window.__failNav=()=>j(new TypeError('offline'));}):fetch(i,n);};</script>`
			body := fmt.Sprintf(`<div data-cui-layout="site" data-cui-layout-key="l:site">%s
<nav aria-label="Sections" data-cui-comp="cui-section-menu">
  <a id="orders" href="/orders"%s data-cui-activelink>Orders</a>
  <a id="settings" href="/settings"%s data-cui-activelink>Settings</a>
</nav><main role="main" tabindex="-1" data-cui-layout-slot="l:site"><a id="to-settings" href="/settings">to settings</a></main></div>%s`, outlet, orders, settings, script)
			writeHTML(w, htmlDoc(head, body))
		})
	})
}

func TestFailedNavigationKeepsTheShownPageCurrent(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct {
		name, outlet, script, pending string
		wantEnvelope                  bool
	}{
		{"plain navigator", "", "", `!!window.__failNav && location.pathname === '/settings'`, false},
		{"envelope navigator", `<div data-cui-outlet="l:site#side" id="side">SIDE</div>`, `<script src="/__gofastr/runtime/envelope.js"></script>`, `!!window.__failNav && location.pathname === '/settings'`, true},
		{"cold envelope navigator", `<div data-cui-outlet="l:site#side" id="side">SIDE</div>`, "", `location.pathname === '/settings'`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hold := make(chan struct{})
			url := activelinkRollbackURL(t, hold, tc.outlet, tc.script)
			tab := openTab(t, url+"/orders", chromedptest.Timeout(60*time.Second))
			tab.waitVisible("#to-settings")
			tab.waitJS(`document.readyState === 'complete'`, chromedp.WithPollingTimeout(10*time.Second))
			tab.eval(`window.__soft = 1`)
			tab.click("#to-settings")
			tab.waitJS(tc.pending, chromedp.WithPollingTimeout(10*time.Second))
			if tab.evalBool(activelinkLoaded) {
				t.Fatal("fixture: activelink loaded before held response was released")
			}
			close(hold)
			tab.waitJS(activelinkLoaded+` && !!window.__failNav`, chromedp.WithPollingTimeout(10*time.Second))
			time.Sleep(100 * time.Millisecond)
			tab.eval(`window.__failNav()`)
			tab.waitJS(`location.pathname === '/orders' && !document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(10*time.Second))
			time.Sleep(200 * time.Millisecond)
			if !tab.evalBool(`window.__soft === 1`) || tab.evalBool(`!!window.__gofastr._navHooks.envelope`) != tc.wantEnvelope || tab.evalStr(`location.pathname`) != "/orders" {
				t.Fatalf("fixture mismatch after rollback")
			}
			if o, s := tab.evalStr(ariaCurrent("orders")), tab.evalStr(ariaCurrent("settings")); o != "page" || s != "" {
				t.Errorf("after rollback Orders=%q Settings=%q; want page / empty", o, s)
			}
		})
	}
}

func TestSidebarActiveLinkContracts(t *testing.T) {
	chromedptest.Parallel(t)
	cases := []struct{ name, path, markup, check string }{
		{"nested groups", "/docs/start", `<nav><details id="outer"><summary>Outer</summary><details id="inner"><summary>Inner</summary><a href="/docs/start" data-cui-activelink>Start</a></details></details></nav>`, `document.getElementById('outer').open && document.getElementById('inner').open`},
		{"button groups", "/docs/start", `<nav><ul><li><button id="toggle" data-hui-sidebar-group-toggle aria-controls="children" aria-expanded="false">Group</button><ul id="children" hidden><li><a href="/docs/start" data-cui-activelink>Start</a></li></ul></li></ul></nav>`, `!document.getElementById('children').hidden && document.getElementById('toggle').getAttribute('aria-expanded') === 'true'`},
		{"Unicode path", "/gu%C3%ADa", `<nav><a id="current" href="/guía" data-cui-activelink>Guía</a></nav>`, `document.getElementById('current').getAttribute('aria-current') === 'page'`},
		{"encoded separator remains distinct", "/docs/a%2Fb", `<nav><a id="different" href="/docs/a/b" data-cui-activelink>Different route</a></nav>`, `!document.getElementById('different').hasAttribute('aria-current')`},
		{"external link remains distinct", "/docs/start", `<nav><a id="external" href="https://external.invalid/docs/start" data-cui-activelink>External</a></nav>`, `!document.getElementById('external').hasAttribute('aria-current')`},
		{"stale drawer selection", "/blog/archive", `<nav><a id="stale" href="/blog" data-cui-activelink aria-current="page">All posts</a><a id="current" href="/blog/archive" data-cui-activelink>Archive</a></nav>`, `!document.getElementById('stale').hasAttribute('aria-current') && document.getElementById('current').getAttribute('aria-current') === 'page'`},
		{"outer menu stays closed", "/docs/start", `<details id="menu"><summary>Menu</summary><nav><a href="/docs/start" data-cui-activelink>Start</a></nav></details>`, `!document.getElementById('menu').open`},
		{"scroll spy retains ownership", "/", `<nav data-hui-toc><a id="fragment" href="#title" aria-current="true">Title</a></nav>`, `document.getElementById('fragment').getAttribute('aria-current') === 'true'`},
	}
	url := activelinkSweepURL(t, nil)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tab := openTab(t, url+tc.path, chromedptest.Timeout(30*time.Second))
			tab.waitJS(activelinkLoaded)
			markup, _ := json.Marshal(tc.markup)
			if !tab.evalBool(`(() => { const root = document.createElement('div'); root.innerHTML = ` + string(markup) + `; document.body.appendChild(root); document.dispatchEvent(new CustomEvent('fui:widget-open', {detail: {name: 'sidebar', root}})); return ` + tc.check + `; })()`) {
				t.Fatalf("sidebar contract failed: %s", tc.name)
			}
		})
	}
}

func TestActiveLinkKeepsUnmanagedAriaCurrent(t *testing.T) {
	chromedptest.Parallel(t)
	tab := openTab(t, activelinkSkipURL(t)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	time.Sleep(700 * time.Millisecond)
	if cur := tab.evalStr(ariaCurrent("page1")); cur != "page" {
		t.Fatalf("host-rendered pagination aria-current = %q, want page", cur)
	}
}

func TestActiveLinkSkipKeepsAuthorState(t *testing.T) {
	chromedptest.Parallel(t)
	tab := openTab(t, activelinkSkipURL(t)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	time.Sleep(500 * time.Millisecond)
	tab.click("#other")
	time.Sleep(700 * time.Millisecond)
	var got map[string]any
	tab.evalJSON(`({
		path: location.pathname,
		pinned: document.getElementById('pinned').getAttribute('aria-current'),
		pinnedActive: document.getElementById('pinned').classList.contains('active'),
		bare: document.getElementById('bare').getAttribute('aria-current'),
		bareActive: document.getElementById('bare').classList.contains('active'),
		rail1: document.getElementById('rail1').getAttribute('aria-current'),
		rail1Active: document.getElementById('rail1').classList.contains('is-active'),
		rail1Swept: document.getElementById('rail1').classList.contains('active'),
		other: document.getElementById('other').getAttribute('aria-current'),
		otherActive: document.getElementById('other').classList.contains('active'),
		home: document.getElementById('home').getAttribute('aria-current'),
		homeActive: document.getElementById('home').classList.contains('active'),
	})`, &got)
	if got["path"] != "/other" {
		t.Fatalf("SPA navigation did not reach /other, at %v", got["path"])
	}
	assertActiveLinkSkipState(t, got)
}

func assertActiveLinkSkipState(t *testing.T, got map[string]any) {
	t.Helper()
	if got["pinned"] != "location" || got["pinnedActive"] != true {
		t.Errorf("skip link lost author state: aria-current=%v active=%v", got["pinned"], got["pinnedActive"])
	}
	if got["bare"] != nil || got["bareActive"] != false {
		t.Errorf("activelink stamped bare skip link: %v / active=%v", got["bare"], got["bareActive"])
	}
	if got["rail1"] != "true" || got["rail1Active"] != true || got["rail1Swept"] != false {
		t.Errorf("rail link corrupted: aria-current=%v is-active=%v active=%v", got["rail1"], got["rail1Active"], got["rail1Swept"])
	}
	if got["other"] != "page" || got["otherActive"] != true {
		t.Errorf("exact-match link not marked: %v / active=%v", got["other"], got["otherActive"])
	}
	if got["home"] != nil || got["homeActive"] != false {
		t.Errorf("previous link kept mark: %v / active=%v", got["home"], got["homeActive"])
	}
}

func TestActiveLeafKeepsMarkOnQueryLoad(t *testing.T) {
	chromedptest.Parallel(t)
	tab := openTab(t, activelinkSweepURL(t, nil)+"/orders?page=2", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	tab.waitJS(activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second))
	if o := tab.evalStr(ariaCurrent("orders")); o != "page" {
		t.Fatalf("server mark on /orders cleared at load with no nav (aria-current=%q)", o)
	}
	tab.eval(`window.__softNav = 1`)
	tab.click("#go-settings")
	tab.waitJS(navLanded, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(300 * time.Millisecond)
	if p := tab.evalStr(`window.__softNav === 1 ? location.pathname : 'full load'`); p != "/settings" {
		t.Fatalf("click did not soft-navigate to /settings (got %q)", p)
	}
	if o := tab.evalStr(ariaCurrent("orders")); o != "" {
		t.Errorf("stale mark on /orders survived nav (aria-current=%q)", o)
	}
	if s := tab.evalStr(ariaCurrent("settings")); s != "page" {
		t.Errorf("/settings not marked after nav (aria-current=%q)", s)
	}
}

func TestLeafMarkClearedIfNavBeforeLoad(t *testing.T) {
	chromedptest.Parallel(t)
	hold := make(chan struct{})
	tab := openTab(t, activelinkSweepURL(t, hold)+"/orders", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	tab.waitJS(`document.readyState === 'complete'`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__softNav = 1`)
	tab.click("#go-settings")
	tab.waitJS(navLanded, chromedp.WithPollingTimeout(10*time.Second))
	if !tab.evalBool(`window.__softNav === 1`) || tab.evalBool(activelinkLoaded) || tab.evalStr(ariaCurrent("orders")) != "page" {
		t.Fatal("fixture did not isolate late activelink sweep")
	}
	close(hold)
	tab.waitJS(activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second))
	if o, s := tab.evalStr(ariaCurrent("orders")), tab.evalStr(ariaCurrent("settings")); o != "" || s != "page" {
		t.Errorf("after late load orders=%q settings=%q; want empty / page", o, s)
	}
	if f := tab.evalStr(ariaCurrent("fresh")); f != "page" {
		t.Errorf("server mark in swapped nav cleared by late load (%q)", f)
	}
	if tab.evalBool(`window.__gofastr._navRoot != null`) {
		t.Error("module left _navRoot on namespace after taking it")
	}
}

func TestTabStripKeepsOneCurrentTab(t *testing.T) {
	chromedptest.Parallel(t)
	const strip = `<nav aria-label="Tabs"><a id="all" href="/orders" data-cui-activelink aria-current="page">All</a><a id="open" href="/orders?status=open" data-cui-activelink>Open</a></nav>`
	url := newRuntimeSite(t, route("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", r.URL.Path)
			writeHTML(w, `<span id="landed">`+r.URL.String()+`</span>`+strip)
			return
		}
		writeHTML(w, htmlDoc("<title>orders</title>", `<main id="main"><a id="go-open" href="/orders?status=open">Open orders</a>`+strip+`</main><script>window.__gofastr_routes=[{path:"/orders"},{path:"/home"}];</script>`))
	}))
	tab := openTab(t, url+"/orders?status=open", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	tab.waitJS(activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second))
	if a, o := tab.evalStr(ariaCurrent("all")), tab.evalStr(ariaCurrent("open")); a != "" || o != "page" {
		t.Errorf("at load: All=%q Open=%q; want only Open", a, o)
	}
	tab.navigate(url + "/home")
	tab.waitVisible("#main")
	tab.waitJS(activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__softNav = 1`)
	tab.click("#go-open")
	tab.waitJS(`!!document.getElementById('landed')`, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(200 * time.Millisecond)
	if !tab.evalBool(`window.__softNav === 1`) {
		t.Fatal("click was full document load, not client navigation")
	}
	var marked []string
	tab.evalJSON(`[...document.querySelectorAll('[aria-current="page"]')].map((a) => a.id)`, &marked)
	if len(marked) != 1 || marked[0] != "open" {
		t.Errorf("after nav to /orders?status=open current tabs = %v, want [open]", marked)
	}
}

func TestWidgetOpenMarksCurrentLink(t *testing.T) {
	chromedptest.Parallel(t)
	tab := openTab(t, activelinkSweepURL(t, nil)+"/settings/profile", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	tab.waitJS(activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`(() => {
		const root = document.createElement('div');
		root.setAttribute('data-cui-widget', 'ui-sidebar-drawer');
		root.innerHTML = '<nav aria-label="Primary"><a id="d-orders" href="/orders" data-cui-activelink>Orders</a><a id="d-sub" href="/settings" data-cui-activelink data-cui-match-prefix="/settings">Settings</a></nav>';
		document.body.appendChild(root);
		document.dispatchEvent(new CustomEvent('fui:widget-open', {detail: {name: 'ui-sidebar-drawer', root, hydrated: false, reinserted: false}}));
	})()`)
	if s := tab.evalStr(ariaCurrent("d-sub")); s != "page" {
		t.Errorf("drawer current section aria-current=%q, want page", s)
	}
	if o := tab.evalStr(ariaCurrent("d-orders")); o != "" {
		t.Errorf("drawer other page aria-current=%q, want none", o)
	}
}

const probeJS = "(() => {\n  // a registered behaviour\n  window.__probe = 1;\n})();\n"

// A registered behaviour is a module from the host down: listed,
// served, hashed, and preloaded like an embedded one.
func TestRegisteredBehaviorIsAModule(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("probe-beh", probeJS, registry.Markers("[data-probe]", `[data-probe-kind="x"]`))

	names := ModuleNames()
	found := false
	for _, n := range names {
		if n == "probe-beh" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ModuleNames() lacks the registered behaviour: %v", names)
	}
	src, ok := Module("probe-beh")
	if !ok || !strings.Contains(src, "__probe") {
		t.Fatalf("Module() = %q, %v", src, ok)
	}
	if !minify.Enabled() {
		if src != probeJS {
			t.Fatalf("with minification off the source must be served as registered")
		}
	} else if strings.Contains(src, "a registered behaviour") {
		t.Fatalf("with minification on the comment must be gone: %q", src)
	}
	h := ModuleHash("probe-beh")
	if len(h) != 16 {
		t.Fatalf("ModuleHash = %q", h)
	}
	if ModuleHash("probe-beh") != h {
		t.Fatal("hash is not stable across calls")
	}
	if ModuleHash("no-such-module") != "" {
		t.Fatal("an unknown name has a hash")
	}
	// Embedded modules keep theirs.
	if ModuleHash("rpc") == "" {
		t.Fatal("embedded module lost its hash")
	}
}

// The hash follows the source: a different registration under the same
// name (in a fresh isolation) serves and versions the new bytes.
func TestRegisteredBehaviorHashFollowsSource(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("probe-beh", probeJS, registry.Markers("[data-probe]"))
	h1 := ModuleHash("probe-beh")
	// A subtest, so its isolation is restored when it ends, before the
	// assertion below.
	t.Run("different source", func(t *testing.T) {
		registry.IsolateForTest(t)
		registry.RegisterBehavior("probe-beh", probeJS+"window.__probe2 = 2;\n", registry.Markers("[data-probe]"))
		if h2 := ModuleHash("probe-beh"); h2 == h1 {
			t.Fatal("a different source kept the old hash")
		}
		if src, _ := Module("probe-beh"); !strings.Contains(src, "__probe2") {
			t.Fatal("a different source was served from the stale cache")
		}
	})
	if h := ModuleHash("probe-beh"); h != h1 {
		t.Fatal("restoring the registration did not restore its hash")
	}
	if src, _ := Module("probe-beh"); strings.Contains(src, "__probe2") {
		t.Fatal("restoring the registration still serves the other source")
	}
}

// NeededModules preloads a registered behaviour when one of its
// markers appears in the page, at an attribute-name boundary, and
// never as the prefix of a longer attribute.
func TestNeededModulesMatchesRegisteredMarkers(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("probe-beh", probeJS, registry.Markers("[data-probe]", `[data-probe-kind="x"]`))
	has := func(page string) bool {
		for _, n := range NeededModules(page) {
			if n == "probe-beh" {
				return true
			}
		}
		return false
	}
	if !has(`<div data-probe="">`) || !has(`<div data-probe>`) || !has(`<div data-probe-kind="x">`) {
		t.Fatal("a present marker was not matched")
	}
	if has(`<div data-probe-other="">`) {
		t.Fatal("a longer attribute matched as the marker")
	}
	if has(`<div data-probe-kind="y">`) {
		t.Fatal("a valued marker matched a different value")
	}
	// A value the renderer escapes is matched in its rendered form.
	registry.RegisterBehavior("amp-beh", probeJS, registry.Markers(`[data-amp="a&b"]`))
	rendered := string(render.Tag("div", html.Attrs{"data-amp": "a&b"}))
	found := false
	for _, n := range NeededModules(rendered) {
		if n == "amp-beh" {
			found = true
		}
	}
	if !found {
		t.Fatalf("an escaped attribute value was not matched; rendered %q", rendered)
	}
	if has(`<div>`) {
		t.Fatal("matched with no marker present")
	}
}

// The behaviours block carries every registered behaviour's markers
// and idle flag, nothing when none is registered, and escapes the one
// sequence that could end an inline script.
func TestBehaviorsJSON(t *testing.T) {
	registry.IsolateForTest(t)
	if BehaviorsJSON() != nil {
		t.Fatal("an empty registry produced a block")
	}
	registry.RegisterBehavior("b-idle", probeJS, registry.Markers("[data-b]"), registry.LoadIdle())
	registry.RegisterBehavior("a-now", probeJS, registry.Markers("[data-a]", `[data-a-k="</script>"]`))
	var got map[string]struct {
		S []string `json:"s"`
		I bool     `json:"i"`
	}
	if err := json.Unmarshal(BehaviorsJSON(), &got); err != nil {
		t.Fatal(err)
	}
	if !got["b-idle"].I || got["a-now"].I {
		t.Fatalf("idle flags wrong: %+v", got)
	}
	if strings.Join(got["a-now"].S, "|") != `[data-a]|[data-a-k="</script>"]` {
		t.Fatalf("markers wrong: %v", got["a-now"].S)
	}
}

// mustPanicNames runs fn and fails when it does not panic with a
// message containing want.
func mustPanicNames(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("no panic, want one naming %q", want)
		}
		if msg, ok := r.(string); !ok || !strings.Contains(msg, want) {
			t.Fatalf("panic %v does not name %q", r, want)
		}
	}()
	fn()
}

// A valid requirement rides the behaviours block as r, so the kernel
// loads the primitive before the behaviour that needs it. A
// requirement that is neither an embedded module nor a registered
// behaviour, and a cycle, panic at BehaviorsJSON time with the names:
// the first render that builds the manifest, not startup (the
// registry is only complete once every package's init has run) — see
// TestCyclePanicSurfacesAs500ThroughARealHost for what that panic
// does to a real request.
func TestBehaviorsJSONRequirements(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("dep", probeJS, registry.Markers("[data-dep]"))
	registry.RegisterBehavior("user", probeJS, registry.Markers("[data-user]"), registry.Requires("dep", "rpc"))
	var got map[string]struct {
		R []string `json:"r"`
	}
	if err := json.Unmarshal(BehaviorsJSON(), &got); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got["user"].R, ",") != "dep,rpc" {
		t.Fatalf("requirements = %v, want dep,rpc", got["user"].R)
	}
	if len(got["dep"].R) != 0 {
		t.Fatalf("a behaviour with no requirements carried r: %v", got["dep"].R)
	}

	registry.IsolateForTest(t)
	registry.RegisterBehavior("user", probeJS, registry.Markers("[data-user]"), registry.Requires("no-such-module"))
	mustPanicNames(t, "no-such-module", func() { BehaviorsJSON() })

	registry.IsolateForTest(t)
	registry.RegisterBehavior("aa", probeJS, registry.Markers("[data-aa]"), registry.Requires("bb"))
	registry.RegisterBehavior("bb", probeJS, registry.Markers("[data-bb]"), registry.Requires("cc"))
	registry.RegisterBehavior("cc", probeJS, registry.Markers("[data-cc]"), registry.Requires("aa"))
	mustPanicNames(t, "aa -> bb -> cc -> aa", func() { BehaviorsJSON() })
}

// The interactions ride the behaviours block as x, in the kernel
// bridge's own spec shape, beside s/i/r; a behaviour with none adds
// no x key to the payload at all. BehaviorsJSON is the one function
// behind every delivery shape (manifest.js's
// window.__gofastr_behaviors, the export/embed inline block, the
// theme editor's head block), so the field reaching it here reaches
// each of them — the browser tests prove the kernel's read end-to-end.
func TestBehaviorsJSONInteractions(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("plain", probeJS, registry.Markers("[data-plain]"))
	registry.RegisterBehavior("interactive", probeJS, registry.Markers("[data-ia]"),
		registry.Interactions(
			registry.Interaction{Event: "click", Selector: "[data-ia-prev],[data-ia-next]"},
			registry.Interaction{Event: "keydown", Keys: []string{"ArrowLeft", "ArrowRight"}, Scope: `[data-ia-widget]:not([hidden]) [data-ia]`},
		))
	var got map[string]struct {
		X []struct {
			Event    string   `json:"event"`
			Selector string   `json:"selector"`
			Keys     []string `json:"keys"`
			Scope    string   `json:"scope"`
		} `json:"x"`
	}
	if err := json.Unmarshal(BehaviorsJSON(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got["plain"].X) != 0 {
		t.Fatalf("a behaviour with no interactions carried x: %v", got["plain"].X)
	}
	x := got["interactive"].X
	if len(x) != 2 {
		t.Fatalf("x = %v, want the two declared specs", x)
	}
	if x[0].Event != "click" || x[0].Selector != "[data-ia-prev],[data-ia-next]" || x[0].Keys != nil || x[0].Scope != "" {
		t.Fatalf("click spec wrong: %+v", x[0])
	}
	if x[1].Event != "keydown" || x[1].Selector != "" || strings.Join(x[1].Keys, ",") != "ArrowLeft,ArrowRight" || x[1].Scope != `[data-ia-widget]:not([hidden]) [data-ia]` {
		t.Fatalf("keydown spec wrong: %+v", x[1])
	}
	// The omitempty is the "costs nothing" half: a registry where
	// nothing declares interactions carries no x at all, so the
	// payload every page bears is unchanged for the behaviours that
	// need no retention.
	registry.IsolateForTest(t)
	registry.RegisterBehavior("plain", probeJS, registry.Markers("[data-plain]"))
	if buf := BehaviorsJSON(); strings.Contains(string(buf), `"x"`) {
		t.Fatalf("x rode the block with no behaviour declaring interactions: %s", buf)
	}
}

// A behaviour registered under an embedded module's name is refused
// twice: at registration, by the names this package reserved at init,
// and where the two sets meet, for a registration that ran before the
// reservation (a package that does not import this one can init
// first). Isolation clears the reservations, so the second path is
// reachable here; the first is re-armed by reserving the name.
func TestBehaviorShadowingAnEmbeddedModuleIsRefused(t *testing.T) {
	expectPanic := func(t *testing.T, fn func()) {
		t.Helper()
		defer func() {
			if r := recover(); r == nil || !strings.Contains(r.(string), "embedded runtime module") {
				t.Fatalf("expected the shadow refusal, got %v", r)
			}
		}()
		fn()
	}
	t.Run("at registration", func(t *testing.T) {
		registry.IsolateForTest(t)
		registry.ReserveBehaviorNames("rpc")
		expectPanic(t, func() { registry.RegisterBehavior("rpc", probeJS, registry.Markers("[data-copy-probe]")) })
	})
	t.Run("where the sets meet", func(t *testing.T) {
		registry.IsolateForTest(t)
		registry.RegisterBehavior("rpc", probeJS, registry.Markers("[data-copy-probe]"))
		expectPanic(t, func() { ModuleNames() })
		expectPanic(t, func() { BehaviorsJSON() })
	})
}

// An on-request module is served and versioned like every module (it
// is in ModuleNames, so the module manifest hands loadModule its hash)
// but stays out of the behaviours block: the kernel's marker scan
// would run querySelector on its empty selector and throw mid-scan. A
// behaviour may still Require it.
func TestBehaviorsJSONLeavesOnRequestModulesOut(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("api-mod", probeJS, registry.OnRequest())
	registry.RegisterBehavior("uses-api", probeJS, registry.Markers("[data-uses]"), registry.Requires("api-mod"))
	var got map[string]json.RawMessage
	if err := json.Unmarshal(BehaviorsJSON(), &got); err != nil {
		t.Fatal(err)
	}
	if _, in := got["api-mod"]; in {
		t.Fatalf("an on-request module reached the marker block: %s", got["api-mod"])
	}
	if _, in := got["uses-api"]; !in {
		t.Fatal("the behaviour that requires it is missing from the block")
	}
	if !slices.Contains(ModuleNames(), "api-mod") {
		t.Fatal("an on-request module must be in the module manifest, or loadModule cannot version its URL")
	}
	if src, ok := Module("api-mod"); !ok || src == "" {
		t.Fatal("an on-request module must be served at /__gofastr/runtime/<name>.js")
	}
}

func TestEmbeddedNamesAreReservedAtInit(t *testing.T) {
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "embedded runtime module") {
			t.Fatalf("registering an embedded module's name: %v, want the reservation panic", r)
		}
	}()
	registry.RegisterBehavior("rpc", probeJS, registry.Markers("[data-reserve-probe]"))
}

var (
	fragFS    fs.FS = runtimeAssetsFS
	modulesFS fs.FS = runtimeAssetsFS
)

func TestReservedEmbeddedModuleNamesMatchesSrcFS(t *testing.T) {
	entries, err := fs.ReadDir(modulesFS, "src")
	if err != nil {
		t.Fatalf("read src/: %v", err)
	}
	var want []string
	for _, e := range entries {
		if n := e.Name(); strings.HasSuffix(n, ".js") {
			want = append(want, strings.TrimSuffix(n, ".js"))
		}
	}
	slices.Sort(want)
	got := slices.Clone(reservedEmbeddedModuleNames)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("reservedEmbeddedModuleNames = %v, want %v", got, want)
	}
}

func TestAssetsArchiveMatchesDisk(t *testing.T) {
	checkRuntimeAssetFile(t, "colorscheme.js")
	checkRuntimeAssetFile(t, "embed-loader.js")
	checkRuntimeAssetFile(t, "lazy-loader.js")
	for _, dir := range []string{"frag", "src"} {
		checkRuntimeAssetDir(t, dir)
	}
}

func checkRuntimeAssetFile(t *testing.T, rel string) {
	t.Helper()
	want, err := os.ReadFile(filepath.FromSlash(rel))
	if err != nil {
		t.Fatalf("read disk %s: %v", rel, err)
	}
	got, err := fs.ReadFile(runtimeAssetsFS, rel)
	if err != nil {
		t.Fatalf("archive missing %s: %v (run `go generate ./core-ui/runtime`)", rel, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from assets.tar.gz (got %d B, want %d B); run `go generate ./core-ui/runtime`", rel, len(got), len(want))
	}
}

func checkRuntimeAssetDir(t *testing.T, dir string) {
	t.Helper()
	diskEntries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read disk %s/: %v", dir, err)
	}
	wantFiles := map[string]bool{}
	for _, e := range diskEntries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".js" {
			continue
		}
		wantFiles[e.Name()] = true
		checkRuntimeAssetFile(t, dir+"/"+e.Name())
	}
	arcEntries, err := fs.ReadDir(runtimeAssetsFS, dir)
	if err != nil {
		t.Fatalf("read archive %s/: %v", dir, err)
	}
	for _, e := range arcEntries {
		if !wantFiles[e.Name()] {
			t.Errorf("assets.tar.gz has extra entry %s/%s not on disk", dir, e.Name())
		}
	}
}

func TestActiveLinkDoesNotOpenDismissPopoverInNav(t *testing.T) {
	base := activelinkSweepURL(t, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	const mount = `(() => {
		const nav = document.createElement('nav');
		nav.setAttribute('aria-label', 'Ticket queue');
		nav.innerHTML =
			'<details id="filter-drop" data-hui-disclosure-dismiss="">' +
			'  <summary>Filters</summary>' +
			'  <div><a id="reset-link" href="/orders">Reset</a></div>' +
			'</details>' +
			'<details id="nav-group">' +
			'  <summary>Section</summary>' +
			'  <a id="group-link" href="/orders" data-cui-activelink>Orders</a>' +
			'</details>';
		document.body.appendChild(nav);
		document.dispatchEvent(new CustomEvent('fui:widget-open',
			{detail: {name: 'list-detail-test', root: nav, hydrated: false, reinserted: false}}));
		return true;
	})()`
	var dropOpen, groupOpen bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/orders"),
		chromedp.WaitVisible(chromedp.ID(`main`)),
		chromedp.Poll[chromedp.Void](activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](mount),
		chromedptest.EvalInto(`document.getElementById('filter-drop').open`, &dropOpen),
		chromedptest.EvalInto(`document.getElementById('nav-group').open`, &groupOpen),
	); err != nil {
		t.Fatalf("popover nav check: %v", err)
	}
	if dropOpen {
		t.Errorf("light-dismiss filter dropdown inside <nav> was auto-opened by activelink")
	}
	if !groupOpen {
		t.Errorf("plain sidebar <details> group inside <nav> was not opened for active link")
	}
}

func TestBehaviorsJSONResolvesLazyRequirements(t *testing.T) {
	registry.IsolateForTest(t)
	registry.OnResolveBehavior(func(name string) bool {
		switch name {
		case "lazy-mid":
			registry.RegisterBuiltins(func() {
				registry.RegisterBehavior("lazy-mid", probeJS, registry.Markers("[data-lazy-mid]"), registry.Requires("lazy-leaf"))
			})
			return true
		case "lazy-leaf":
			registry.RegisterBuiltins(func() {
				registry.RegisterBehavior("lazy-leaf", probeJS, registry.Markers("[data-lazy-leaf]"))
			})
			return true
		case "ghost-mod":
			return true
		default:
			return false
		}
	})
	registry.RegisterBehavior("consumer", probeJS, registry.Markers("[data-consumer]"), registry.Requires("lazy-mid"))

	var got map[string]json.RawMessage
	if err := json.Unmarshal(BehaviorsJSON(), &got); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"consumer", "lazy-mid", "lazy-leaf"} {
		if _, ok := got[want]; !ok {
			t.Fatalf("BehaviorsJSON missing lazily resolved behavior %q", want)
		}
	}
	if _, ok := registry.LookupBehavior("lazy-leaf"); !ok {
		t.Fatal("LookupBehavior did not find lazily resolved behavior")
	}

	registry.RegisterBehavior("broken", probeJS, registry.Markers("[data-broken]"), registry.Requires("ghost-mod"))
	mustPanicNames(t, "ghost-mod", func() { BehaviorsJSON() })
}
