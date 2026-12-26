package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// rtcVideoSent waits until the last offer and answer left alpha's video
// line in the given direction.
func rtcVideoSent(t *testing.T, env *rtcEnv, direction string) {
	t.Helper()
	rtcPollTrue(t, env.a, `((t) => !!t && t.currentDirection === '`+direction+`')(window.__room.peers.get('bravo').pc.getTransceivers()[0])`, 20*time.Second)
}

// bravo is slow to answer alpha's offer, and an answer to another offer
// comes first. alpha's connection would take it and then refuse the right
// one, so the video would never be sent.
func TestRTCAnswerToAnotherOfferIsDropped(t *testing.T) {
	t.Parallel()
	const pc = `window.__room.peers.get('bravo').pc`
	for name, answer := range map[string]string{
		"an earlier offer of the same connection":             `window.__answers[1]`,
		"an offer of another connection with the same number": `JSON.stringify({ ...JSON.parse(window.__answers[1]), re: ['1', ` + pc + `.localDescription.sdp.split(' ')[2]] })`,
	} {
		t.Run(name, func(t *testing.T) {
			env := rtcSetup(t)
			rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`(() => {
      window.__answers = [];
      const parse = JSON.parse;
      JSON.parse = (...a) => {
        const v = parse(...a);
        if (v && v.payload && v.payload.type === 'answer') window.__answers.push(JSON.stringify(v.payload.data));
        return v;
      };
      window.__video = (direction) => { `+pc+`.getTransceivers()[0].direction = direction; };
    })()`))
			rtcAddVideo(t, env.a)
			rtcVideoSent(t, env, "sendonly")
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__video('inactive')`))
			rtcVideoSent(t, env, "inactive")
			rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`(() => {
      const P = RTCPeerConnection.prototype, take = P.setRemoteDescription, wait = new Promise((r) => { window.__answer = r; });
      P.setRemoteDescription = function (d) { return wait.then(() => take.call(this, d)); };
    })()`))
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__video('sendonly')`))
			rtcPollTrue(t, env.a, pc+`.signalingState === 'have-local-offer'`, 10*time.Second)
			env.room.signal("bravo", rtcInbound{To: "alpha", Type: "answer", Data: json.RawMessage(rtcEval(t, env.a, answer))})
			rtcPollTrue(t, env.a, `window.__answers.length === 3`, 10*time.Second)
			rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`window.__answer()`))
			rtcVideoSent(t, env, "sendonly")
		})
	}
}

// bravo's socket reconnects twice, and alpha opens a new connection each
// time. Both offers reach bravo before it has answered the first, which
// alpha gave up with the connection that made it. The answer to the second
// has to say so, or alpha drops it and the call stays down.
func TestRTCOnlyTheNewestOfferIsAnswered(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	for _, tab := range []context.Context{env.a, env.b} {
		rtcPollTrue(t, tab, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	}
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`(() => {
      const send = WebSocket.prototype.send, kept = [];
      WebSocket.prototype.send = function (s) { kept.push(() => send.call(this, s)); if (JSON.parse(s).type === 'offer') window.__offers += 1; };
      window.__offers = 0;
      window.__send = () => { WebSocket.prototype.send = send; kept.forEach((f) => f()); };
    })()`))
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`(() => {
      const P = RTCPeerConnection.prototype, take = P.setRemoteDescription;
      let got = 0, both;
      const wait = new Promise((r) => { both = r; });
      P.setRemoteDescription = function (d) { if (++got === 2) both(); return wait.then(() => take.call(this, d)); };
    })()`))
	for i := 1; i <= 2; i++ {
		if !env.room.kill("bravo") {
			t.Fatal("no bravo socket to kill")
		}
		rtcPollTrue(t, env.b, fmt.Sprintf(`window.__rtc.phases.filter((p) => p === 'hydrated').length === %d`, i+1), 20*time.Second)
		rtcPollTrue(t, env.a, fmt.Sprintf(`window.__offers === %d`, i), 10*time.Second)
	}
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__send()`))
	rtcPollTrue(t, env.a, `window.__room.send('chat', 'back') === 1`, 20*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanMsgs.includes('alpha:chat:back') && window.__room.send('chat', 'here') === 1`, 10*time.Second)
	rtcPollTrue(t, env.a, `window.__rtc.chanMsgs.includes('bravo:chat:here')`, 10*time.Second)
}

