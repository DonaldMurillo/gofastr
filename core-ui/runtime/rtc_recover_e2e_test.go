package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/heapprofiler"
	"github.com/chromedp/chromedp"
)

// A status set before a signalling reconnect is still room.self.status
// after it. The server forgets a dropped socket's status and never
// echoes a status back to its sender, so the module puts the
// remembered document back on the new self itself.
func TestRTCReconnectKeepsSelfStatus(t *testing.T) {
	chromedptest.Parallel(t)
	env := rtcSetup(t)

	rtcPollTrue(t, env.a, `!!(window.__room && window.__room.status.phase === 'hydrated')`, 10*time.Second)
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__room.setStatus({ muted: true });
      window.__gen0 = window.__room.status.generation;`))
	if !env.room.kill("alpha") {
		t.Fatal("no alpha socket to kill")
	}
	rtcPollTrue(t, env.a, `!!(window.__room.status.generation >= window.__gen0 + 1 && window.__room.status.phase === 'hydrated')`, 20*time.Second)
	if got := rtcEval(t, env.a, `String(JSON.stringify(window.__room.self && window.__room.self.status))`); got != `{"muted":true}` {
		t.Fatalf("room.self.status after the reconnect = %s, want the document set before it", got)
	}
	// onSnapshot sees it too: the restore runs before the hook.
	if got := rtcEval(t, env.a, `String(JSON.stringify(window.__rtc.snapStatus))`); got != `{"muted":true}` {
		t.Fatalf("onSnapshot self.status after the reconnect = %s, want {\"muted\":true}", got)
	}
}

// One failed load of the ws module does not disable rtc for the rest
// of the page: the loader drops a failed load, and the next
// connectRoom fetches the module again and joins.
func TestRTCRetriesFailedWSModuleLoad(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	wsMod, ok := Module("ws")
	if !ok {
		t.Fatal("ws module not embedded")
	}
	rtcMod, ok := Module("rtc")
	if !ok {
		t.Fatal("rtc module not embedded")
	}
	room := newRTCRoom()
	t.Cleanup(room.stop)
	var wsFetches atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/rtc.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(rtcMod))
	})
	// The first fetch fails the way a transient network error does.
	mux.HandleFunc("/__gofastr/runtime/ws.js", func(w http.ResponseWriter, _ *http.Request) {
		if wsFetches.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(wsMod))
	})
	mux.HandleFunc("/ws", room.serveWS)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head></head><body>`+
			`<script src="/__gofastr/runtime.js"></script><script>
window.__phases = [];
window.__join = (tag) => __gofastr.connectRoom('ws://' + location.host + '/ws?peer=alpha', {
  channels: [],
  onPhase: (p) => { window.__phases.push(tag + ':' + p); },
});
__gofastr.loadModule('rtc').then(() => { window.__first = window.__join('first'); window.__booted = true; });
</script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL)); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	rtcPollTrue(t, ctx, `window.__phases.indexOf('first:closed:error') >= 0`, 10*time.Second)
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.__second = window.__join('second'); true`)); err != nil {
		t.Fatalf("second connectRoom: %v", err)
	}
	rtcPollTrue(t, ctx, `window.__phases.indexOf('second:hydrated') >= 0`, 15*time.Second)
	if n := wsFetches.Load(); n != 2 {
		t.Fatalf("ws module fetched %d times, want 2 (the failed load, then the retry)", n)
	}
}

