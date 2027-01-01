package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/heapprofiler"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A test double of the rtc server package (battery/rtc, out of bounds for core-ui): one room, N peers, the wire.

// rtcPlantedReason is the close-reason secret the no-logging test
// plants on the wire.
const rtcPlantedReason = "PLANTED-CLOSE-REASON-7f3a"

// rtcPeerInfo is a room member as the module sees it.
type rtcPeerInfo struct {
	ID     string          `json:"id"`
	Order  int64           `json:"order"`
	Status json.RawMessage `json:"status,omitempty"`
}

// rtcICEServer is one RTCIceServer entry of the snapshot.
type rtcICEServer struct {
	URLs []string `json:"urls"`
}

// rtcSnapshot is the hydration payload: self, the other peers, and
// this peer's ICE list (empty in the test).
type rtcSnapshot struct {
	Room       string         `json:"room"`
	Self       rtcPeerInfo    `json:"self"`
	Peers      []rtcPeerInfo  `json:"peers"`
	ICEServers []rtcICEServer `json:"iceServers"`
}

// rtcEvent is the pre-filter event published to the channel.
type rtcEvent struct {
	Kind   string          // join | leave | status | signal
	Info   rtcPeerInfo     // join/leave/status subject
	Status json.RawMessage // status document
	From   string          // signal sender
	To     string          // signal recipient
	Type   string          // offer | answer | ice
	Data   json.RawMessage // opaque signal payload
	ICE    []rtcICEServer  // iceServers: the refreshed list for To
}

type rtcICEPayload struct {
	ICEServers []rtcICEServer `json:"iceServers"`
}

type rtcLeavePayload struct {
	ID string `json:"id"`
}

type rtcStatusPayload struct {
	ID     string          `json:"id"`
	Status json.RawMessage `json:"status"`
}

