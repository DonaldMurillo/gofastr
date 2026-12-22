package ws

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/stream"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/gate"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/internal/wsframe"
)

const (
	opcodeContinuation = 0x0
	opcodeText         = 0x1
	opcodeBinary       = 0x2
	opcodeClose        = 0x8
	opcodePing         = 0x9
	opcodePong         = 0xA
)

// Handler upgrades GET /v1/ws?session=<id>[&lastEventId=N] to a WebSocket control connection.
type Handler struct {
	Mux         *multiplex.Mux
	Encoder     *auth.Encoder
	Revocations *auth.RevocationList

	// AllowedHosts are the exact Host headers admitted; empty admits any.
	AllowedHosts []string
	// AllowedOrigins are the exact browser Origins admitted; empty admits none.
	AllowedOrigins []string
	// Seats caps the sockets per token; nil uses control.DefaultSeatTable.
	Seats *control.SeatTable

	recheck time.Duration
}

// ServeHTTP checks Host, Origin, token, session scope and the upgrade request, then upgrades.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", gate.NoStore)
	switch err := gate.CheckHostOrigin(r, h.AllowedHosts, h.AllowedOrigins); {
	case errors.Is(err, gate.ErrHostRefused):
		i18n.HTTPError(w, r, http.StatusForbidden, i18n.ReasonCrossOriginHost)
		return
	case err != nil:
		i18n.HTTPError(w, r, http.StatusForbidden, i18n.ReasonOriginRefused)
		return
	}

	claims, err := gate.Verify(r, h.Encoder, h.Revocations)
	switch {
	case errors.Is(err, gate.ErrNoToken):
		i18n.HTTPError(w, r, http.StatusUnauthorized, reasonTokenMissing)
		return
	case errors.Is(err, gate.ErrNoEncoder):
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	case err != nil:
		i18n.HTTPErrorFor(w, r, http.StatusUnauthorized, err)
		return
	}

	sessParam := r.URL.Query().Get("session")
	sess, err := ids.ParseSession(sessParam)
	if err != nil {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonInvalidSessionID)
		return
	}
	//gofastr:allow(unrechecked) Authorize reads the connect-time claims, a value no event can change, so to re-run it on delivery is to get the same answer; what can change is whether the token is still valid, and sendEvent re-verifies that before every outbound event and handleText before every command
	if claims.Authorize("", sess) != nil {
		i18n.HTTPError(w, r, http.StatusForbidden, reasonTokenUnbound)
		return
	}
	since, resume, err := control.ParseEventID(r.URL.Query().Get("lastEventId"))
	if err != nil {
		i18n.HTTPError(w, r, http.StatusBadRequest, reasonBadLastEventID)
		return
	}

	if err := stream.CheckUpgradeRequest(r, func(*http.Request) bool { return true }); err != nil {
		i18n.HTTPError(w, r, http.StatusBadRequest, i18n.ReasonWebSocketRequired)
		return
	}
	seat, release, seated := gate.Seat(w, h.Seats, string(claims.JTI))
	if !seated {
		i18n.HTTPError(w, r, http.StatusTooManyRequests, i18n.ReasonTooManyStreams)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		release()
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		release()
		log.Printf("ws: hijack failed: %v", err)
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	wsConn := &Conn{
		netConn:     conn,
		reader:      rw.Reader,
		writer:      rw.Writer,
		identity:    claims.IdentityClass,
		clientID:    ids.NewClientID(),
		mux:         h.Mux,
		session:     sess,
		claims:      claims,
		token:       gate.Token(r),
		encoder:     h.Encoder,
		revocations: h.Revocations,
		seat:        seat,
		release:     release,
		recheck:     h.recheck,
		resume:      resume,
		since:       since,
	}
	go wsConn.run(context.Background(), wsframe.AcceptKey(r.Header.Get("Sec-WebSocket-Key")))
}

func completeHandshake(w *bufio.Writer, accept string) error {
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := w.WriteString(resp); err != nil {
		return err
	}
	return w.Flush()
}

// Conn is one upgraded WebSocket connection, attached to the multiplexer as a control.Client.
type Conn struct {
	netConn  net.Conn
	reader   *bufio.Reader
	writer   *bufio.Writer
	identity control.IdentityClass
	clientID ids.ClientID
	mux      *multiplex.Mux
	session  ids.SessionID

	seat    *control.Seat
	release func()
	recheck time.Duration

	resume bool
	since  uint64

	claims      auth.Claims
	token       string
	encoder     *auth.Encoder
	revocations *auth.RevocationList

	mu sync.Mutex
}