// A page loaded before a deploy runs an older module, whose answers do not
// say which offer they are for.
func TestRTCAnswerFromAnOlderModuleIsTaken(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`(() => {
      const send = WebSocket.prototype.send;
      WebSocket.prototype.send = function (s) {
        const f = JSON.parse(s);
        if (f.type === 'answer') window.__named = !!f.data.re, delete f.data.re;
        return send.call(this, JSON.stringify(f));
      };
    })()`))
	rtcAddVideo(t, env.a)
	rtcVideoSent(t, env, "sendonly")
	if got := rtcEval(t, env.b, `String(window.__named)`); got != "true" {
		t.Errorf("the answer named its offer before the test took that out: %s, want true", got)
	}
}

// rtcFarScript lets a test speak for bravo from alpha's tab. __far(i)
// opens a connection and leaves its offer in __said, with audio for an
// even i and video for an odd one, and a connection that took one of them
// refuses the other. __farAnswers has the last of them answer
// alpha's own offer, and __newAnswers a new one. They try again when
// Chrome hands out a connection that cannot make a description, as it
// does now and then on a busy machine. __replaced counts the connections
// alpha opened in place of another.
const rtcFarScript = `(() => {
  const peer = window.__room.peers.get('bravo'), send = WebSocket.prototype.send;
  let pc = peer.pc, far, mine;
  window.__replaced = 0;
  Object.defineProperty(peer, 'pc', { get: () => pc, set: (v) => { pc = v; window.__replaced += 1; } });
  WebSocket.prototype.send = function (s) { const f = JSON.parse(s); if (f.type === 'offer') mine = f.data.sdp; return send.call(this, s); };
  const say = async () => { await far.setLocalDescription(); window.__said = JSON.stringify({ sdp: far.localDescription }); };
  const open = async (build) => {
    for (let i = 0; i < 9; i++) {
      far = new RTCPeerConnection();
      try { await build(); return await say(); } catch (_) { far.close(); }
    }
  };
  const chat = () => far.createDataChannel('chat', { negotiated: true, id: 0 });
  window.__far = (i) => open(async () => {
    chat();
    await far.setLocalDescription(); // so that the data channel comes first
    far.addTransceiver(i % 2 ? 'video' : 'audio');
  });
  window.__farAnswers = async () => { await far.setRemoteDescription(mine); await say(); };
  window.__newAnswers = () => open(() => { chat(); return far.setRemoteDescription(mine); });
})()`