type rtcSignalPayload struct {
	From string          `json:"from"`
	To   string          `json:"to"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// rtcInbound is what a page may send on its socket.
type rtcInbound struct {
	Kind string          `json:"kind"` // signal | status
	To   string          `json:"to"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type rtcTestPeer struct {
	conn   *stream.WebSocketConn
	order  int64
	status json.RawMessage
}

// rtcRoom is one room: its members and its StateChannel.
type rtcRoom struct {
	mu    sync.Mutex
	seq   uint64
	peers map[string]*rtcTestPeer
	ch    *stream.StateChannel[string, rtcSnapshot, rtcEvent]
	// Test levers. rot counts connects per ?peer= so ?rotate=1 mints a fresh id each time (the battery does this when.
	rot       map[string]int
	crossHeld map[string]rtcInbound
	offered   map[string]bool
}

// holdForCrossing parks a peer's first offer until another peer's first offer passes through.
func (room *rtcRoom) holdForCrossing(id string, in rtcInbound) bool {
	room.mu.Lock()
	defer room.mu.Unlock()
	for other := range room.offered {
		if other != id {
			return false
		}
	}
	room.crossHeld[id] = in
	return true
}

// releaseCrossed records that from's first offer went through and
// relays every other peer's parked offer right behind it.
func (room *rtcRoom) releaseCrossed(from string) {
	room.mu.Lock()
	room.offered[from] = true
	type held struct {
		id string
		in rtcInbound
	}
	var rel []held
	for id, in := range room.crossHeld {
		if id != from {
			rel = append(rel, held{id, in})
			delete(room.crossHeld, id)
		}
	}
	room.mu.Unlock()
	for _, h := range rel {
		room.signal(h.id, h.in)
	}
}

// rtcSource adapts the room to stream.SnapshotSource.
type rtcSource struct {
	room *rtcRoom
}

func (s rtcSource) SnapshotFor(id string) (rtcSnapshot, uint64) {
	r := s.room
	r.mu.Lock()
	defer r.mu.Unlock()
	snap := rtcSnapshot{Room: "rtc-e2e", Peers: []rtcPeerInfo{}, ICEServers: []rtcICEServer{}}
	if p, ok := r.peers[id]; ok {
		snap.Self = rtcPeerInfo{ID: id, Order: p.order, Status: p.status}
	}
	for pid, p := range r.peers {
		if pid == id {
			continue
		}
		snap.Peers = append(snap.Peers, rtcPeerInfo{ID: pid, Order: p.order, Status: p.status})
	}
	return snap, r.seq
}

func (s rtcSource) FilterEvent(role string, ev rtcEvent) (any, bool) {
	switch ev.Kind {
	case "join":
		if ev.Info.ID == role {
			return nil, false
		}
		return ev.Info, true
	case "leave":
		if ev.Info.ID == role {
			return nil, false
		}
		return rtcLeavePayload{ID: ev.Info.ID}, true
	case "status":
		if ev.Info.ID == role {
			return nil, false
		}
		return rtcStatusPayload{ID: ev.Info.ID, Status: ev.Status}, true
	case "signal":
		if ev.To != role {
			return nil, false
		}
		return rtcSignalPayload{From: ev.From, To: ev.To, Type: ev.Type, Data: ev.Data}, true
	case "iceServers":
		if ev.To != role {
			return nil, false
		}
		return rtcICEPayload{ICEServers: ev.ICE}, true
	}
	return nil, false
}

// pushICE publishes a refreshed ICE list to one peer, the battery's
// half-TTL TURN credential push.
func (room *rtcRoom) pushICE(id string, urls []string) bool {
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.peers[id] == nil {
		return false
	}
	room.seq++
	room.ch.Publish("iceServers", rtcEvent{Kind: "iceServers", To: id, ICE: []rtcICEServer{{URLs: urls}}})
	return true
}

func newRTCRoom() *rtcRoom {
	room := &rtcRoom{peers: map[string]*rtcTestPeer{}, rot: map[string]int{}, crossHeld: map[string]rtcInbound{}, offered: map[string]bool{}}
	room.ch = stream.NewStateChannel(rtcSource{room: room})
	go room.ch.Run()
	return room
}

func (room *rtcRoom) stop() { room.ch.Stop() }

// join registers the socket as member id, replacing any previous socket with the same id (a reconnecting tab): the.
func (room *rtcRoom) join(id string, conn *stream.WebSocketConn) {
	room.mu.Lock()
	old := room.peers[id]
	if old != nil {
		delete(room.peers, id)
		room.seq++
		room.ch.Publish("leave", rtcEvent{Kind: "leave", Info: rtcPeerInfo{ID: id, Order: old.order}})
	}
	p := &rtcTestPeer{conn: conn, order: time.Now().UnixNano()}
	room.peers[id] = p
	room.seq++
	room.ch.Publish("join", rtcEvent{Kind: "join", Info: rtcPeerInfo{ID: id, Order: p.order}})
	room.mu.Unlock()
	if old != nil {
		// Outside the lock. The old socket's drop() is a no-op: the
		// map already points at the new socket.
		_ = old.conn.Close()
	}
}

// drop removes a member and publishes the leave.
func (room *rtcRoom) drop(id string, conn *stream.WebSocketConn) {
	room.mu.Lock()
	p := room.peers[id]
	if p == nil || p.conn != conn {
		room.mu.Unlock()
		return
	}
	delete(room.peers, id)
	room.seq++
	room.ch.Publish("leave", rtcEvent{Kind: "leave", Info: rtcPeerInfo{ID: id, Order: p.order}})
	room.mu.Unlock()
}

// signal relays one frame from `from` to a current member that is not
// the sender. The payload is never parsed.
func (room *rtcRoom) signal(from string, in rtcInbound) {
	room.mu.Lock()
	defer room.mu.Unlock()
	if in.To == "" || in.To == from || room.peers[in.To] == nil {
		return
	}
	switch in.Type {
	case "offer", "answer", "ice":
	default:
		return
	}
	// Room for an offer of any size: twelve tracks make one of about 50 KB,
	// and a relay that dropped it would look like a call that hangs.
	// battery/rtc tests the server's own limit.
	if len(in.Data) > 1<<20 {
		return
	}
	room.seq++
	room.ch.Publish("signal", rtcEvent{Kind: "signal", From: from, To: in.To, Type: in.Type, Data: in.Data})
}

// setStatus stores a peer's status document and broadcasts it.
func (room *rtcRoom) setStatus(id string, data json.RawMessage) {
	if len(data) == 0 || len(data) > 1024 || data[0] != '{' {
		return // must be a JSON object within the cap
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	p := room.peers[id]
	if p == nil {
		return
	}
	p.status = append(json.RawMessage(nil), data...)
	room.seq++
	room.ch.Publish("status", rtcEvent{Kind: "status", Info: rtcPeerInfo{ID: id, Order: p.order}, Status: p.status})
}

// kill closes the peer's socket server-side, the revocation shape;
// the OnClose path publishes the leave.
func (room *rtcRoom) kill(id string) bool {
	room.mu.Lock()
	p := room.peers[id]
	room.mu.Unlock()
	if p == nil {
		return false
	}
	_ = p.conn.Close()
	return true
}

type rtcPeerRelay struct {
	room       *rtcRoom
	id         string
	holdMs     int
	held       bool
	pair       bool
	heldAnswer *rtcInbound
	cross      bool
	crossed    bool
}

func (p *rtcPeerRelay) handleSignal(in rtcInbound) {
	if in.Type == "offer" && p.holdMs > 0 && !p.held {
		p.held = true
		time.AfterFunc(time.Duration(p.holdMs)*time.Millisecond, func() { p.room.signal(p.id, in) })
		return
	}
	if p.pair && in.Type == "answer" && p.heldAnswer == nil {
		cp := in
		p.heldAnswer = &cp
		return
	}
	if p.pair && in.Type == "offer" && p.heldAnswer != nil {
		p.room.signal(p.id, *p.heldAnswer)
		p.pair = false
	}
	if in.Type == "offer" && p.cross && !p.crossed {
		p.crossed = true
		if p.room.holdForCrossing(p.id, in) {
			return
		}
	}
	p.room.signal(p.id, in)
	if in.Type == "offer" {
		p.room.releaseCrossed(p.id)
	}
}

// serveWS is the room endpoint: upgrade, join, hydrate through the channel, then relay signaling and status.
func (room *rtcRoom) serveWS(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("peer")
	if id == "" || len(id) > 64 {
		http.Error(w, "bad peer", http.StatusBadRequest)
		return
	}
	if r.URL.Query().Get("rotate") == "1" {
		room.mu.Lock()
		room.rot[id]++
		id = id + "-" + strconv.Itoa(room.rot[id])
		room.mu.Unlock()
	}
	var conn *stream.WebSocketConn
	conn, err := stream.Upgrade(w, r, stream.WSConfig{
		ConnectionID: id,
		ReadLimit:    64 << 10,
		OnClose:      func() { room.drop(id, conn) },
	})
	if err != nil {
		return
	}
	if st, _ := strconv.Atoi(r.URL.Query().Get("refuse")); st > 0 {
		_ = conn.CloseWithStatus(uint16(4000+st), "refused")
		return
	}
	room.join(id, conn)
	room.ch.Connect(id, conn)
	defer conn.Close()
	hold, _ := strconv.Atoi(r.URL.Query().Get("holdOffer"))
	relay := &rtcPeerRelay{
		room:   room,
		id:     id,
		holdMs: hold,
		pair:   r.URL.Query().Get("pairAnswer") == "1",
		cross:  r.URL.Query().Get("crossOffer") == "1",
	}
	for {
		data, rerr := conn.Read()
		if rerr != nil {
			return
		}
		var in rtcInbound
		if json.Unmarshal(data, &in) != nil {
			continue
		}
		in.Data = append(json.RawMessage(nil), in.Data...)
		switch in.Kind {
		case "signal":
			relay.handleSignal(in)
		case "status":
			room.setStatus(id, in.Data)
		}
	}
}

// rtcModulePage serves the runtime, the ws and rtc demand modules, and
// the page script. Same shape as wsTestPage, plus the rtc module route.
func rtcModulePage(t *testing.T, mux *http.ServeMux, script string) string {
	t.Helper()
	mountCoreJS(t, mux)
	for _, name := range []string{"ws", "rtc"} {
		mod, ok := Module(name)
		if !ok {
			t.Fatalf("%s module not embedded", name)
		}
		mux.HandleFunc("/__gofastr/runtime/"+name+".js", func(w http.ResponseWriter, _ *http.Request) {
			writeJS(w, mod)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head></head><body><span id="ready">ready</span>`+
			`<script src="/__gofastr/runtime.js"></script><script>`+script+`</script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// rtcPageScript is the instrumentation both tabs load.
const rtcPageScript = wsConsoleTap + rtcBrokenScript + `
(() => {
  const qp = new URLSearchParams(location.search);
  const peer = qp.get('peer');
  // ?channels= overrides the 'chat' default: absent means ['chat'],
  // empty means none, a comma list is taken verbatim. A 'label!'
  // entry asks for an unreliable, unordered channel (the object form
  // of the module's channels option).
  const chans = (qp.get('channels') === null ? 'chat' : qp.get('channels')).split(',').filter(Boolean)
    .map((c) => (c.endsWith('!') ? { label: c.slice(0, -1), ordered: false, maxRetransmits: 0 } : c));
  const R = window.__rtc = {
    peer: peer,
    phases: [],
    joined: [],
    leaves: [],
    states: [],
    chanOpen: [],
    chanMsgs: [],
    statuses: [],
    tracks: [],
    offers: 0,
    cfgs: [],
  };
  // ICE lists the module applies to a live pc (setConfiguration), as
  // comma-joined URLs; no credentials are recorded.
  const origCfg = RTCPeerConnection.prototype.setConfiguration;
  RTCPeerConnection.prototype.setConfiguration = function (cfg) {
    R.cfgs.push(((cfg && cfg.iceServers) || []).map((s) => [].concat(s.urls).join(',')).join(','));
    return origCfg.call(this, cfg);
  };
  // Offers sent by THIS tab: the module's offer path calls
  // setLocalDescription() with no argument, which Chrome resolves
  // with undefined; the pc's own localDescription carries the type
  // the call produced ('offer' vs 'answer').
  const orig = RTCPeerConnection.prototype.setLocalDescription;
  RTCPeerConnection.prototype.setLocalDescription = function (...args) {
    return orig.apply(this, args).then((d) => {
      if (this.localDescription && this.localDescription.type === 'offer') R.offers += 1;
      return d;
    });
  };
  __gofastr.loadModule('rtc').then(() => {
    const fwd = ['holdOffer', 'pairAnswer', 'refuse', 'crossOffer', 'rotate'].map((k) => (qp.get(k) ? '&' + k + '=' + encodeURIComponent(qp.get(k)) : '')).join('');
    R.room = __gofastr.connectRoom('ws://' + location.host + '/ws?peer=' + encodeURIComponent(peer) + fwd, {
      channels: chans,
      rtc: qp.get('relay') ? { iceTransportPolicy: 'relay' } : {},
      onPhase: (p) => { R.phases.push(p); },
      onSnapshot: (s) => { R.selfId = s.self && s.self.id; R.snapStatus = s.self && s.self.status; R.snapshotPeers = Array.from(s.peers.keys()); },
      onPeer: (p) => { R.joined.push({ id: p.id, polite: !!p.polite }); },
      onPeerLeave: (p) => { R.leaves.push(p.id); },
      onPeerState: (p, st) => { R.states.push(p.id + ':' + st); },
      onTrack: (p) => { R.tracks.push(p.id); },
      onChannel: (p, ch) => { R.chanOpen.push(p.id + ':' + ch.label + ':' + (ch.ordered ? 'ordered' : 'unordered') + ':' + String(ch.maxRetransmits)); },
      onMessage: (p, ch, ev) => {
        const d = ev.data;
        const shape = d instanceof ArrayBuffer ? 'bin:' + d.byteLength : (typeof Blob !== 'undefined' && d instanceof Blob) ? 'blob:' + d.size : String(d);
        R.chanMsgs.push(p.id + ':' + ch.label + ':' + shape);
      },
      onStatus: (p, st) => { R.statuses.push({ id: p.id, status: st }); },
    });
    window.__room = R.room;
    R.booted = true;
  }).catch((e) => { R.moduleFailed = String(e && e.message || e); });
})();
`

// rtcTab opens one tab of the browser at url and returns its context.
func rtcTab(t *testing.T, browser context.Context, url string) context.Context {
	t.Helper()
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	if err := chromedp.Do(ctx, chromedptest.Send(page.BringToFront, cdp.Empty{}), chromedp.Navigate(url), chromedp.WaitVisible(chromedp.ID(`ready`))); err != nil {
		t.Fatalf("tab %s: %v", url, err)
	}
	return ctx
}

// rtcFront brings the tab to front, then runs the actions: two tabs on
// one browser must never be driven concurrently (chromedp CI notes).
func rtcFront(t *testing.T, ctx context.Context, acts ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	all := append([]chromedp.Action[chromedp.Void]{chromedptest.Send(page.BringToFront, cdp.Empty{})}, acts...)
	chromedptest.MustDof(t, ctx, "chromedp", all...)
}

// rtcEval evaluates an expression that yields a string.
func rtcEval(t *testing.T, ctx context.Context, expr string) string {
	t.Helper()
	var got string
	rtcFront(t, ctx, chromedptest.EvalInto(expr, &got))
	return got
}

// rtcPollTrue polls a boolean expression until it is true.
func rtcPollTrue(t *testing.T, ctx context.Context, expr string, timeout time.Duration) {
	t.Helper()
	rtcFront(t, ctx, chromedp.Poll[chromedp.Void](expr,
		chromedp.WithPollingTimeout(timeout), chromedp.WithPollingInterval(200*time.Millisecond)))
}

// rtcEnv is one test's room, server, and two tabs.
type rtcEnv struct {
	room *rtcRoom
	a    context.Context
	b    context.Context
}

// rtcSetup boots the room server, the page server, one browser, and two tabs (alpha joins first, bravo second), and.
func rtcSetup(t *testing.T, query ...string) *rtcEnv {
	t.Helper()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	room := newRTCRoom()
	t.Cleanup(room.stop)
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/ws", room.serveWS)
	// /resnap?peer=X queues a second snapshot on X's live socket: the same sequence again, which the reducer must refuse.
	mux.HandleFunc("/resnap", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("peer")
		room.mu.Lock()
		p := room.peers[id]
		room.mu.Unlock()
		if p == nil {
			http.Error(w, "no such peer", http.StatusNotFound)
			return
		}
		room.ch.Connect(id, p.conn)
		w.WriteHeader(http.StatusNoContent)
	})
	// /push-ice?peer=X&url=U sends X a refreshed ICE list holding U.
	mux.HandleFunc("/push-ice", func(w http.ResponseWriter, r *http.Request) {
		if !room.pushICE(r.URL.Query().Get("peer"), []string{r.URL.Query().Get("url")}) {
			http.Error(w, "no such peer", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/kill-reason", func(w http.ResponseWriter, r *http.Request) {
		conn, err := wsHandshake(w, r)
		if err != nil {
			return
		}
		_, _ = conn.Write(wsCloseReason(4000, rtcPlantedReason))
		_ = conn.Close()
	})
	base := rtcModulePage(t, mux, rtcPageScript)
	// Fake media flags (a camera device and a fake grant UI, the same pair the remote-assist browser test uses).
	browser := chromedptest.Context(t,
		chromedptest.Timeout(300*time.Second),
		chromedptest.WindowSize(1280, 800),
		chromedptest.AllocatorOptions(
			chromedp.Flag("use-fake-device-for-media-stream", true),
			chromedp.Flag("use-fake-ui-for-media-stream", true),
			chromedp.Flag("disable-features", "WebRtcHideLocalIpsWithMdns"),
		),
	)
	qa, qb := "", ""
	if len(query) > 0 {
		qa = query[0]
	}
	if len(query) > 1 {
		qb = query[1]
	}
	a := rtcTab(t, browser, base+"/?peer=alpha"+qa)
	b := rtcTab(t, browser, base+"/?peer=bravo"+qb)
	rtcPollTrue(t, a, `!!(window.__rtc && window.__rtc.booted === true && !window.__rtc.moduleFailed)`, 10*time.Second)
	rtcPollTrue(t, b, `!!(window.__rtc && window.__rtc.booted === true && !window.__rtc.moduleFailed)`, 10*time.Second)
	return &rtcEnv{room: room, a: a, b: b}
}

// Both tabs hydrate, see exactly each other, and derive complementary politeness from the join order: bravo joined.
func TestRTCPeersSeeEachOther(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)

	rtcPollTrue(t, env.a, `!!(window.__room && window.__room.status.phase === 'hydrated' && window.__room.peers.size === 1 && window.__room.self && window.__room.self.id === 'alpha' && window.__rtc.selfId === 'alpha')`, 10*time.Second)
	rtcPollTrue(t, env.b, `!!(window.__room && window.__room.status.phase === 'hydrated' && window.__room.peers.size === 1 && window.__room.self && window.__room.self.id === 'bravo' && window.__rtc.selfId === 'bravo')`, 10*time.Second)

	if got := rtcEval(t, env.a, `JSON.stringify(Array.from(window.__room.peers.values()).map((p) => [p.id, p.polite]))`); got != `[["bravo",true]]` {
		t.Fatalf("tab A peers = %s, want bravo with polite=true (greater order is polite)", got)
	}
	if got := rtcEval(t, env.b, `JSON.stringify(Array.from(window.__room.peers.values()).map((p) => [p.id, p.polite]))`); got != `[["alpha",false]]` {
		t.Fatalf("tab B peers = %s, want alpha with polite=false (the flags must be complementary)", got)
	}
	if got := rtcEval(t, env.a, `JSON.stringify(window.__rtc.joined)`); !strings.Contains(got, `{"id":"bravo","polite":true}`) {
		t.Fatalf("tab A onPeer records = %s, want bravo as the polite peer", got)
	}
	if got := rtcEval(t, env.b, `JSON.stringify(window.__rtc.joined)`); !strings.Contains(got, `{"id":"alpha","polite":false}`) {
		t.Fatalf("tab B onPeer records = %s, want alpha as the impolite peer", got)
	}
}

// Tab A shares the fake camera; tab B receives the track and both peer
// connections reach connected.
func TestRTCMediaConnects(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)

	rtcPollTrue(t, env.a, `!!(window.__room && window.__room.peers.size === 1)`, 10*time.Second)
	rtcPollTrue(t, env.b, `!!(window.__room && window.__room.peers.size === 1)`, 10*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`navigator.mediaDevices.getUserMedia({ video: true, audio: false }).then((s) => {
      window.__stream = s;
      window.__room.addTrack(s.getVideoTracks()[0], s);
      window.__added = true;
    }, (e) => { window.__mediaErr = String(e); })`))
	rtcPollTrue(t, env.a, `!!(window.__added === true || window.__mediaErr)`, 15*time.Second)
	if e := rtcEval(t, env.a, `String(window.__mediaErr || '')`); e != "" {
		t.Fatalf("getUserMedia failed on tab A: %s", e)
	}

	rtcPollTrue(t, env.a, `window.__rtc.states.indexOf('bravo:connected') >= 0`, 15*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.states.indexOf('alpha:connected') >= 0 && window.__rtc.tracks.indexOf('alpha') >= 0`, 15*time.Second)
}

// The negotiated 'chat' channel opens on both sides and carries
// messages both directions; send reports how many channels it used.
func TestRTCChannelRoundTrip(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)

	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.some((c) => c.startsWith('bravo:chat:'))`, 15*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.some((c) => c.startsWith('alpha:chat:'))`, 15*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__sent = window.__room.send('chat', 'a2b')`))
	rtcPollTrue(t, env.b, `window.__rtc.chanMsgs.indexOf('alpha:chat:a2b') >= 0`, 10*time.Second)
	if got := rtcEval(t, env.a, `String(window.__sent)`); got != "1" {
		t.Fatalf("send on tab A returned %s, want 1 open channel", got)
	}

	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`window.__sent = window.__room.send('chat', 'b2a')`))
	rtcPollTrue(t, env.a, `window.__rtc.chanMsgs.indexOf('bravo:chat:b2a') >= 0`, 10*time.Second)
	if got := rtcEval(t, env.b, `String(window.__sent)`); got != "1" {
		t.Fatalf("send on tab B returned %s, want 1 open channel", got)
	}
}

// A status document set on A arrives on B as the same object.
func TestRTCStatusPropagates(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)

	rtcPollTrue(t, env.a, `!!(window.__room && window.__room.peers.size === 1)`, 10*time.Second)
	rtcPollTrue(t, env.b, `!!(window.__room && window.__room.peers.size === 1)`, 10*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__room.setStatus({ muted: true })`))
	rtcPollTrue(t, env.b, `window.__rtc.statuses.length > 0`, 10*time.Second)
	if got := rtcEval(t, env.b, `JSON.stringify(window.__rtc.statuses[window.__rtc.statuses.length - 1])`); got != `{"id":"alpha","status":{"muted":true}}` {
		t.Fatalf("tab B last status = %s, want the exact document tab A set", got)
	}
}

// The server kills A's socket; A reconnects in a new generation, rehydrates, and KEEPS its connected peer.
func TestRTCReconnectKeepsConnectedPeer(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)

	// ICE is up on both sides through the negotiated channel.
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.some((c) => c.startsWith('bravo:chat:'))`, 15*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.some((c) => c.startsWith('alpha:chat:'))`, 15*time.Second)

	// Baseline before the kill: the pc object and the offer count.
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__pcB = window.__room.peers.get('bravo').pc;
      window.__offers0 = window.__rtc.offers;
      window.__gen0 = window.__room.status.generation;`))

	if !env.room.kill("alpha") {
		t.Fatal("no alpha socket to kill")
	}

	rtcPollTrue(t, env.a, `!!(window.__room && window.__room.status.generation >= window.__gen0 + 1 && window.__room.status.phase === 'hydrated')`, 20*time.Second)
	rtcPollTrue(t, env.a, `!!(window.__room.peers.get('bravo') && window.__room.peers.get('bravo').pc === window.__pcB && window.__room.peers.get('bravo').state === 'connected')`, 15*time.Second)
	if got := rtcEval(t, env.a, `String(window.__rtc.offers - window.__offers0)`); got != "0" {
		t.Fatalf("tab A sent %s offers after the reconnect, want 0 (a kept connected pc must not renegotiate)", got)
	}
	rtcPollTrue(t, env.b, `!!(window.__room.peers.get('alpha') && window.__room.peers.get('alpha').state === 'connected')`, 15*time.Second)

	// B rebuilt its pc, so its offer restarted ICE and DTLS on A's kept pc and closed A's old channel objects.
	rtcPollTrue(t, env.a, `!!(window.__room.peers.get('bravo').channels.chat && window.__room.peers.get('bravo').channels.chat.readyState === 'open')`, 15*time.Second)
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`window.__room.send('chat', 'after-reconnect-b2a')`))
	rtcPollTrue(t, env.a, `window.__rtc.chanMsgs.indexOf('bravo:chat:after-reconnect-b2a') >= 0`, 10*time.Second)
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__sent = window.__room.send('chat', 'after-reconnect-a2b')`))
	rtcPollTrue(t, env.b, `window.__rtc.chanMsgs.indexOf('alpha:chat:after-reconnect-a2b') >= 0`, 10*time.Second)
	if got := rtcEval(t, env.a, `String(window.__sent)`); got != "1" {
		t.Fatalf("send after reconnect returned %s, want 1 open channel", got)
	}
}

// B closes its room; A sees the leave and its roster empties, and B's
// own phase lands on the stop class.
func TestRTCCloseRemovesPeer(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)

	rtcPollTrue(t, env.a, `!!(window.__room && window.__room.peers.size === 1)`, 10*time.Second)
	rtcPollTrue(t, env.b, `!!(window.__room && window.__room.peers.size === 1)`, 10*time.Second)

	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`window.__room.close()`))
	rtcPollTrue(t, env.a, `!!(window.__rtc.leaves.indexOf('bravo') >= 0 && window.__room.peers.size === 0)`, 10*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.phases.indexOf('closed:stop') >= 0`, 10*time.Second)
}