func (c *Conn) run(parentCtx context.Context, accept string) {
	defer c.netConn.Close()
	//gofastr:allow(recovercallback) release is the closure gate.Seat returned in ServeHTTP, which only calls SeatTable.ReleaseSeat; no host code is stored there
	defer c.release()
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	c.watchSignal(ctx, c.seat.Done)
	attachErr := c.mux.Attach(c.session, c)
	defer c.mux.Detach(c.session, c.clientID)
	events := c.subscribeEvents(ctx)
	if err := completeHandshake(c.writer, accept); err != nil {
		return
	}
	if attachErr != nil {
		c.writeText(controlError("attach failed: " + attachErr.Error()))
		return
	}

	go c.eventPump(ctx, events)
	revoked := gate.Revoked(ctx, c.recheck, func() error {
		_, err := auth.Verify(c.encoder, c.revocations, c.token, time.Now())
		return err
	})
	c.watchSignal(ctx, revoked)
	c.readLoop(ctx)
}

func (c *Conn) watchSignal(ctx context.Context, stop <-chan struct{}) {
	go func() {
		select {
		case <-stop:
			_ = c.netConn.Close()
		case <-ctx.Done():
		}
	}()
}

func (c *Conn) subscribeEvents(ctx context.Context) <-chan control.EventEnvelope {
	eng := c.mux.EngineFor(c.session)
	if eng == nil {
		return nil
	}
	if c.resume {
		return eng.Bus.SubscribeSince(ctx, c.since)
	}
	return eng.Bus.Subscribe(ctx)
}

func (c *Conn) readLoop(ctx context.Context) {
	var msg []byte
	assembling := false
	for {
		fin, op, payload, err := c.readFrame(gate.MaxCommandBytes-len(msg), assembling)
		if err != nil {
			c.handleReadErr(err)
			return
		}
		switch op {
		case opcodeText, opcodeContinuation:
			msg = append(msg, payload...)
			assembling = !fin
			if fin {
				c.handleText(ctx, msg)
				msg = nil
			}
		case opcodeClose:
			_ = c.writeFrame(opcodeClose, nil)
			return
		case opcodePing:
			_ = c.writeFrame(opcodePong, payload)
		case opcodePong:
		}
	}
}

func (c *Conn) handleReadErr(err error) {
	if _, protocol := errors.AsType[*wsframe.ProtocolError](err); protocol {
		c.writeClose(wsframe.CloseProtocolError)
		return
	}
	if errors.Is(err, errFrameTooLarge) {
		c.writeClose(wsframe.CloseMessageTooBig)
	}
}

type frame struct {
	Frame string          `json:"frame"`
	Body  json.RawMessage `json:"body"`
}

func (c *Conn) handleText(ctx context.Context, payload []byte) {
	var f frame
	if err := handler.UnmarshalStrict(payload, &f); err != nil {
		c.writeText(controlError("bad frame: " + err.Error()))
		return
	}
	if f.Frame != "command" {
		c.writeText(controlError("expected frame=command, got " + f.Frame))
		return
	}
	if _, err := auth.Verify(c.encoder, c.revocations, c.token, time.Now()); err != nil {
		c.writeText(controlError("token rejected: " + err.Error()))
		c.writeClose(wsframe.ClosePolicyViolation)
		_ = c.netConn.Close()
		return
	}
	cmd, err := control.UnmarshalCommand(f.Body)
	if err != nil {
		c.writeText(controlError("decode: " + err.Error()))
		return
	}
	sid, named := control.CommandSession(cmd)
	//gofastr:allow(unrechecked) Authorize reads the connect-time claims, which cannot change while the socket is open; the token itself is re-verified above and in sendEvent before every outbound event
	if err := c.claims.Authorize(cmd.CommandKind(), sid); err != nil {
		c.writeText(controlError(err.Error()))
		return
	}
	switch cmd.(type) {
	case control.AttachSession, control.DetachSession:
	default:
		if named && sid != c.session {
			c.writeText(controlError("command names session " + string(sid) + " but this connection is attached to " + string(c.session)))
			return
		}
	}
	if err := c.mux.Dispatch(ctx, c, cmd); err != nil {
		c.writeText(controlError(err.Error()))
	}
}