// rtcBrokenScript stands in for a connection Chrome sometimes hands out,
// which cannot make a description and fails with this error. ?broken=N
// breaks the first N connections that negotiate, and &brokenFrom=M every
// one from the one after the first M, as setting from = M does later.
// Chrome's take an offer
// and fail to answer it, which &brokenAt=answer does; without it they
// refuse the offer too. next = true breaks one description of any
// connection, and next = 'offer' one offer from the far side. Each
// refusal comes late enough for the offer's candidates to arrive before
// it. ?hold=N keeps the module's timers of N ms from firing and puts them
// in held: 1500 is a fallback offer, 5000 a replacement that waits its
// turn. sets counts them, cleared ones included. For those of 5000 ms the
// module's clock stands still, and pass() moves it on by the five seconds
// and runs them.
const rtcBrokenScript = `
(() => {
  const qp = new URLSearchParams(location.search), n = Number(qp.get('broken')), from = Number(qp.get('brokenFrom') || Infinity), answer = qp.get('brokenAt') === 'answer';
  const seen = new Map();
  const B = window.__broken = { tried: () => seen.size, open: () => [...seen.keys()].filter((pc) => pc.signalingState !== 'closed').length, ice: 0, lost: 0, next: false };
  const bad = (pc) => { if (!seen.has(pc)) seen.set(pc, seen.size < n || seen.size >= (B.from || from)); return seen.get(pc); };
  const refuse = () => new Promise((_, no) => setTimeout(no, 300, new DOMException('Fingerprint provided but no identity available', 'OperationError')));
  const hold = Number(qp.get('hold')), set = window.setTimeout, clear = window.clearTimeout;
  if (hold) {
    B.held = [];
    B.sets = 0;
    window.setTimeout = (f, ms, ...a) => {
      if (ms !== hold) return set(f, ms, ...a);
      const run = () => f(...a);
      B.held.push(run);
      B.sets += 1;
      return run;
    };
    window.clearTimeout = (id) => { if (B.held.includes(id)) B.held.splice(B.held.indexOf(id), 1); else clear(id); };
  }
  if (hold === 5000) {
    let now = Math.ceil(performance.now()); // whole, so adding 5000 and taking it away again is exact
    performance.now = () => now;
    B.pass = () => { now += 5000; B.held.splice(0).forEach((f) => f()); };
  }
  const P = RTCPeerConnection.prototype, local = P.setLocalDescription, remote = P.setRemoteDescription, ice = P.addIceCandidate;
  const once = (type) => (B.next === true || (type && B.next === type)) && !(B.next = false);
  P.setLocalDescription = function (...a) {
    return once() || (bad(this) && (!answer || this.signalingState === 'have-remote-offer')) ? refuse() : local.apply(this, a);
  };
  P.setRemoteDescription = function (d) { return once(d.type) || (bad(this) && !answer) ? refuse() : remote.call(this, d); };
  P.addIceCandidate = function (c) {
    if (seen.get(this)) B.lost += 1;
    return ice.call(this, c).then(() => { if (!seen.get(this)) B.ice += 1; });
  };
})();
`

func TestRTCReplacesAConnectionThatCannotNegotiate(t *testing.T) {
	chromedptest.Parallel(t)
	// alpha joined first, so alpha offers and bravo answers. With nothing
	// to send alpha makes no offer, and bravo's is the only one.
	for name, q := range map[string]struct{ alpha, bravo string }{
		"making the offer": {alpha: "&broken=1"},
		"making it alone":  {alpha: "&channels=", bravo: "&broken=1"},
		"taking the offer": {bravo: "&broken=1"},
		"answering it":     {bravo: "&broken=1&brokenAt=answer"},
	} {
		t.Run(name, func(t *testing.T) {
			env := rtcSetup(t, q.alpha, q.bravo)
			rtcPollTrue(t, env.a, `window.__rtc.states.includes('bravo:connected')`, 20*time.Second)
			rtcPollTrue(t, env.b, `window.__rtc.states.includes('alpha:connected')`, 20*time.Second)
			tab := env.a
			if q.bravo != "" {
				tab = env.b
			}
			// The far side sends its candidates once, so the new
			// connection has to get the ones the broken one was given.
			if got := rtcEval(t, tab, `((b) => (b.tried() > 1) + ' ' + (b.ice > 0 && b.ice >= b.lost))(window.__broken)`); got != "true true" {
				t.Errorf("replaced, and given the candidates: %s, want true true", got)
			}
		})
	}
}