// Nothing sensitive reaches the console in either tab: no SDP (a=candidate, v=0), no credential, and not the planted.
func TestRTCNothingSensitiveLogged(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)

	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.some((c) => c.startsWith('bravo:chat:'))`, 15*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.some((c) => c.startsWith('alpha:chat:'))`, 15*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`(() => {
      window.__rawReason = '';
      const k = new WebSocket('ws://' + location.host + '/kill-reason');
      k.onclose = (ev) => { window.__rawReason = ev.reason || '(none)'; };
    })()`))
	rtcPollTrue(t, env.a, `window.__rawReason.indexOf('PLANTED-CLOSE-REASON-7f3a') >= 0`, 10*time.Second)

	// Kill A's room socket too, so close and reconnect traffic flows
	// through the module before the console is read.
	env.room.kill("alpha")
	rtcPollTrue(t, env.a, `!!(window.__room && window.__room.status.generation >= 2 && window.__room.status.phase === 'hydrated')`, 20*time.Second)

	logsA := rtcEval(t, env.a, `JSON.stringify(window.__logs || [])`)
	logsB := rtcEval(t, env.b, `JSON.stringify(window.__logs || [])`)
	for _, sub := range []string{"a=candidate", "v=0", "credential", rtcPlantedReason} {
		if strings.Contains(logsA, sub) || strings.Contains(logsB, sub) {
			t.Fatalf("console tap recorded %q; SDP, candidates, credentials, and close reasons must never reach the log", sub)
		}
	}
}

