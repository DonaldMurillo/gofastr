// Package ws serves the WebSocket control transport.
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
	wsFrameReadTimeout = 60 * time.Second
)

var (
	reasonInvalidSessionID = i18n.Define("harness.invalid_session_id", "invalid session id")
	reasonTokenMissing     = i18n.Define("harness.token_missing", "missing token")
	reasonTokenUnbound     = i18n.Define("harness.token_unbound", "token not bound to session")
	reasonBadLastEventID   = i18n.Define("harness.invalid_last_event_id", "invalid lastEventId")
	errFrameTooLarge       = errors.New("ws: frame too large")
	wsFrameWriteTimeout    = 10 * time.Second
	closedEvents           = func() chan control.EventEnvelope { ch := make(chan control.EventEnvelope); close(ch); return ch }()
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
	Seats   *control.SeatTable
	recheck time.Duration
}
type upgradeReq struct {
	claims  auth.Claims
	session ids.SessionID
	since   uint64
	resume  bool
}

func (h *Handler) admitRequest(w http.ResponseWriter, r *http.Request) (upgradeReq, bool) {
	fail := func(code int, phrase i18n.Phrase) (upgradeReq, bool) {
		i18n.HTTPError(w, r, code, phrase)
		return upgradeReq{}, false
	}
	if err := gate.CheckHostOrigin(r, h.AllowedHosts, h.AllowedOrigins); err != nil {
		if errors.Is(err, gate.ErrHostRefused) {
			return fail(http.StatusForbidden, i18n.ReasonCrossOriginHost)
		}
		return fail(http.StatusForbidden, i18n.ReasonOriginRefused)
	}
	claims, err := gate.Verify(r, h.Encoder, h.Revocations)
	switch {
	case errors.Is(err, gate.ErrNoToken):
		return fail(http.StatusUnauthorized, reasonTokenMissing)
	case errors.Is(err, gate.ErrNoEncoder):
		return fail(http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
	case err != nil:
		i18n.HTTPErrorFor(w, r, http.StatusUnauthorized, err)
		return upgradeReq{}, false
	}
	sess, err := ids.ParseSession(r.URL.Query().Get("session"))
	if err != nil {
		return fail(http.StatusBadRequest, reasonInvalidSessionID)
	}
	//gofastr:allow(unrechecked) Authorize reads the connect-time claims, a value no event can change, so to re-run it on delivery is to get the same answer; what can change is whether the token is still valid, and sendEvent re-verifies that before every outbound event and dispatchText before every command
	if claims.Authorize("", sess) != nil {
		return fail(http.StatusForbidden, reasonTokenUnbound)
	}
	since, resume, err := control.ParseEventID(r.URL.Query().Get("lastEventId"))
	if err != nil {
		return fail(http.StatusBadRequest, reasonBadLastEventID)
	}
	if stream.CheckUpgradeRequest(r, func(*http.Request) bool { return true }) != nil {
		return fail(http.StatusBadRequest, i18n.ReasonWebSocketRequired)
	}
	return upgradeReq{claims, sess, since, resume}, true
}

// ServeHTTP checks Host, Origin, token, session scope and the upgrade request, then upgrades.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", gate.NoStore)
	up, ok := h.admitRequest(w, r)
	if !ok {
		return
	}
	seat, release, seated := gate.Seat(w, h.Seats, string(up.claims.JTI))
	if !seated {
		i18n.HTTPError(w, r, http.StatusTooManyRequests, i18n.ReasonTooManyStreams)
		return
	}
	var conn net.Conn
	var rw *bufio.ReadWriter
	if hj, ok := w.(http.Hijacker); ok {
		var err error
		if conn, rw, err = hj.Hijack(); err != nil {
			log.Printf("ws: hijack failed: %v", err)
		}
	}
	if conn == nil {
		release()
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	wsConn := &Conn{
		h: h, netConn: conn, reader: rw.Reader, writer: rw.Writer, clientID: ids.NewClientID(),
		session: up.session, claims: up.claims, token: gate.Token(r),
		seat: seat, release: release, resume: up.resume, since: up.since,
	}
	go wsConn.run(context.Background(), wsframe.AcceptKey(r.Header.Get("Sec-WebSocket-Key")))
}

// Conn is one upgraded WebSocket connection, attached to the multiplexer as a control.Client.
type Conn struct {
	h        *Handler
	netConn  net.Conn
	reader   *bufio.Reader
	writer   *bufio.Writer
	clientID ids.ClientID
	session  ids.SessionID
	seat     *control.Seat
	release  func()
	resume   bool
	since    uint64
	claims   auth.Claims
	token    string
	mu       sync.Mutex
}

func (c *Conn) run(parentCtx context.Context, accept string) {
	defer c.netConn.Close()
	//gofastr:allow(recovercallback) release is the closure gate.Seat returned in ServeHTTP, which only calls SeatTable.ReleaseSeat; no host code is stored there
	defer c.release()
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()
	c.watchSignal(ctx, c.seat.Done)
	attachErr := c.h.Mux.Attach(c.session, c)
	defer c.h.Mux.Detach(c.session, c.clientID)
	var events <-chan control.EventEnvelope
	if eng := c.h.Mux.EngineFor(c.session); eng != nil {
		if c.resume {
			events = eng.Bus.SubscribeSince(ctx, c.since)
		} else {
			events = eng.Bus.Subscribe(ctx)
		}
	}
	if _, err := c.writer.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n"); err != nil || c.writer.Flush() != nil {
		return
	}
	if attachErr != nil {
		_ = c.writeFrame(opcodeText, controlError("attach failed: "+attachErr.Error()))
		return
	}
	go c.eventPump(ctx, events)
	c.watchSignal(ctx, gate.Revoked(ctx, c.h.recheck, func() error {
		_, err := auth.Verify(c.h.Encoder, c.h.Revocations, c.token, time.Now())
		return err
	}))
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
func (c *Conn) closeOnReadErr(err error) {
	if _, protocol := errors.AsType[*wsframe.ProtocolError](err); protocol {
		c.writeClose(wsframe.CloseProtocolError)
	} else if errors.Is(err, errFrameTooLarge) {
		c.writeClose(wsframe.CloseMessageTooBig)
	}
}
func (c *Conn) readLoop(ctx context.Context) {
	var msg []byte
	for assembling := false; ; {
		fin, op, payload, err := c.readFrame(gate.MaxCommandBytes-len(msg), assembling)
		if err != nil {
			c.closeOnReadErr(err)
			return
		}
		switch op {
		case opcodeText, opcodeContinuation:
			msg, assembling = append(msg, payload...), !fin
			if fin {
				if err := c.dispatchText(ctx, msg); err != nil {
					_ = c.writeFrame(opcodeText, controlError(err.Error()))
				}
				msg = nil
			}
		case opcodeClose:
			_ = c.writeFrame(opcodeClose, nil)
			return
		case opcodePing:
			_ = c.writeFrame(opcodePong, payload)
		}
	}
}

type frame struct {
	Frame string          `json:"frame"`
	Body  json.RawMessage `json:"body"`
}
type outFrame struct {
	Frame string `json:"frame"`
	Body  any    `json:"body"`
}

func (c *Conn) dispatchText(ctx context.Context, payload []byte) error {
	var f frame
	if err := handler.UnmarshalStrict(payload, &f); err != nil {
		return fmt.Errorf("bad frame: %w", err)
	}
	if f.Frame != "command" {
		return errors.New("expected frame=command, got " + f.Frame)
	}
	if _, err := auth.Verify(c.h.Encoder, c.h.Revocations, c.token, time.Now()); err != nil {
		_ = c.writeFrame(opcodeText, controlError("token rejected: "+err.Error()))
		c.writeClose(wsframe.ClosePolicyViolation)
		_ = c.netConn.Close()
		return nil
	}
	cmd, err := control.UnmarshalCommand(f.Body)
	if err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	sid, named := control.CommandSession(cmd)
	//gofastr:allow(unrechecked) Authorize reads the connect-time claims, which cannot change while the socket is open; the token itself is re-verified above and in sendEvent before every outbound event
	if err := c.claims.Authorize(cmd.CommandKind(), sid); err != nil {
		return err
	}
	switch cmd.(type) {
	case control.AttachSession, control.DetachSession:
	default:
		if named && sid != c.session {
			return fmt.Errorf("command names session %s but this connection is attached to %s", sid, c.session)
		}
	}
	return c.h.Mux.Dispatch(ctx, c, cmd)
}
func (c *Conn) eventPump(ctx context.Context, ch <-chan control.EventEnvelope) {
	if ch == nil {
		return
	}
	//gofastr:allow(unrechecked) run re-verifies through gate.Revoked on the idle ticker, dispatchText re-verifies per inbound frame, and sendEvent re-verifies before every outbound event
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
	if c.h != nil && c.h.Encoder != nil {
		if _, err := auth.Verify(c.h.Encoder, c.h.Revocations, c.token, time.Now()); err != nil {
			c.writeClose(wsframe.ClosePolicyViolation)
			_ = c.netConn.Close()
			return false
		}
	}
	out, err := json.Marshal(outFrame{"event", env})
	if err != nil {
		log.Printf("harness ws: encode event frame: %v", err)
		return true
	}
	return c.writeFrame(opcodeText, out) == nil
}

func (c *Conn) ID() ids.ClientID                                     { return c.clientID }
func (c *Conn) Principal() ids.Principal                             { return ids.Principal(c.claims.JTI) }
func (c *Conn) IdentityClass() control.IdentityClass                 { return c.claims.IdentityClass }
func (*Conn) Subscribe(context.Context) <-chan control.EventEnvelope { return closedEvents }
func (*Conn) Send(context.Context, control.Command) error            { return nil }
func (c *Conn) Close() error                                         { return c.netConn.Close() }
func (c *Conn) writeClose(code uint16)                               { _ = c.writeFrame(opcodeClose, wsframe.ClosePayload(code)) }

func (c *Conn) readFrame(room int, assembling bool) (bool, byte, []byte, error) {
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
	payload, err := wsframe.ReadPayload(c.reader, h)
	_ = c.netConn.SetReadDeadline(time.Time{})
	return h.Fin, h.Opcode, payload, err
}
func checkOpcode(op byte, assembling bool) error {
	switch {
	case op == opcodeClose || op == opcodePing || op == opcodePong || (op == opcodeText && !assembling) || (op == opcodeContinuation && assembling):
		return nil
	case op == opcodeText:
		return &wsframe.ProtocolError{Reason: "new text frame inside an open fragmented message"}
	case op == opcodeContinuation:
		return &wsframe.ProtocolError{Reason: "continuation frame with no open message"}
	default:
		return &wsframe.ProtocolError{Reason: fmt.Sprintf("unsupported opcode 0x%x", op)}
	}
}
func (c *Conn) writeFrame(op byte, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.netConn.SetWriteDeadline(time.Now().Add(wsFrameWriteTimeout)); err != nil {
		return err
	}
	if _, err := c.writer.Write(append(wsframe.AppendHeader(nil, op, len(payload)), payload...)); err != nil {
		return err
	}
	return c.writer.Flush()
}
func controlError(msg string) []byte {
	out, err := json.Marshal(outFrame{"event", control.Error{Reason: control.ReasonInvalidCommand, Message: msg}})
	if err != nil {
		return []byte(`{"frame":"event","body":{"reason":"InvalidCommand","message":"invalid command"}}`)
	}
	return out
}