// A machine where no connection can negotiate must not open them forever.
func TestRTCStopsReplacingBrokenConnections(t *testing.T) {
	chromedptest.Parallel(t)
	env := rtcSetup(t, "&broken=99&hold=5000", "")
	rtcPollTrue(t, env.a, `window.__broken.tried() >= 4`, 20*time.Second)
	time.Sleep(2 * time.Second) // bravo makes its own offer in this time
	if got := rtcEval(t, env.a, `window.__broken.tried() + ' tried, ' + window.__broken.open() + ' open, ' + window.__broken.held.length + ' to come'`); got != "4 tried, 1 open, 0 to come" {
		t.Errorf("%s, want 4 tried, 1 open, 0 to come: the first and three more, each closing the one before", got)
	}
}

// A connection opened for another reason than a refusal gets what is left
// of the three replacements in five seconds. A far side that causes such
// connections could have them opened forever otherwise.
func TestRTCNewConnectionGetsNoNewReplacements(t *testing.T) {
	chromedptest.Parallel(t)
	t.Run("too many offers", func(t *testing.T) {
		env := rtcSetup(t, "&broken=2&hold=5000", "")
		rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
		// Only now, since Chrome may have broken the third one itself. The
		// fourth is the call then, and the one for the offers waits.
		rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__broken.from = window.__broken.tried()`))
		rtcMakeOffers(t, env.a, `pc !== first || window.__broken.held.length`)
		rtcWantTried(t, env.a, "4", "two broken, the call and one for the offers; the next one waits")
	})
	// bravo's second connection makes an offer, and alpha's arrives right
	// behind it.
	t.Run("two first offers that cross", func(t *testing.T) {
		env := rtcSetup(t, "&crossOffer=1", "&broken=1&brokenFrom=2")
		rtcWantTried(t, env.b, "5", "one broken, the one that offers, one for the crossing and two replacements")
	})
}

// rtcWantTried waits until the tab has tried want connections, and then
// long enough for one more to show.
func rtcWantTried(t *testing.T, tab context.Context, want, what string) {
	t.Helper()
	rtcPollTrue(t, tab, `window.__broken.tried() >= `+want, 20*time.Second)
	time.Sleep(time.Second)
	if got := rtcEval(t, tab, `String(window.__broken.tried())`); got != want {
		t.Errorf("%s connections tried, want %s: %s", got, want, what)
	}
}

// bravo, the polite side, waits 1.5 s for alpha's first offer and then
// makes its own. It makes none once alpha's has come, and none on a
// connection that is closed by then.
func TestRTCFallbackOfferIsTheLastResort(t *testing.T) {
	chromedptest.Parallel(t)
	const silent = "&channels=" // alpha has nothing to offer
	for name, tc := range map[string]struct {
		alpha, until, first string
		offers              string
	}{
		"nothing came":       {alpha: silent, until: `true`, offers: "1"},
		"alpha's offer came": {alpha: "&crossOffer=1", until: `window.__rtc.chanOpen.length === 1`, offers: "0"},
		"the room closed":    {alpha: silent, until: `true`, first: `window.__room.close();`, offers: "0"},
	} {
		t.Run(name, func(t *testing.T) {
			env := rtcSetup(t, tc.alpha, "&hold=1500")
			// bravo sets no timer once alpha's offer has come, so the
			// server holds that offer until the timer is set.
			rtcPollTrue(t, env.b, `window.__broken.held.length === 1`, 20*time.Second)
			env.room.releaseCrossed("bravo")
			rtcPollTrue(t, env.b, tc.until, 20*time.Second)
			if got := rtcEval(t, env.b, `(() => {
      const P = RTCPeerConnection.prototype, local = P.setLocalDescription;
      let made = 0;
      P.setLocalDescription = function (...a) { made += 1; return local.apply(this, a); };
      `+tc.first+`
      window.__broken.held[0]();
      P.setLocalDescription = local;
      return String(made);
    })()`); got != tc.offers {
				t.Errorf("%s offers made, want %s", got, tc.offers)
			}
		})
	}
}

// rtcKeptCandidates sends bravo an offer and then n candidates from alpha,
// and returns how many of those bravo's page still holds after a garbage
// collection.
func rtcKeptCandidates(t *testing.T, env *rtcEnv, offer string, n int, want string) string {
	t.Helper()
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`window.__ice = [];
      const parse = JSON.parse;
      JSON.parse = (...a) => {
        const v = parse(...a);
        if (v && v.payload && v.payload.type === 'ice') window.__ice.push(new WeakRef(v.payload));
        return v;
      };`))
	env.room.signal("alpha", rtcInbound{To: "bravo", Type: "offer", Data: json.RawMessage(offer)})
	for i := range n {
		env.room.signal("alpha", rtcInbound{To: "bravo", Type: "ice", Data: json.RawMessage(`{"candidate":{"candidate":"","sdpMid":"0"}}`)})
		if sent := i + 1; sent%20 == 0 || sent == n { // the send buffer of a socket holds 32 and drops the rest
			rtcPollTrue(t, env.b, fmt.Sprintf(`window.__ice.length === %d`, sent), 10*time.Second)
		}
	}
	kept := ""
	for range 20 {
		rtcFront(t, env.b, chromedptest.Send(heapprofiler.CollectGarbage, cdp.Empty{}))
		if kept = rtcEval(t, env.b, `String(window.__ice.filter((r) => r.deref()).length)`); kept == want {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return kept
}

// The candidates that follow an offer are kept for a replay of it. A
// hostile peer could fill the page's memory with them.
func TestRTCCandidatesKeptForAnOfferAreBounded(t *testing.T) {
	chromedptest.Parallel(t)
	for name, tc := range map[string]struct{ offer, before, want string }{
		"an offer that cannot be read": {offer: `{"sdp":{"type":"offer","sdp":{"toString":1,"valueOf":1}}}`, want: "0"},
		"an offer still being taken": {
			offer:  `{"sdp":{"type":"offer","sdp":"v=0 1 1 "}}`,
			before: `RTCPeerConnection.prototype.setRemoteDescription = () => new Promise(() => {})`,
			want:   "98",
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := rtcSetup(t, "&channels=", "&channels=") // nothing to negotiate
			rtcPollTrue(t, env.b, `window.__room.peers.size === 1`, 20*time.Second)
			rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](tc.before))
			if kept := rtcKeptCandidates(t, env, tc.offer, 120, tc.want); kept != tc.want {
				t.Errorf("%s of 120 candidates still in memory, want %s", kept, tc.want)
			}
		})
	}
}

func TestRTCDroppedPeerReplacesNoConnection(t *testing.T) {
	chromedptest.Parallel(t)
	for name, bravoLeaves := range map[string]bool{"the room closed": false, "the peer left": true} {
		t.Run(name, func(t *testing.T) {
			env := rtcSetup(t, "&broken=99", "")
			rtcPollTrue(t, env.a, `window.__broken.tried() >= 1`, 20*time.Second)
			tab := env.a
			if bravoLeaves {
				tab = env.b
			}
			rtcEval(t, tab, `window.__room.close(), ''`)
			rtcPollTrue(t, env.a, `window.__room.peers.size === 0`, 10*time.Second)
			before := rtcEval(t, env.a, `String(window.__broken.tried())`)
			time.Sleep(time.Second)
			if got := rtcEval(t, env.a, `String(window.__broken.tried())`); got != before {
				t.Errorf("%s connections tried, %s when the peer was dropped", got, before)
			}
		})
	}
}

// rtcAddVideo has a tab send a video track, which starts an offer.
func rtcAddVideo(t *testing.T, tab context.Context) {
	t.Helper()
	rtcFront(t, tab, chromedp.Evaluate[chromedp.Void](`(() => {
      const s = document.createElement('canvas').captureStream(1);
      window.__room.addTrack(s.getVideoTracks()[0], s);
    })()`))
}

// The call on a connection that has completed an offer and answer goes
// on when it fails to make an offer, or refuses an answer or an offer
// from the connection it did that with. A new one might refuse it too.
func TestRTCRefusedDescriptionKeepsTheCall(t *testing.T) {
	chromedptest.Parallel(t)
	ownOffer := func(t *testing.T, env *rtcEnv) {
		rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__broken.next = true`))
		rtcAddVideo(t, env.a)
		rtcPollTrue(t, env.a, `window.__broken.next === false`, 10*time.Second)
	}
	for name, tc := range map[string]struct {
		query  string
		state  string
		refuse func(*testing.T, *rtcEnv)
	}{
		"its own offer": {state: "connected", refuse: ownOffer},
		// With no relay to use, the pair negotiates and never connects.
		"its own offer, before it connects": {query: "&relay=1", state: "new", refuse: ownOffer},
		"the far side's offer": {state: "connected", refuse: func(t *testing.T, env *rtcEnv) {
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__broken.next = 'offer'`))
			rtcAddVideo(t, env.b)
			rtcPollTrue(t, env.a, `window.__broken.next === false`, 10*time.Second)
		}},
		// alpha's reconnect has bravo open a new connection, which the one
		// alpha kept negotiates with.
		"the offer of a far side that started over": {state: "connected", refuse: func(t *testing.T, env *rtcEnv) {
			// Connected comes first, and a channel that never opened would
			// open once in all.
			rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
			if !env.room.kill("alpha") {
				t.Fatal("no alpha socket to kill")
			}
			rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 2 && window.__pcB.connectionState === 'connected'`, 20*time.Second)
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__broken.next = 'offer'`))
			rtcAddVideo(t, env.b)
			rtcPollTrue(t, env.a, `window.__broken.next === false`, 10*time.Second)
		}},
		"an answer it did not ask for": {state: "connected", refuse: func(_ *testing.T, env *rtcEnv) {
			env.room.signal("bravo", rtcInbound{To: "alpha", Type: "answer", Data: json.RawMessage(`{"sdp":{"type":"answer","sdp":"x"}}`)})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			env := rtcSetup(t, tc.query, tc.query)
			rtcPollTrue(t, env.a, `((p) => !!p && !!p.pc.currentRemoteDescription && p.pc.connectionState === '`+tc.state+`')(window.__room.peers.get('bravo'))`, 20*time.Second)
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__pcB = window.__room.peers.get('bravo').pc`))
			tc.refuse(t, env)
			time.Sleep(time.Second)
			if got := rtcEval(t, env.a, `(window.__room.peers.get('bravo').pc === window.__pcB) + ' ' + window.__pcB.connectionState`); got != "true "+tc.state {
				t.Errorf("same connection and its state: %s, want true %s", got, tc.state)
			}
		})
	}
}