// Both tabs add a fake camera track after the chat channel is open on both sides, back to back, so the second round.
func TestRTCRenegotiateBothSidesAtOnce(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)

	// The initial negotiation must be complete before both sides
	// renegotiate at once, so the glare is mid-call, not initial.
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.some((c) => c.startsWith('bravo:chat:'))`, 15*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.some((c) => c.startsWith('alpha:chat:'))`, 15*time.Second)

	for round := 1; round <= 2; round++ {
		for _, ctx := range []context.Context{env.a, env.b} {
			rtcFront(t, ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`navigator.mediaDevices.getUserMedia({ video: true, audio: false }).then((s) => {
      window.__room.addTrack(s.getVideoTracks()[0], s);
      window.__added%d = true;
    }, (e) => { window.__mediaErr = String(e); })`, round)))
		}
		for _, ctx := range []context.Context{env.a, env.b} {
			rtcPollTrue(t, ctx, fmt.Sprintf(`!!(window.__added%d === true || window.__mediaErr)`, round), 15*time.Second)
			if e := rtcEval(t, ctx, `String(window.__mediaErr || '')`); e != "" {
				t.Fatalf("round %d getUserMedia failed: %s", round, e)
			}
		}
	}

	rtcPollTrue(t, env.a, `window.__rtc.tracks.filter((id) => id === 'bravo').length >= 2`, 20*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.tracks.filter((id) => id === 'alpha').length >= 2`, 20*time.Second)
	rtcPollTrue(t, env.a, `window.__room.peers.get('bravo').state === 'connected'`, 20*time.Second)
	rtcPollTrue(t, env.b, `window.__room.peers.get('alpha').state === 'connected'`, 20*time.Second)
}

// A silent older peer and a newer peer with a track: alpha (joined first, impolite) has no channels and never adds.
func TestRTCNewerPeerBroadcastsToSilentOlder(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t, "&channels=", "&channels=")

	rtcPollTrue(t, env.a, `!!(window.__room && window.__room.status.phase === 'hydrated' && window.__room.peers.size === 1)`, 10*time.Second)
	rtcPollTrue(t, env.b, `!!(window.__room && window.__room.status.phase === 'hydrated' && window.__room.peers.size === 1)`, 10*time.Second)

	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`navigator.mediaDevices.getUserMedia({ video: true, audio: false }).then((s) => {
      window.__room.addTrack(s.getVideoTracks()[0], s);
      window.__added = true;
    }, (e) => { window.__mediaErr = String(e); })`))
	rtcPollTrue(t, env.b, `!!(window.__added === true || window.__mediaErr)`, 15*time.Second)
	if e := rtcEval(t, env.b, `String(window.__mediaErr || '')`); e != "" {
		t.Fatalf("getUserMedia failed on tab B: %s", e)
	}

	rtcPollTrue(t, env.a, `window.__rtc.tracks.indexOf('bravo') >= 0`, 20*time.Second)
	rtcPollTrue(t, env.a, `window.__room.peers.get('bravo').state === 'connected'`, 20*time.Second)
	rtcPollTrue(t, env.b, `window.__room.peers.get('alpha').state === 'connected'`, 20*time.Second)
}

// The object form of the channels option: a 'pose' channel declared unordered with zero retransmits opens on both.
func TestRTCUnreliableChannelOpens(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t, "&channels=chat,pose!", "&channels=chat,pose!")

	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.indexOf('bravo:pose:unordered:0') >= 0 && window.__rtc.chanOpen.some((c) => c.startsWith('bravo:chat:ordered:'))`, 15*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.indexOf('alpha:pose:unordered:0') >= 0 && window.__rtc.chanOpen.some((c) => c.startsWith('alpha:chat:ordered:'))`, 15*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__sent = window.__room.send('pose', JSON.stringify({ alpha: 1 }))`))
	rtcPollTrue(t, env.b, `window.__rtc.chanMsgs.indexOf('alpha:pose:{"alpha":1}') >= 0`, 10*time.Second)
	if got := rtcEval(t, env.a, `String(window.__sent)`); got != "1" {
		t.Fatalf("send on the pose channel returned %s, want 1", got)
	}
}