// rtcFarMakes runs one of rtcFarScript's functions and returns what it left
// in __said, as a signal of the given kind.
func rtcFarMakes(t *testing.T, env *rtcEnv, kind, call string) rtcInbound {
	t.Helper()
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__said = ''; `+call+`; void 0`))
	rtcPollTrue(t, env.a, `window.__said !== ''`, 10*time.Second)
	return rtcInbound{To: "alpha", Type: kind, Data: json.RawMessage(rtcEval(t, env.a, `window.__said`))}
}

// rtcFarSays sends alpha what rtcFarMakes returns, as bravo.
func rtcFarSays(t *testing.T, env *rtcEnv, kind, call string) {
	t.Helper()
	env.room.signal("bravo", rtcFarMakes(t, env, kind, call))
}

// rtcFillWindow has alpha refuse offers until a replacement waits, and
// returns the number of the offer that waits with it. alpha's connection
// took the offer before that one.
func rtcFillWindow(t *testing.T, env *rtcEnv) int {
	t.Helper()
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`WebSocket.prototype.send = () => {}`))
	// Pass the time in which Chrome's own broken connections were replaced.
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](rtcFarScript+`; window.__broken.pass()`))
	for i := range 12 {
		rtcFarSays(t, env, "offer", fmt.Sprintf(`window.__far(%d)`, i))
		rtcPollTrue(t, env.a, `window.__broken.held.length === 1 || `+rtcTookOffer, 10*time.Second)
		if rtcEval(t, env.a, `if (!`+rtcAlphaPC+`.remoteDescription) window.__broken.pass(); String(window.__broken.held.length)`) == "1" {
			return i
		}
	}
	t.Fatal("no replacement waits after 12 offers")
	return 0
}

const (
	rtcCandidate = `{"candidate":{"candidate":"candidate:1 1 udp 1 127.0.0.1 9 typ host","sdpMid":"0"}}`
	rtcAlphaPC   = `window.__room.peers.get('bravo').pc`
	// alpha's connection has taken, and answered, the offer in __said. They
	// are compared up to the o= line's number: Chrome adds the candidates
	// that come later.
	rtcTookOffer = `(((pc, o) => pc.signalingState === 'stable' && !!pc.remoteDescription && o(pc.remoteDescription) === o(JSON.parse(window.__said).sdp))(` + rtcAlphaPC + `, (d) => d.sdp.split(' ', 3).join()))`
)

// The far side sends two offers from one new connection, and alpha refuses
// the second. The first got no answer, so alpha has not negotiated with
// that connection and opens a new one for the second.
func TestRTCReplacesForTheNewestOffer(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`WebSocket.prototype.send = () => {}`))
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](rtcFarScript+`; (() => {
      const P = RTCPeerConnection.prototype, take = P.setRemoteDescription;
      let n = 0, both, first;
      const wait = new Promise((r) => { both = r; });
      P.setRemoteDescription = function (d) {
        n += 1;
        if (n === 1) return first = wait.then(() => take.call(this, d));
        if (n > 2) return take.call(this, d);
        both();
        return first.then(() => new Promise((_, no) => setTimeout(no, 100, new DOMException('refused', 'InvalidAccessError'))));
      };
    })()`))
	rtcFarSays(t, env, "offer", `window.__far(0)`)
	env.room.signal("bravo", rtcInbound{To: "alpha", Type: "offer", Data: json.RawMessage(rtcEval(t, env.a, `window.__said`))})
	rtcPollTrue(t, env.a, `window.__replaced > 0 && `+rtcTookOffer, 10*time.Second)
}

// A second offer arrives while alpha makes the answer to the first. alpha
// is the impolite side, but has no offer of its own out, so it takes it.
func TestRTCNewerOfferIsNoCollision(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`WebSocket.prototype.send = () => {}`))
	// The answer takes until the second offer is there. As in the browser,
	// each step waits for the one before it.
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](rtcFarScript+`; (() => {
      const P = RTCPeerConnection.prototype, local = P.setLocalDescription, remote = P.setRemoteDescription;
      let n = 0, both, last = Promise.resolve();
      const wait = new Promise((r) => { both = r; });
      const step = (f) => last = last.then(f, f);
      P.setRemoteDescription = function (d) { if (++n === 2) both(); return step(() => remote.call(this, d)); };
      P.setLocalDescription = function () {
        return this.signalingState === 'have-remote-offer' ? step(() => wait.then(() => local.call(this))) : local.call(this);
      };
    })()`))
	rtcFarSays(t, env, "offer", `window.__far(0)`)
	rtcPollTrue(t, env.a, rtcAlphaPC+`.signalingState === 'have-remote-offer'`, 10*time.Second)
	rtcFarSays(t, env, "offer", `window.__far(2)`)
	rtcPollTrue(t, env.a, rtcTookOffer, 10*time.Second)
}

// The answer to alpha's offer and two offers of far connections opened
// since arrive together. alpha's own offer is over with the answer, even
// while it is still being applied, so alpha takes the second offer too.
func TestRTCOffersBehindAnAnswerAreNoCollision(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`WebSocket.prototype.send = () => {}`))
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](rtcFarScript))
	rtcAddVideo(t, env.a)
	rtcPollTrue(t, env.a, rtcAlphaPC+`.signalingState === 'have-local-offer'`, 10*time.Second)
	// Video in the offers too, as in alpha's, so that alpha can take them.
	batch := []rtcInbound{
		rtcFarMakes(t, env, "answer", `window.__newAnswers()`),
		rtcFarMakes(t, env, "offer", `window.__far(1)`),
		rtcFarMakes(t, env, "offer", `window.__far(3)`),
		{To: "alpha", Type: "ice", Data: json.RawMessage(rtcCandidate)},
	}
	// The answer is applied once the candidate, the last of them, is there.
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`(() => {
      const P = RTCPeerConnection.prototype, take = P.setRemoteDescription, ice = P.addIceCandidate;
      let all, last = new Promise((r) => { all = r; });
      P.setRemoteDescription = function (d) { const f = () => take.call(this, d); return last = last.then(f, f); };
      P.addIceCandidate = function (c) { all(); return ice.call(this, c); };
    })()`))
	for _, in := range batch {
		env.room.signal("bravo", in)
	}
	rtcPollTrue(t, env.a, rtcTookOffer, 10*time.Second)
}

// alpha is the impolite side and waits for the answer to its second offer.
// The answer to the first is applied, so it ends no collision any more.
func TestRTCImpoliteSideIgnoresACollidingOffer(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
	rtcAddVideo(t, env.a)
	rtcVideoSent(t, env, "sendonly")
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`WebSocket.prototype.send = () => {}`))
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](rtcFarScript))
	rtcAddVideo(t, env.a)
	rtcPollTrue(t, env.a, rtcAlphaPC+`.signalingState === 'have-local-offer'`, 10*time.Second)
	offer := rtcFarMakes(t, env, "offer", `window.__far(1)`)
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`(() => {
      const P = RTCPeerConnection.prototype, take = P.setRemoteDescription, ice = P.addIceCandidate;
      window.__took = [];
      P.setRemoteDescription = function (d) { window.__took.push(d.type); return take.call(this, d); };
      P.addIceCandidate = function (c) { window.__took.push('ice'); return ice.call(this, c); };
    })()`))
	env.room.signal("bravo", offer)
	env.room.signal("bravo", rtcInbound{To: "alpha", Type: "ice", Data: json.RawMessage(rtcCandidate)})
	rtcPollTrue(t, env.a, `window.__took.includes('ice')`, 10*time.Second)
	if got := rtcEval(t, env.a, `window.__took.join()`); got != "ice" {
		t.Errorf("alpha took %s, want only the candidate behind the offer", got)
	}
}

// Three replacements in five seconds are made at once. The fourth waits
// for the five seconds to pass. It keeps the offer it waits with and the
// candidates behind it, and a newer offer takes the place of that one.
func TestRTCFourthReplacementWaits(t *testing.T) {
	t.Parallel()
	for name, meanwhile := range map[string]func(*testing.T, *rtcEnv, int){
		"nothing else comes": func(*testing.T, *rtcEnv, int) {},
		"alpha refuses a newer offer too": func(t *testing.T, env *rtcEnv, n int) {
			sets := rtcEval(t, env.a, `String(window.__broken.sets)`)
			rtcFarSays(t, env, "offer", fmt.Sprintf(`window.__far(%d)`, n+2))
			rtcPollTrue(t, env.a, `window.__broken.sets > `+sets, 10*time.Second)
			if got := rtcEval(t, env.a, `String(window.__broken.held.length)`); got != "1" {
				t.Errorf("%s replacements wait, want 1", got)
			}
		},
		// As the polite side alpha gets no answer to offers of its own
		// while bravo waits for one.
		"alpha is polite and offers too": func(t *testing.T, env *rtcEnv, _ int) {
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__room.peers.get('bravo').polite = false`))
			rtcOffersTooMany(t, env)
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := rtcSetup(t, "&hold=5000", "")
			meanwhile(t, env, rtcFillWindow(t, env))
			// The connection alpha still has takes the candidate, and the
			// next one takes it again.
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__ice = window.__broken.ice`))
			env.room.signal("bravo", rtcInbound{To: "alpha", Type: "ice", Data: json.RawMessage(rtcCandidate)})
			rtcPollTrue(t, env.a, `window.__broken.ice > window.__ice`, 10*time.Second)
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__ice = window.__broken.ice; window.__broken.pass()`))
			rtcPollTrue(t, env.a, `window.__broken.ice > window.__ice && `+rtcTookOffer, 10*time.Second)
		})
	}
}