// A browser that cannot build a replacement keeps the connection it has
// and logs nothing.
func TestRTCReplacementThatCannotBeBuilt(t *testing.T) {
	chromedptest.Parallel(t)
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcAddVideo(t, env.a)
	rtcPollTrue(t, env.b, `window.__rtc.tracks.length === 1`, 20*time.Second)
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__pcB = window.__room.peers.get('bravo').pc;
      window.__built = 0;
      window.RTCPeerConnection = function () { window.__built += 1; throw new DOMException('none left', 'UnknownError'); };
      window.__rejected = [];
      addEventListener('unhandledrejection', (ev) => window.__rejected.push(String(ev.reason)));`))
	if !env.room.kill("alpha") { // see TestRTCCallWithVideoSurvivesReconnects
		t.Fatal("no alpha socket to kill")
	}
	rtcPollTrue(t, env.a, `window.__built > 0`, 20*time.Second)
	time.Sleep(500 * time.Millisecond)
	if got := rtcEval(t, env.a, `(window.__room.peers.get('bravo').pc === window.__pcB && window.__pcB.signalingState) + ' ' + window.__rejected.join()`); got != "stable " {
		t.Errorf("the connection it had and unhandled rejections: %q, want it stable and none", got)
	}
}

// rtcMakeOffers has a tab add and remove a video track, one offer each
// time, until stop is true. The tab's clock stands still, so every offer
// counts toward the twelve a connection may make in five seconds: the
// next one opens a new connection. offers is how many were made, and
// window.__toggle() makes another.
func rtcMakeOffers(t *testing.T, tab context.Context, stop string) {
	t.Helper()
	rtcFront(t, tab, chromedp.Evaluate[chromedp.Void](`(() => {
      const R = window.__rtc, peer = [...window.__room.peers.values()][0], first = peer.pc;
      const now = Date.now() + 10000, base = R.offers, s = document.createElement('canvas').captureStream(1), track = s.getVideoTracks()[0];
      Date.now = () => now;
      let made = 0;
      window.__toggle = () => { made += 1; if (made % 2) window.__room.addTrack(track, s); else window.__room.removeTrack(track); };
      window.__stopped = false;
      const id = setInterval(() => {
        const pc = peer.pc, offers = R.offers - base;
        if (`+stop+`) { clearInterval(id); window.__stopped = true; return; }
        if (pc.signalingState === 'stable' && offers === made) window.__toggle();
      }, 20);
    })()`))
	rtcPollTrue(t, tab, `window.__stopped === true`, 30*time.Second)
}

// bravo makes too many offers and opens a new connection. Its offer then
// lacks alpha's video, which the connection alpha still has refuses, and
// no socket reconnected. bravo does it more often than alpha may replace
// its connection in five seconds.
func TestRTCCallSurvivesAFarSideThatStartsOver(t *testing.T) {
	chromedptest.Parallel(t)
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcAddVideo(t, env.a)
	rtcPollTrue(t, env.b, `window.__rtc.tracks.length === 1`, 20*time.Second)
	for i := 1; i <= 4; i++ {
		rtcMakeOffers(t, env.b, `pc !== first`)
		rtcCallIsBack(t, env, i)
	}
}

// rtcCallIsBack waits until bravo's connection has been replaced n times
// and the call on the last one works.
func rtcCallIsBack(t *testing.T, env *rtcEnv, n int) {
	t.Helper()
	rtcPollTrue(t, env.b, fmt.Sprintf(`window.__rtc.chanOpen.length > %d && window.__rtc.tracks.length > %d`, n, n), 20*time.Second)
	rtcPollTrue(t, env.a, fmt.Sprintf(`window.__room.send('chat', 'back%d') === 1`, n), 20*time.Second)
	rtcPollTrue(t, env.b, fmt.Sprintf(`window.__rtc.chanMsgs.includes('alpha:chat:back%d')`, n), 10*time.Second)
}

// The offer from alpha's new connection reaches bravo right behind the
// answer from alpha's old one, while bravo still applies that answer.
// bravo's connection refuses the offer. alpha is the impolite side: it
// waits for the answer to that offer and ignores any other, so bravo's
// new connection has to get it.
func TestRTCReplacesForAnOfferBehindAnAnswer(t *testing.T) {
	chromedptest.Parallel(t)
	env := rtcSetup(t, "&pairAnswer=1", "")
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcMakeOffers(t, env.a, `offers === 12 && pc.signalingState === 'stable'`)
	// The server holds alpha's answer to this until alpha's next offer.
	rtcAddVideo(t, env.b)
	rtcPollTrue(t, env.a, `window.__rtc.tracks.length === 1 && window.__room.peers.get('bravo').pc.signalingState === 'stable'`, 20*time.Second)
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__toggle()`))
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length > 1 && window.__rtc.tracks.length > 1`, 20*time.Second)
	rtcPollTrue(t, env.a, `window.__room.send('chat', 'back') === 1`, 20*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanMsgs.includes('alpha:chat:back')`, 10*time.Second)
}

// alpha's socket drops and comes back, so alpha keeps its connection and
// bravo opens a new one. bravo's offer then lacks alpha's video, which
// the connection alpha kept refuses. It happens on every reconnect, so
// more of them than there may be replacements in a row must all recover.
func TestRTCCallWithVideoSurvivesReconnects(t *testing.T) {
	chromedptest.Parallel(t)
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcAddVideo(t, env.a)
	rtcPollTrue(t, env.b, `window.__rtc.tracks.length === 1`, 20*time.Second)
	// The ws module dials again after 1 s, and doubles that until a
	// socket has stayed open for 10 s. Count one as stable at once.
	rtcEval(t, env.a, `((set) => { window.setTimeout = (f, ms, ...a) => set(f, ms === 10000 ? 0 : ms, ...a); })(setTimeout), ''`)
	for i := 1; i <= 4; i++ {
		if !env.room.kill("alpha") {
			t.Fatal("no alpha socket to kill")
		}
		rtcCallIsBack(t, env, i)
	}
}