// Two first offers cross: alpha (impolite) has its first offer held by the server for longer than bravo's fallback,.
func TestRTCFirstOfferGlareConverges(t *testing.T) {
	t.Parallel()
	// alpha's first offer is parked until bravo's fallback offer passes (bravo is polite and offers only from its 1500.
	env := rtcSetup(t, "&crossOffer=1", "")

	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.some((c) => c.startsWith('bravo:chat:'))`, 20*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.some((c) => c.startsWith('alpha:chat:'))`, 20*time.Second)
	rtcPollTrue(t, env.a, `window.__rtc.states.indexOf('bravo:connected') >= 0`, 15*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.states.indexOf('alpha:connected') >= 0`, 15*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__offersA = window.__rtc.offers`))
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`window.__offersB = window.__rtc.offers`))
	time.Sleep(3 * time.Second)
	if got := rtcEval(t, env.a, `String(window.__rtc.offers - window.__offersA)`); got != "0" {
		t.Fatalf("alpha sent %s offers after settling, want 0 (offer loop)", got)
	}
	if got := rtcEval(t, env.b, `String(window.__rtc.offers - window.__offersB)`); got != "0" {
		t.Fatalf("bravo sent %s offers after settling, want 0 (offer loop)", got)
	}
	if got := rtcEval(t, env.b, `String(window.__rtc.offers)`); got == "0" {
		t.Fatal("bravo never offered: the hold did not produce a crossing, the test proves nothing")
	}
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__sent = window.__room.send('chat', 'glare-ok')`))
	rtcPollTrue(t, env.b, `window.__rtc.chanMsgs.indexOf('alpha:chat:glare-ok') >= 0`, 10*time.Second)
}

// A duplicate snapshot on a live socket (same sequence again) is refused by the reducer and must not count as a.
func TestRTCDuplicateSnapshotHydratesOnce(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.phases.indexOf('hydrated') >= 0 && window.__room.peers.size === 1`, 10*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__resnap = 'pending'; fetch('/resnap?peer=alpha').then((r) => { window.__resnap = String(r.status); })`))
	rtcPollTrue(t, env.a, `window.__resnap === '204'`, 10*time.Second)
	time.Sleep(500 * time.Millisecond)
	if got := rtcEval(t, env.a, `String(window.__rtc.phases.filter((p) => p === 'hydrated').length)`); got != "1" {
		t.Fatalf("hydrated phases = %s, want 1 (a refused snapshot must not rehydrate)", got)
	}
	if got := rtcEval(t, env.a, `String(window.__room.status.generation)`); got != "1" {
		t.Fatalf("generation = %s, want 1 (the socket must not have reconnected)", got)
	}
}

// A status set before a peer arrives reaches that peer through its snapshot as an onStatus event, not only as a.
func TestRTCLateJoinerSeesStatus(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `!!(window.__room && window.__room.peers.size === 1)`, 10*time.Second)
	rtcPollTrue(t, env.b, `!!(window.__room && window.__room.peers.size === 1)`, 10*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__room.setStatus({ muted: true })`))
	rtcPollTrue(t, env.b, `window.__rtc.statuses.length > 0`, 10*time.Second)

	rtcFront(t, env.b, chromedp.Reload(), chromedp.WaitVisible(chromedp.ID(`ready`)))
	rtcPollTrue(t, env.b, `!!(window.__rtc && window.__rtc.booted === true && window.__room && window.__room.status.phase === 'hydrated')`, 15*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.statuses.some((s) => s.id === 'alpha' && s.status && s.status.muted === true)`, 10*time.Second)
}

// An offer that arrives while setRemoteDescription(answer) is still on the operations chain is not a collision: the.
func TestRTCOfferDuringPendingAnswer(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t, "", "&pairAnswer=1")

	rtcPollTrue(t, env.a, `!!(window.__room && window.__room.status.phase === 'hydrated' && window.__room.peers.size === 1)`, 15*time.Second)
	rtcPollTrue(t, env.b, `!!(window.__room && window.__room.status.phase === 'hydrated' && window.__room.peers.size === 1)`, 15*time.Second)
	if got := rtcEval(t, env.a, `String(window.__room.peers.get('bravo').polite)`); got != "true" {
		t.Fatalf("bravo polite = %s, want true (alpha must be the impolite side)", got)
	}

	// Bravo has answered alpha's first offer (the answer is held by the
	// server): bravo is stable with a remote description applied.
	rtcPollTrue(t, env.b, `(() => { const pc = window.__room.peers.get('alpha').pc; return !!(pc && pc.remoteDescription && pc.signalingState === 'stable'); })()`, 20*time.Second)

	// Bravo adds a camera track: negotiationneeded fires, bravo offers,
	// and the server releases [answer, offer] back to back to alpha.
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`navigator.mediaDevices.getUserMedia({ video: true, audio: false }).then((s) => {
      window.__room.addTrack(s.getVideoTracks()[0], s);
      window.__added = true;
    }, (e) => { window.__mediaErr = String(e); })`))
	rtcPollTrue(t, env.b, `!!(window.__added === true || window.__mediaErr)`, 20*time.Second)
	if e := rtcEval(t, env.b, `String(window.__mediaErr || '')`); e != "" {
		t.Fatalf("getUserMedia failed on tab B: %s", e)
	}

	// Positive control: the held answer was delivered and applied.
	rtcPollTrue(t, env.a, `(() => { const pc = window.__room.peers.get('bravo').pc; return !!(pc && pc.remoteDescription); })()`, 20*time.Second)

	// Alpha must apply bravo's offer: ontrack fires on the remote
	// description, before any ICE connectivity.
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if rtcEval(t, env.a, `String(window.__rtc.tracks.indexOf('bravo') >= 0)`) == "true" {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	aState := rtcEval(t, env.a, `String(window.__room.peers.get('bravo').pc.signalingState)`)
	bState := rtcEval(t, env.b, `String(window.__room.peers.get('alpha').pc.signalingState)`)
	t.Fatalf("alpha never applied bravo's offer: alpha signalingState=%s, bravo signalingState=%s (bravo stuck in have-local-offer means the offer was dropped and never answered)", aState, bState)
}

// A refreshed ICE list (the battery pushes a re-minted TURN credential every half TTL) reaches the live peer.
func TestRTCIceServersRefreshApplied(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `!!(window.__room && window.__room.peers.get('bravo') && window.__room.peers.get('bravo').state === 'connected')`, 20*time.Second)

	const fresh = "stun:refreshed.example:3478"
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__push = 'pending'; fetch('/push-ice?peer=alpha&url=`+fresh+`').then((r) => { window.__push = String(r.status); })`))
	rtcPollTrue(t, env.a, `window.__push === '204'`, 10*time.Second)

	rtcPollTrue(t, env.a, `window.__rtc.cfgs.some((c) => c.indexOf('`+fresh+`') >= 0)`, 10*time.Second)
	if got := rtcEval(t, env.a, `String(window.__room.peers.get('bravo').pc.getConfiguration().iceServers.some((s) => [].concat(s.urls).indexOf('`+fresh+`') >= 0))`); got != "true" {
		t.Fatalf("the kept pc's configuration does not hold the refreshed server: %s", got)
	}
	if got := rtcEval(t, env.b, `String(window.__rtc.cfgs.some((c) => c.indexOf('`+fresh+`') >= 0))`); got != "false" {
		t.Fatal("bravo applied a list addressed to alpha")
	}
}