// The replacement that waits would end the call if alpha's connection has
// agreed with the far side by the time its turn comes.
func TestRTCWaitingReplacementIsNotMade(t *testing.T) {
	t.Parallel()
	answered := func(call string) func(*testing.T, *rtcEnv, int) {
		return func(t *testing.T, env *rtcEnv, _ int) {
			rtcAddVideo(t, env.a)
			rtcPollTrue(t, env.a, rtcAlphaPC+`.signalingState === 'have-local-offer'`, 10*time.Second)
			rtcFarSays(t, env, "answer", call)
			rtcPollTrue(t, env.a, rtcAlphaPC+`.currentRemoteDescription.type === 'answer'`, 10*time.Second)
		}
	}
	for name, meanwhile := range map[string]func(*testing.T, *rtcEnv, int){
		"alpha takes a newer offer": func(t *testing.T, env *rtcEnv, n int) {
			rtcFarSays(t, env, "offer", fmt.Sprintf(`window.__far(%d)`, n+1))
			rtcPollTrue(t, env.a, rtcTookOffer, 10*time.Second)
		},
		"the far side answers alpha's offer":                       answered(`window.__farAnswers()`),
		"the far side answers alpha's offer from a new connection": answered(`window.__newAnswers()`),
		// The thirteenth offer in five seconds waits for a new connection.
		// Once those are over alpha may offer again on the one it has.
		"alpha made too many offers and may make them again": func(t *testing.T, env *rtcEnv, _ int) {
			rtcOffersTooMany(t, env)
		},
		// Taking it settles what the offers were for.
		"alpha made too many offers and takes one": func(t *testing.T, env *rtcEnv, n int) {
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__room.peers.get('bravo').polite = false; `+rtcOffers(13)))
			rtcPollTrue(t, env.a, rtcAlphaPC+`.signalingState === 'have-local-offer'`, 10*time.Second)
			rtcFarSays(t, env, "offer", fmt.Sprintf(`window.__far(%d)`, n+1))
			rtcPollTrue(t, env.a, rtcTookOffer, 10*time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := rtcSetup(t, "&hold=5000", "")
			meanwhile(t, env, rtcFillWindow(t, env))
			had := rtcEval(t, env.a, `String(window.__replaced)`)
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__broken.pass()`))
			time.Sleep(500 * time.Millisecond)
			if got := rtcEval(t, env.a, `String(window.__replaced)`); got != had {
				t.Errorf("alpha has opened %s connections, want the %s it had before", got, had)
			}
		})
	}
}