func (c *Conn) eventPump(ctx context.Context, ch <-chan control.EventEnvelope) {
	if ch == nil {
		return
	}
	//gofastr:allow(unrechecked) run re-verifies through gate.Revoked on the idle ticker, handleText re-verifies per inbound frame, and sendEvent re-verifies before every outbound event
	for {
		select {
		case <-ctx.Done():
			return
		case env, ok := <-ch:
			if !ok || !c.sendEvent(env) {
				return
			}
		}
	}
}

func (c *Conn) sendEvent(env control.EventEnvelope) bool {
	if c.encoder != nil {
		if _, err := auth.Verify(c.encoder, c.revocations, c.token, time.Now()); err != nil {
			c.writeClose(wsframe.ClosePolicyViolation)
			_ = c.netConn.Close()
			return false
		}
	}
	body, err := json.Marshal(env)
	if err != nil {
		return true
	}
	out, err := json.Marshal(frame{Frame: "event", Body: body})
	if err != nil {
		log.Printf("harness ws: encode event frame: %v", err)
		return true
	}
	return c.writeFrame(opcodeText, out) == nil
}

func (c *Conn) ID() ids.ClientID                     { return c.clientID }
func (c *Conn) Principal() ids.Principal             { return ids.Principal(c.claims.JTI) }
func (c *Conn) IdentityClass() control.IdentityClass { return c.identity }
func (c *Conn) Subscribe(_ context.Context) <-chan control.EventEnvelope {
	ch := make(chan control.EventEnvelope)
	close(ch)
	return ch
}
func (c *Conn) Send(_ context.Context, _ control.Command) error { return nil }
func (c *Conn) Close() error                                    { return c.netConn.Close() }

var errFrameTooLarge = errors.New("ws: frame too large")

const wsFrameReadTimeout = 60 * time.Second

var wsFrameWriteTimeout = 10 * time.Second

func (c *Conn) readFrame(room int, assembling bool) (fin bool, op byte, payload []byte, err error) {
	h, err := wsframe.ReadHeader(c.reader)
	if err != nil {
		return false, 0, nil, err
	}
	if err := wsframe.RequireMask(h); err != nil {
		return false, 0, nil, err
	}
	if err := checkOpcode(h.Opcode, assembling); err != nil {
		return false, 0, nil, err
	}
	if !h.IsControl() && h.Length > uint64(room) {
		return false, 0, nil, fmt.Errorf("%w (%d bytes)", errFrameTooLarge, h.Length)
	}
	_ = c.netConn.SetReadDeadline(time.Now().Add(wsFrameReadTimeout))
	payload, err = wsframe.ReadPayload(c.reader, h)
	_ = c.netConn.SetReadDeadline(time.Time{})
	if err != nil {
		return false, 0, nil, err
	}
	return h.Fin, h.Opcode, payload, nil
}

func checkOpcode(op byte, assembling bool) error {
	switch op {
	case opcodeClose, opcodePing, opcodePong:
		return nil
	case opcodeText:
		if assembling {
			return &wsframe.ProtocolError{Reason: "new text frame inside an open fragmented message"}
		}
		return nil
	case opcodeContinuation:
		if !assembling {
			return &wsframe.ProtocolError{Reason: "continuation frame with no open message"}
		}
		return nil
	default:
		return &wsframe.ProtocolError{Reason: fmt.Sprintf("unsupported opcode 0x%x", op)}
	}
}

func (c *Conn) writeText(payload []byte) {
	_ = c.writeFrame(opcodeText, payload)
}

func (c *Conn) writeClose(code uint16) {
	_ = c.writeFrame(opcodeClose, wsframe.ClosePayload(code))
}

func (c *Conn) writeFrame(op byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	header := wsframe.AppendHeader(nil, op, len(payload))
	if err := c.netConn.SetWriteDeadline(time.Now().Add(wsFrameWriteTimeout)); err != nil {
		return err
	}
	if _, err := c.writer.Write(header); err != nil {
		return err
	}
	if _, err := c.writer.Write(payload); err != nil {
		return err
	}
	return c.writer.Flush()
}

func controlError(msg string) []byte {
	body, err := json.Marshal(control.Error{
		Reason:  control.ReasonInvalidCommand,
		Message: msg,
	})
	if err != nil {
		return []byte(`{"frame":"event","body":{"reason":"InvalidCommand","message":"invalid command"}}`)
	}
	out, err := json.Marshal(frame{Frame: "event", Body: body})
	if err != nil {
		return []byte(`{"frame":"event","body":{"reason":"InvalidCommand","message":"invalid command"}}`)
	}
	return out
}