// A refused join (the battery closes with 4000+status after the handshake) surfaces as phase 'closed:refused' with.
func TestRTCRefusedPhase(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t, "&refuse=409", "")
	rtcPollTrue(t, env.a, `window.__rtc.phases.indexOf('closed:refused') >= 0`, 15*time.Second)
	time.Sleep(3 * time.Second)
	got := rtcEval(t, env.a, `JSON.stringify({refused: window.__room.status.refused, gen: window.__room.status.generation, opens: window.__rtc.phases.filter((p) => p === 'open').length})`)
	if got != `{"refused":409,"gen":1,"opens":1}` {
		t.Fatalf("after a refusal: %s, want status 409, one generation, one open", got)
	}
}

// room.send passes binary through untouched: an ArrayBuffer view arrives as binary on the other side, not as the.
func TestRTCBinarySendPassesThrough(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.some((c) => c.startsWith('bravo:chat:'))`, 15*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.some((c) => c.startsWith('alpha:chat:'))`, 15*time.Second)
	if got := rtcEval(t, env.a, `String(window.__room.send('chat', new Uint8Array([1, 2, 3])))`); got != "1" {
		t.Fatalf("send returned %s, want 1", got)
	}
	rtcPollTrue(t, env.b, `window.__rtc.chanMsgs.some((m) => m === 'alpha:chat:bin:3')`, 10*time.Second)
	// One shape on every browser: the spec default moved from blob to
	// arraybuffer in 2024 and Firefox lagged, so the module pins it.
	if got := rtcEval(t, env.b, `String(window.__room.peers.get('alpha').channels.chat.binaryType)`); got != "arraybuffer" {
		t.Fatalf("channel binaryType = %s, want arraybuffer", got)
	}
}