// A far side that leaves and joins again starts with new limits, so a
// replacement that waits must not hold on to its offer until its turn.
func TestRTCWaitingReplacementGoesWithThePeer(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t, "&hold=5000", "")
	rtcFillWindow(t, env)
	rtcEval(t, env.b, `window.__room.close(), ''`)
	rtcPollTrue(t, env.a, `window.__room.peers.size === 0`, 10*time.Second)
	if got := rtcEval(t, env.a, `String(window.__broken.held.length)`); got != "0" {
		t.Errorf("%s replacements wait after bravo left, want 0", got)
	}
}

// rtcOffers has alpha make n offers at once.
func rtcOffers(n int) string {
	return fmt.Sprintf(`((pc) => { for (let i = 0; i < %d; i++) pc.onnegotiationneeded(); })(`, n) + rtcAlphaPC + `)`
}

// rtcOffersTooMany has alpha make thirteen offers, one too many for five
// seconds, which sets the timer of a replacement. Then the five seconds are
// over and alpha makes one more offer, which it may.
func rtcOffersTooMany(t *testing.T, env *rtcEnv) {
	t.Helper()
	sets := rtcEval(t, env.a, `String(window.__broken.sets)`)
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](rtcOffers(13)))
	if got := rtcEval(t, env.a, `String(window.__broken.sets - `+sets+`)`); got != "1" {
		t.Errorf("%s timers set, want 1", got)
	}
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`((now) => { Date.now = () => now; })(Date.now() + 6000); `+rtcOffers(1)))
	rtcPollTrue(t, env.a, rtcAlphaPC+`.signalingState === 'have-local-offer'`, 10*time.Second)
}

// A far side that refuses the data channel in every answer makes alpha
// offer over and over. The connections alpha opens to leave that loop
// count towards the limits.
func TestRTCTooManyOffersWaitTheirTurn(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t, "&hold=5000", "")
	rtcFillWindow(t, env)
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__had = window.__replaced; `+rtcOffers(13)))
	time.Sleep(200 * time.Millisecond)
	if got := rtcEval(t, env.a, `window.__broken.held.length + ' waits, ' + (window.__replaced - window.__had) + ' opened'`); got != "1 waits, 0 opened" {
		t.Errorf("%s, want 1 waits, 0 opened", got)
	}
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__broken.pass()`))
	rtcPollTrue(t, env.a, `window.__replaced > window.__had`, 10*time.Second)
}
