package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// A status set before a signalling reconnect is still room.self.status
// after it. The server forgets a dropped socket's status and never
// echoes a status back to its sender, so the module puts the
// remembered document back on the new self itself.
func TestRTCReconnectKeepsSelfStatus(t *testing.T) {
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

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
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
// breaks the first N connections that negotiate. Chrome's take an offer
// and fail to answer it, which &brokenAt=answer does; without it they
// refuse the offer too. next = true breaks one description of any
// connection, and next = 'offer' one offer from the far side. Each
// refusal comes late enough for the offer's candidates to arrive before
// it.
const rtcBrokenScript = `
(() => {
  const qp = new URLSearchParams(location.search), n = Number(qp.get('broken')), answer = qp.get('brokenAt') === 'answer';
  const seen = new Map();
  const B = window.__broken = { tried: () => seen.size, open: () => [...seen.keys()].filter((pc) => pc.signalingState !== 'closed').length, ice: 0, lost: 0, next: false };
  const bad = (pc) => { if (!seen.has(pc)) seen.set(pc, seen.size < n); return seen.get(pc); };
  const refuse = () => new Promise((_, no) => setTimeout(no, 300, new DOMException('Fingerprint provided but no identity available', 'OperationError')));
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

// alpha's offer reaches bravo right behind alpha's answer, while bravo
// still applies the answer, and bravo's connection refuses it. bravo is
// the polite side: alpha waits for an answer to that offer and ignores
// any other, so bravo's new connection has to get it.
func TestRTCReplacesForAnOfferBehindAnAnswer(t *testing.T) {
	env := rtcSetup(t, "&pairAnswer=1", "")
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`window.__broken.next = 'offer'`))
	rtcAddVideo(t, env.b)
	rtcPollTrue(t, env.a, `window.__rtc.tracks.length === 1 && window.__room.peers.get('bravo').pc.signalingState === 'stable'`, 20*time.Second)
	rtcAddVideo(t, env.a)
	rtcPollTrue(t, env.b, `window.__broken.next === false && window.__rtc.tracks.includes('alpha')`, 20*time.Second)
	rtcPollTrue(t, env.a, `window.__room.send('chat', 'back') === 1`, 20*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanMsgs.includes('alpha:chat:back')`, 10*time.Second)
}

// A machine where no connection can negotiate must not open them forever.
func TestRTCStopsReplacingBrokenConnections(t *testing.T) {
	env := rtcSetup(t, "&broken=99", "")
	rtcPollTrue(t, env.a, `window.__broken.tried() >= 4`, 20*time.Second)
	time.Sleep(2 * time.Second) // bravo makes its own offer in this time
	if got := rtcEval(t, env.a, `window.__broken.tried() + ' tried, ' + window.__broken.open() + ' open'`); got != "4 tried, 1 open" {
		t.Errorf("%s, want 4 tried, 1 open: the first and three more, each closing the one before", got)
	}
}

func TestRTCDroppedPeerReplacesNoConnection(t *testing.T) {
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

// A connection that has completed an offer and answer is kept when it
// fails to make an offer and when it refuses an answer.
func TestRTCRefusedDescriptionKeepsTheCall(t *testing.T) {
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
		"an answer it did not ask for": {state: "connected", refuse: func(_ *testing.T, env *rtcEnv) {
			env.room.signal("bravo", rtcInbound{To: "alpha", Type: "answer", Data: json.RawMessage(`{"sdp":{"type":"answer","sdp":"x"}}`)})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			env := rtcSetup(t, tc.query, tc.query)
			rtcPollTrue(t, env.a, `(({ pc }) => pc.currentRemoteDescription && pc.connectionState === '`+tc.state+`')(window.__room.peers.get('bravo'))`, 20*time.Second)
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__pcB = window.__room.peers.get('bravo').pc`))
			tc.refuse(t, env)
			time.Sleep(time.Second)
			if got := rtcEval(t, env.a, `(window.__room.peers.get('bravo').pc === window.__pcB) + ' ' + window.__pcB.connectionState`); got != "true "+tc.state {
				t.Errorf("same connection and its state: %s, want true %s", got, tc.state)
			}
		})
	}
}

// A browser that cannot build a replacement, here for a bad ICE list,
// keeps the connection it has and logs nothing.
func TestRTCReplacementThatCannotBeBuilt(t *testing.T) {
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	if !env.room.pushICE("alpha", []string{"stun:127.0.0.1:99999"}) {
		t.Fatal("no alpha to send the ICE list to")
	}
	rtcPollTrue(t, env.a, `window.__rtc.cfgs.some((c) => c.includes('99999'))`, 10*time.Second)
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__broken.next = true;
      window.__rejected = [];
      addEventListener('unhandledrejection', (ev) => window.__rejected.push(String(ev.reason)));`))
	rtcAddVideo(t, env.b)
	rtcPollTrue(t, env.a, `window.__broken.next === false`, 10*time.Second)
	time.Sleep(time.Second)
	if got := rtcEval(t, env.a, `window.__room.peers.get('bravo').pc.connectionState + ' ' + window.__rejected.join()`); got != "connected " {
		t.Errorf("state and unhandled rejections: %q, want connected and none", got)
	}
}

// alpha's socket drops and comes back, so alpha keeps its connection and
// bravo opens a new one. bravo's offer then lacks alpha's video, which
// the connection alpha kept refuses. It happens on every reconnect, so
// more of them than replacements in a row are allowed must all recover.
func TestRTCCallWithVideoSurvivesReconnects(t *testing.T) {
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
		rtcPollTrue(t, env.b, fmt.Sprintf(`window.__rtc.chanOpen.length > %d && window.__rtc.tracks.length > %d`, i, i), 20*time.Second)
		rtcPollTrue(t, env.a, `window.__room.send('chat', 'back`+strconv.Itoa(i)+`') === 1`, 20*time.Second)
		rtcPollTrue(t, env.b, `window.__rtc.chanMsgs.includes('alpha:chat:back`+strconv.Itoa(i)+`')`, 10*time.Second)
	}
}