// room.replaceTrack swaps the track on every sender without a renegotiation, and updates the module's own track.
func TestRTCReplaceTrackKeepsTrackList(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.some((c) => c.startsWith('bravo:chat:'))`, 15*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`navigator.mediaDevices.getUserMedia({ video: true, audio: false }).then((s) => {
      window.__old = s.getVideoTracks()[0];
      window.__room.addTrack(window.__old, s);
      window.__added = true;
    }, (e) => { window.__mediaErr = String(e); })`))
	rtcPollTrue(t, env.a, `!!(window.__added === true || window.__mediaErr)`, 20*time.Second)
	if e := rtcEval(t, env.a, `String(window.__mediaErr || '')`); e != "" {
		t.Fatalf("getUserMedia failed on tab A: %s", e)
	}
	rtcPollTrue(t, env.b, `window.__rtc.tracks.indexOf('alpha') >= 0`, 20*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`(() => {
      window.__offers0 = window.__rtc.offers;
      window.__pcB = window.__room.peers.get('bravo').pc;
      const c = document.createElement('canvas'); c.width = 64; c.height = 64;
      c.getContext('2d').fillRect(0, 0, 64, 64);
      window.__new = c.captureStream(5).getVideoTracks()[0];
      Promise.resolve(window.__room.replaceTrack(window.__old, window.__new)).then(() => { window.__replaced = true; }, (e) => { window.__replaceErr = String(e); });
    })()`))
	rtcPollTrue(t, env.a, `!!(window.__replaced === true || window.__replaceErr)`, 10*time.Second)
	if e := rtcEval(t, env.a, `String(window.__replaceErr || '')`); e != "" {
		t.Fatalf("replaceTrack failed: %s", e)
	}
	time.Sleep(time.Second)
	if got := rtcEval(t, env.a, `String(window.__rtc.offers - window.__offers0)`); got != "0" {
		t.Fatalf("replaceTrack sent %s offers, want 0 (a sender swap needs no renegotiation)", got)
	}
	if got := rtcEval(t, env.a, `String(window.__pcB.getSenders().some((s) => s.track === window.__new))`); got != "true" {
		t.Fatal("the live sender does not carry the new track")
	}

	// Bravo's socket dies and comes back: alpha sees leave then join and builds a NEW connection for bravo from its.
	if !env.room.kill("bravo") {
		t.Fatal("no bravo socket to kill")
	}
	rtcPollTrue(t, env.a, `(() => { const p = window.__room.peers.get('bravo'); return !!(p && p.pc && p.pc !== window.__pcB && p.pc.getSenders().some((s) => s.track === window.__new) && !p.pc.getSenders().some((s) => s.track === window.__old)); })()`, 20*time.Second)
}

// setStatus updates room.self.status locally too, so a page that renders its own pill from room.self is not stale.
func TestRTCSetStatusEchoesSelf(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `!!(window.__room && window.__room.status.phase === 'hydrated')`, 15*time.Second)
	if got := rtcEval(t, env.a, `(() => { window.__room.setStatus({ muted: true }); return String(!!(window.__room.self && window.__room.self.status && window.__room.self.status.muted === true)); })()`); got != "true" {
		t.Fatal("room.self.status did not reflect setStatus")
	}
}

// room.replaceTrack(track, null) is the spec's "stop sending on this sender" idiom.
func TestRTCReplaceTrackNullDropsEntry(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.some((c) => c.startsWith('bravo:chat:'))`, 20*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.some((c) => c.startsWith('alpha:chat:'))`, 20*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`navigator.mediaDevices.getUserMedia({ video: true, audio: false }).then((s) => {
      window.__old = s.getVideoTracks()[0];
      window.__room.addTrack(window.__old, s);
      window.__added = true;
    }, (e) => { window.__mediaErr = String(e); })`))
	rtcPollTrue(t, env.a, `!!(window.__added === true || window.__mediaErr)`, 20*time.Second)
	if e := rtcEval(t, env.a, `String(window.__mediaErr || '')`); e != "" {
		t.Fatalf("getUserMedia failed on tab A: %s", e)
	}
	rtcPollTrue(t, env.b, `window.__rtc.tracks.indexOf('alpha') >= 0`, 20*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`Promise.resolve(window.__room.replaceTrack(window.__old, null))
      .then(() => { window.__nulled = true; }, (e) => { window.__nullErr = String(e); })`))
	rtcPollTrue(t, env.a, `!!(window.__nulled === true || window.__nullErr)`, 15*time.Second)
	if e := rtcEval(t, env.a, `String(window.__nullErr || '')`); e != "" {
		t.Fatalf("replaceTrack(old, null) rejected: %s", e)
	}
	if got := rtcEval(t, env.a, `String(window.__room.peers.get('bravo').pc.getSenders().some((s) => s.track === null))`); got != "true" {
		t.Fatal("no sender was cleared")
	}

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__pcB = window.__room.peers.get('bravo').pc;`))
	if !env.room.kill("bravo") {
		t.Fatal("no bravo socket to kill")
	}
	rtcPollTrue(t, env.a, `!!(window.__room.peers.get('bravo') && window.__room.peers.get('bravo').pc && window.__room.peers.get('bravo').pc !== window.__pcB)`, 25*time.Second)
	got := rtcEval(t, env.a, `JSON.stringify({
      chans: Object.keys(window.__room.peers.get('bravo').channels || {}),
      onPeerFired: window.__rtc.joined.filter((j) => j.id === 'bravo').length,
    })`)
	if got != `{"chans":["chat"],"onPeerFired":2}` {
		t.Fatalf("the rebuilt bravo connection: %s, want the chat channel and a second onPeer", got)
	}
}

// Both sides renegotiate at the same instant (one wall-clock epoch, both tabs in one browser process),.
func TestRTCAsymmetricMidCallGlare(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.some((c) => c.startsWith('bravo:chat:'))`, 25*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.some((c) => c.startsWith('alpha:chat:'))`, 25*time.Second)

	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`navigator.mediaDevices.getUserMedia({ video: true, audio: false }).then((s) => {
      const c = document.createElement('canvas'); c.width = 64; c.height = 64;
      c.getContext('2d').fillRect(0, 0, 64, 64);
      window.__t1 = s.getVideoTracks()[0]; window.__s1 = s;
      window.__c = c.captureStream(5); window.__t2 = window.__c.getVideoTracks()[0];
      window.__armed = true;
    }, (e) => { window.__mediaErr = String(e); })`))
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`navigator.mediaDevices.getUserMedia({ video: true, audio: false }).then((s) => {
      window.__t1 = s.getVideoTracks()[0]; window.__s1 = s;
      window.__armed = true;
    }, (e) => { window.__mediaErr = String(e); })`))
	rtcPollTrue(t, env.a, `!!(window.__armed === true || window.__mediaErr)`, 25*time.Second)
	rtcPollTrue(t, env.b, `!!(window.__armed === true || window.__mediaErr)`, 25*time.Second)
	fire := time.Now().Add(4 * time.Second).UnixMilli()
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`setTimeout(() => { window.__room.addTrack(window.__t1, window.__s1); window.__room.addTrack(window.__t2, window.__c); window.__fired = true; }, %d - Date.now())`, fire)))
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`setTimeout(() => { window.__room.addTrack(window.__t1, window.__s1); window.__fired = true; }, %d - Date.now())`, fire)))
	rtcPollTrue(t, env.a, `window.__fired === true`, 20*time.Second)
	rtcPollTrue(t, env.b, `window.__fired === true`, 20*time.Second)

	rtcPollTrue(t, env.a, `window.__rtc.tracks.filter((id) => id === 'bravo').length >= 1`, 30*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.tracks.filter((id) => id === 'alpha').length >= 2`, 30*time.Second)
	rtcPollTrue(t, env.a, `window.__room.peers.get('bravo').state === 'connected'`, 30*time.Second)
	rtcPollTrue(t, env.b, `window.__room.peers.get('alpha').state === 'connected'`, 30*time.Second)
	time.Sleep(4 * time.Second)
	if got := rtcEval(t, env.a, `String(window.__room.peers.get('bravo').pc.signalingState)`); got != "stable" {
		t.Fatalf("alpha signalingState = %s, want stable", got)
	}
	if got := rtcEval(t, env.b, `String(window.__room.peers.get('alpha').pc.signalingState)`); got != "stable" {
		t.Fatalf("bravo signalingState = %s, want stable", got)
	}
}

// A signaling reconnect that lands under a NEW peer id (the battery mints one per socket when Join.PeerID is empty).
func TestRTCNewSelfIdRebuildsConnections(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t, "&rotate=1", "")
	rtcPollTrue(t, env.a, `window.__rtc.chanOpen.some((c) => c.startsWith('bravo:chat:'))`, 20*time.Second)
	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.some((c) => c.startsWith('alpha-1:chat:'))`, 20*time.Second)
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__pcB = window.__room.peers.get('bravo').pc;`))

	if !env.room.kill("alpha-1") {
		t.Fatal("no alpha-1 socket to kill")
	}
	rtcPollTrue(t, env.a, `!!(window.__room.self && window.__room.self.id === 'alpha-2' && window.__room.status.phase === 'hydrated')`, 20*time.Second)
	rtcPollTrue(t, env.a, `(() => { const p = window.__room.peers.get('bravo'); return !!(p && p.pc && p.pc !== window.__pcB); })()`, 15*time.Second)

	rtcPollTrue(t, env.b, `window.__rtc.chanOpen.some((c) => c.startsWith('alpha-2:chat:'))`, 30*time.Second)
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`window.__room.send('chat', 'b2a-rotated')`))
	rtcPollTrue(t, env.a, `window.__rtc.chanMsgs.indexOf('bravo:chat:b2a-rotated') >= 0`, 15*time.Second)
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__sent = window.__room.send('chat', 'a2b-rotated')`))
	rtcPollTrue(t, env.b, `window.__rtc.chanMsgs.indexOf('alpha-2:chat:a2b-rotated') >= 0`, 15*time.Second)
}

