package runtime

import (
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

// bravo is slow to answer alpha's offer, and an answer to an earlier offer
// from the same connection comes first. alpha's connection would take it
// and then refuse the right one, so the video would never be sent.
func TestRTCAnswerToAnotherOfferIsDropped(t *testing.T) {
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
      window.__video = (direction) => { window.__room.peers.get('bravo').pc.getTransceivers()[0].direction = direction; };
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
	rtcPollTrue(t, env.a, `window.__room.peers.get('bravo').pc.signalingState === 'have-local-offer'`, 10*time.Second)
	env.room.signal("bravo", rtcInbound{To: "alpha", Type: "answer", Data: json.RawMessage(rtcEval(t, env.a, `window.__answers[1]`))})
	rtcPollTrue(t, env.a, `window.__answers.length === 3`, 10*time.Second)
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`window.__answer()`))
	rtcVideoSent(t, env, "sendonly")
}

// A page loaded before a deploy runs an older module, whose answers do not
// say which offer they are for.
func TestRTCAnswerFromAnOlderModuleIsTaken(t *testing.T) {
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
// opens a connection and leaves its offer in __said; the video comes first
// for an even i and last for an odd one, and a connection that took one
// order refuses the other. __farAnswers has the last of them answer
// alpha's own offer. __replaced counts the connections alpha opened in
// place of another.
const rtcFarScript = `(() => {
  const peer = window.__room.peers.get('bravo'), send = WebSocket.prototype.send;
  let pc = peer.pc, far, mine;
  window.__replaced = 0;
  Object.defineProperty(peer, 'pc', { get: () => pc, set: (v) => { pc = v; window.__replaced += 1; } });
  WebSocket.prototype.send = function (s) { const f = JSON.parse(s); if (f.type === 'offer') mine = f.data.sdp; return send.call(this, s); };
  const say = async () => { await far.setLocalDescription(); window.__said = JSON.stringify({ sdp: far.localDescription }); };
  window.__far = async (i) => {
    far = new RTCPeerConnection();
    if (i % 2 === 0) far.addTransceiver('video');
    far.createDataChannel('chat', { negotiated: true, id: 0 });
    if (i % 2) { await far.setLocalDescription(); far.addTransceiver('video'); }
    await say();
  };
  window.__farAnswers = async () => { await far.setRemoteDescription(mine); await say(); };
})()`

// rtcFarSays runs one of rtcFarScript's functions and sends alpha what it
// left in __said, as bravo.
func rtcFarSays(t *testing.T, env *rtcEnv, kind, call string) {
	t.Helper()
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__said = ''; `+call+`; void 0`))
	rtcPollTrue(t, env.a, `window.__said !== ''`, 10*time.Second)
	env.room.signal("bravo", rtcInbound{To: "alpha", Type: kind, Data: json.RawMessage(rtcEval(t, env.a, `window.__said`))})
}

// Three replacements in five seconds are made at once. The fourth waits
// for the five seconds to pass, and is not made when alpha's connection
// has agreed with the far side by then. However many offers alpha refuses
// while it waits, one timer runs, which keeps one offer.
func TestRTCFourthReplacementWaits(t *testing.T) {
	const pc = `window.__room.peers.get('bravo').pc`
	for name, tc := range map[string]struct {
		meanwhile func(*testing.T, *rtcEnv)
		want      string
	}{
		"nothing else comes": {want: "4", meanwhile: func(*testing.T, *rtcEnv) {}},
		"alpha refuses a newer offer too": {want: "4", meanwhile: func(t *testing.T, env *rtcEnv) {
			rtcFarSays(t, env, "offer", `window.__far(5)`)
			rtcPollTrue(t, env.a, `window.__broken.sets === 2`, 10*time.Second)
			if got := rtcEval(t, env.a, `String(window.__broken.held.length)`); got != "1" {
				t.Errorf("%s replacements wait, want 1", got)
			}
		}},
		"alpha takes a newer offer": {want: "3", meanwhile: func(t *testing.T, env *rtcEnv) {
			rtcFarSays(t, env, "offer", `window.__far(4)`)
			rtcPollTrue(t, env.a, pc+`.remoteDescription.sdp === JSON.parse(window.__said).sdp.sdp && `+pc+`.signalingState === 'stable'`, 10*time.Second)
		}},
		"the far side answers alpha's offer": {want: "3", meanwhile: func(t *testing.T, env *rtcEnv) {
			rtcAddVideo(t, env.a)
			rtcPollTrue(t, env.a, pc+`.signalingState === 'have-local-offer'`, 10*time.Second)
			rtcFarSays(t, env, "answer", `window.__farAnswers()`)
			rtcPollTrue(t, env.a, pc+`.currentRemoteDescription.type === 'answer'`, 10*time.Second)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			env := rtcSetup(t, "&hold=5000", "")
			rtcPollTrue(t, env.a, `window.__rtc.chanOpen.length === 1`, 20*time.Second)
			rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`WebSocket.prototype.send = () => {}`))
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](rtcFarScript))
			for i := range 3 {
				rtcFarSays(t, env, "offer", fmt.Sprintf(`window.__far(%d)`, i))
				rtcPollTrue(t, env.a, fmt.Sprintf(`window.__replaced === %d && `, i+1)+pc+`.signalingState === 'stable' && !!`+pc+`.remoteDescription`, 10*time.Second)
			}
			rtcFarSays(t, env, "offer", `window.__far(3)`)
			rtcPollTrue(t, env.a, `window.__broken.held.length === 1`, 10*time.Second)
			tc.meanwhile(t, env)
			rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__broken.pass()`))
			time.Sleep(500 * time.Millisecond)
			if got := rtcEval(t, env.a, `String(window.__replaced)`); got != tc.want {
				t.Errorf("%s replacements, want %s", got, tc.want)
			}
		})
	}
}
