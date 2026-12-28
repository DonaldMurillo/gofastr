# Real-time audio/video signaling (`battery/rtc`, experimental)

> **Experimental:** `battery/rtc` provides WebRTC signaling (rooms, SDP offer/answer exchange, ICE candidate relay, and peer presence) over WebSockets. Media flows peer-to-peer or through your own TURN/SFU server.

## How it works

WebRTC browsers exchange SDP offers/answers and ICE candidates over a WebSocket endpoint registered by `battery/rtc` (default `GET /__gofastr/rtc`):

```go
rooms := rtc.New(rtc.Config{
	Path:     "/__gofastr/rtc", // default
	MaxPeers: 8,                // default mesh cap
	Authorize: func(r *http.Request) (rtc.Join, error) {
		user := auth.GetCurrentUser(r.Context())
		if user == nil {
			return rtc.Join{}, errors.New("authentication required")
		}
		return rtc.Join{Room: r.URL.Query().Get("room"), User: user.GetID()}, nil
	},
})
app.RegisterPlugin(rooms) // or rooms.Mount(router) without framework.App
```

- **Bidirectional WebSocket frames:** both outbound signaling (join, offer/answer, ICE candidate) and inbound notifications (peer joined/left, incoming signals) flow as WebSocket frames on `GET /__gofastr/rtc` (not HTTP POST + SSE). Across multiple replicas, pair with `framework.WithFanout`.
- **Origin check and mandatory `Config.Authorize`:** requests with a disallowed, duplicate, or non-HTTP(S) `Origin` header (including scheme-relative URLs, userinfo, or a path/query/fragment) return `403` before `Config.Authorize` runs (checked against `Config.WS.CheckOrigin`, or `netguard.OriginAllowed` when nil). `Mount` and `ServeHTTP` require `Config.Authorize` to be set before mounting; returning an error refuses the connection: a plain request gets 403 or the `*HTTPError` status, and a WebSocket request is upgraded and closed at once with that status plus 4000 (`4403`), so browser code can read the reason, and authorization is rechecked on the live socket so revoked access terminates cleanly.
- **TURN credentials:** configure `Config.TURN` to append per-peer time-limited HMAC TURN credentials so peers behind symmetric NATs can connect without exposing static TURN passwords.

- **Signaling runs on `core/stream.StateChannel`:** each room is one state channel. Peers get a snapshot on join, then join, leave and status events. Media never crosses the Go process.
- **TURN credential refresh:** `rtc.TURN.TTL` is the credential lifetime (default 1 hour, minimum 1 minute). The signaler mints a fresh credential for each peer and sends it as an `iceServers` event every half `TTL`, so a long call keeps a valid credential. The TURN secret never leaves the process.
- **Seats per user:** `rtc.Config.MaxSocketsPerUser` caps one `Join.User`'s signaling sockets across every room (default 16, the same cap as the SSE broker). A join past the cap closes that user's oldest socket instead of refusing the new one, so a reload or a second tab replaces the stale seat. Anonymous joins are refused unless `Config.AnonymousSeats` is `rtc.AnonymousPerSocket`.

## Browser side

The `rtc` runtime module is loaded on demand. There is no DOM marker; page code calls it:

```js
await __gofastr.loadModule('rtc');
const room = __gofastr.connectRoom('/__gofastr/rtc?room=standup', {
  channels: ['chat'],
  onTrack: (peer, ev) => attach(peer.id, ev.streams[0]),
  onMessage: (peer, ch, ev) => show(peer.name, ev.data),
});
```

`connectRoom` keeps one `RTCPeerConnection` per remote peer with perfect negotiation and trickle ICE. `opts.iceServers` entries are appended after the list the server sent.

A new connection that the browser cannot negotiate is closed and replaced. After three replacements in a row that also fail, the two peers stay unconnected until the signaling socket reconnects. A connection can also be replaced during a call, for example after a signaling reconnect. The five seconds that start with a replacement have room for three, and a fourth waits until they have passed. Each replacement sets `peer.state` back to `new` without calling `onPeerState`, which runs when the new connection starts to connect. Write the page for that:

- Read `peer.pc` and `peer.channels` when you need them instead of keeping a copy.
- Add media with `room.addTrack`. What you add to `peer.pc` yourself is lost with that connection.
- `onTrack` runs again for the same peer when its connection is replaced, so store what you show under `peer.id`.

Camera, microphone and screen share need a `Permissions-Policy` that opens them. `rtc.PermissionsPolicy` returns a header value that closes `geolocation`, `camera`, `microphone` and `display-capture` and opens only the features you name to your own origin:

```go
policy := rtc.PermissionsPolicy(rtc.Camera, rtc.Microphone) // add rtc.DisplayCapture for screen share
```

Put it in `middleware.SecurityHeadersConfig.PermissionsPolicy` (see [Security](security.md#securityheaders)).

## Security rules

- **Room authorization:** verify the authenticated user is allowed in the requested room inside `Config.Authorize` — never trust a client-supplied room ID alone.
- **Peer identity from session:** derive `rtc.Join.User` / `PeerID` from the authenticated user/session on the server so one participant cannot spoof another peer's SDP offers. A `PeerID` held by one `Join.User` cannot be displaced or reused by a different user (`409` / WebSocket close `4409`), locally or across replicas. A join without a `User` counts as nobody's, so an anonymous peer cannot take back its own fixed `PeerID` either: after a dropped connection the rejoin closes with `4409` until the server notices the dead socket. Set `User` together with a fixed `PeerID`, or leave `PeerID` empty for anonymous joins and let the server make one per socket.
- **Size and peer bounds:** `MaxPeers` defaults to `8` (WebSocket close `4409` on overflow) and `MaxSignalBytes` defaults to `48 KiB` (oversized frames are dropped and the peer closed). At the WebSocket layer (`core/stream`), `CheckUpgradeRequest` requires a single `Sec-WebSocket-Version: 13` line and a single 24-character strict base64 `Sec-WebSocket-Key`, and `WebSocketConn` rejects reserved opcodes, misordered continuation/data frames, and cumulative `ReadLimit` overflows on the frame header before reading payload bytes.

- **Removing a peer:** `Signaler.Kick(room, peerID)` closes that peer's socket on this replica and reports whether it found one. The browser reconnects, so a ban is `Authorize` refusing the reconnect. A refusal on the upgrade arrives as WebSocket close code 4000 plus the HTTP status, since a browser cannot read the status of a failed handshake; the `ws` module retries a 5xx and stops on a 4xx.

## Common mistakes

- **Mounting `battery/rtc` without setting `Config.Authorize`:** `Mount` and `ServeHTTP` require `Authorize` to decide room membership and peer identity.
- **Expecting GoFastr to act as a media SFU:** `battery/rtc` handles signaling only. For large group calls beyond small peer-to-peer meshes, point clients at LiveKit, Pion SFU, or a TURN server.
- **Shipping static TURN passwords to the browser:** always use `Config.TURN` to mint short-lived time-limited TURN credentials per peer.
- **Skipping `framework.WithFanout` in a multi-replica deployment:** peers connected to different replicas won't receive each other's offers/ICE candidates without shared fanout. A declared [deploy shape](deploy.md#deploy-shape-check-the-setup-against-the-host) of more than 1 replica refuses a signaler with no fanout.
- **Using WebRTC signaling for ordinary live dashboards:** stick to `data-cui-poll` or `/__gofastr/sse` island push (see [Reactivity](reactivity.md)).