// rtcVideoSent waits until the last offer and answer left alpha's video
// line in the given direction.
func rtcVideoSent(t *testing.T, env *rtcEnv, direction string) {
	t.Helper()
	rtcPollTrue(t, env.a, `((t) => !!t && t.currentDirection === '`+direction+`')(window.__room.peers.get('bravo').pc.getTransceivers()[0])`, 20*time.Second)
}

// bravo is slow to answer alpha's offer, and an answer to another offer comes first.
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

// bravo's socket reconnects twice, and alpha opens a new connection each time.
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

// rtcFarScript lets a test speak for bravo from alpha's tab.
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

// rtcFillWindow has alpha refuse offers until a replacement waits, and returns the number of the offer that waits with it.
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
	// alpha's connection has taken, and answered, the offer in __said.
	rtcTookOffer = `(((pc, o) => pc.signalingState === 'stable' && !!pc.remoteDescription && o(pc.remoteDescription) === o(JSON.parse(window.__said).sdp))(` + rtcAlphaPC + `, (d) => d.sdp.split(' ', 3).join()))`
)

// The far side sends two offers from one new connection, and alpha refuses the second.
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

// The answer to alpha's offer and two offers of far connections opened since arrive together.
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

// Three replacements in five seconds are made at once.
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

// rtcOffersTooMany has alpha make thirteen offers, one too many for five seconds, which sets the timer of a replacement.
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

// A far side that refuses the data channel in every answer makes alpha offer over and over.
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

// A status set before a signalling reconnect is still room.self.status after it.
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

// One failed load of the ws module does not disable rtc for the rest of the page: the loader drops a failed load,.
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
		writeJS(w, js)
	})
	mux.HandleFunc("/__gofastr/runtime/rtc.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, rtcMod)
	})
	// The first fetch fails the way a transient network error does.
	mux.HandleFunc("/__gofastr/runtime/ws.js", func(w http.ResponseWriter, _ *http.Request) {
		if wsFetches.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writeJS(w, wsMod)
	})
	mux.HandleFunc("/ws", room.serveWS)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head></head><body>`+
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
	chromedptest.MustDof(t, ctx, "navigate", chromedp.Navigate(srv.URL))
	rtcPollTrue(t, ctx, `window.__phases.indexOf('first:closed:error') >= 0`, 10*time.Second)
	chromedptest.MustDof(t, ctx, "second connectRoom", chromedp.Evaluate[chromedp.Void](`window.__second = window.__join('second'); true`))
	rtcPollTrue(t, ctx, `window.__phases.indexOf('second:hydrated') >= 0`, 15*time.Second)
	if n := wsFetches.Load(); n != 2 {
		t.Fatalf("ws module fetched %d times, want 2 (the failed load, then the retry)", n)
	}
}

// rtcBrokenScript stands in for a connection Chrome sometimes hands out, which cannot make a description and fails with this error.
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

// A connection opened for another reason than a refusal gets what is left of the three replacements in five seconds.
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

// bravo, the polite side, waits 1.5 s for alpha's first offer and then makes its own.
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

// rtcKeptCandidates sends bravo an offer and then n candidates from alpha, and returns how many of those bravo's.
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

// The call on a connection that has completed an offer and answer goes on when it fails to make an offer, or refuses.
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

// rtcMakeOffers has a tab add and remove a video track, one offer each time, until stop is true.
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

// bravo makes too many offers and opens a new connection.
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

// The offer from alpha's new connection reaches bravo right behind the answer from alpha's old one, while bravo.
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

// alpha's socket drops and comes back, so alpha keeps its connection and bravo opens a new one.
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

func TestRTCReconnectRebuildsPendingOffer(t *testing.T) {
	t.Parallel()
	env := rtcSetup(t)
	rtcPollTrue(t, env.a, `__room.peers.get('bravo')?.channels.chat?.readyState==='open'`, 15*time.Second)
	rtcPollTrue(t, env.b, `__room.peers.get('alpha')?.channels.chat?.readyState==='open'`, 15*time.Second)
	rtcFront(t, env.a, chromedp.Evaluate[chromedp.Void](`window.__old=__room.peers.get('bravo').pc;
window.__generation=__room.status.generation;
const remote=__old.setRemoteDescription.bind(__old);
__old.setRemoteDescription=description=>{if(description.type==='answer'){window.__lostAnswer=true;return Promise.resolve()}return remote(description)};
__old.restartIce();`))
	rtcPollTrue(t, env.a, `window.__lostAnswer && __old.signalingState==='have-local-offer' && __old.connectionState==='connected'`, 15*time.Second)
	if !env.room.kill("alpha") {
		t.Fatal("no alpha socket to reconnect")
	}
	rtcPollTrue(t, env.a, `__room.status.generation>__generation && __room.status.phase==='hydrated'`, 20*time.Second)
	rtcPollTrue(t, env.a, `__room.peers.get('bravo')?.pc!==__old`, 5*time.Second)
	rtcPollTrue(t, env.a, `__room.peers.get('bravo')?.channels.chat?.readyState==='open'`, 15*time.Second)
	rtcFront(t, env.b, chromedp.Evaluate[chromedp.Void](`__room.send('chat','after-pending-offer')`))
	rtcPollTrue(t, env.a, `__rtc.chanMsgs.includes('bravo:chat:after-pending-offer')`, 10*time.Second)
}
