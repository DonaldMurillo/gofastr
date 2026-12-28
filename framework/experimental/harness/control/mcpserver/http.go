package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/gate"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

// HTTPHandler serves Server over MCP streamable HTTP: POST for requests, GET for a keepalive stream, DELETE to end a session.
type HTTPHandler struct {
	Server *Server
	// Encoder verifies bearer tokens; nil refuses every request with 503.
	Encoder     *auth.Encoder
	Revocations *auth.RevocationList

	// AllowedHosts are the exact Host headers admitted; empty admits any.
	AllowedHosts []string
	// AllowedOrigins are the exact browser Origins admitted; empty admits none.
	AllowedOrigins []string

	// Seats caps the GET streams per token; nil uses control.DefaultSeatTable.
	Seats    *control.SeatTable
	recheck  time.Duration
	inflight *inflightTable
}

const sseWriteTimeout = 10 * time.Second

var keepaliveTicker = realKeepaliveTicker

// NewHTTPHandler returns an HTTPHandler; with a nil enc it refuses every request with 503.
func NewHTTPHandler(s *Server, enc *auth.Encoder, rl *auth.RevocationList) *HTTPHandler {
	return &HTTPHandler{Server: s, Encoder: enc, Revocations: rl, inflight: newInflightTable()}
}
func httpStatusErr(w http.ResponseWriter, r *http.Request, code int) {
	i18n.HTTPError(w, r, code, i18n.StatusPhrase(code))
}

// ServeHTTP checks Host and Origin, verifies the token and serves POST, GET and DELETE on the MCP endpoint.
func (h *HTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", gate.NoStore)
	if err := gate.CheckHostOrigin(r, h.AllowedHosts, h.AllowedOrigins); err != nil {
		phrase := i18n.ReasonOriginRefused
		if errors.Is(err, gate.ErrHostRefused) {
			phrase = i18n.ReasonCrossOriginHost
		}
		i18n.HTTPError(w, r, http.StatusForbidden, phrase)
		return
	}
	if h.Encoder == nil {
		i18n.HTTPError(w, r, http.StatusServiceUnavailable, reasonNoAuthEncoder)
		return
	}
	c, err := gate.Verify(r, h.Encoder, h.Revocations)
	if err != nil {
		httpStatusErr(w, r, http.StatusUnauthorized)
		return
	}
	sessID := sanitizeSessionID(r.Header.Get("Mcp-Session-Id"))
	if sessID == "" {
		sessID = string(ids.NewSessionID())
	}
	switch r.Method {
	case http.MethodPost:
		h.handlePOST(w, r, sessID, &c)
	case http.MethodGet:
		h.handleGET(w, r, sessID, &c)
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		httpStatusErr(w, r, http.StatusMethodNotAllowed)
	}
}
func sanitizeSessionID(s string) string {
	for i := range len(s) {
		if textsafe.IsControlByte(s[i]) {
			return s[:i]
		}
	}
	return s
}
func (h *HTTPHandler) runPOSTWithRevocation(r *http.Request, s *Server) (bool, error) {
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	verify := func() error { _, err := gate.Verify(r, h.Encoder, h.Revocations); return err }
	var revoked atomic.Bool
	go func() {
		select {
		case <-gate.Revoked(ctx, h.recheck, verify):
			revoked.Store(true)
			cancel(errTokenRevoked)
		case <-ctx.Done():
		}
	}()
	err := s.Serve(ctx)
	return revoked.Load() || verify() != nil, err
}
func (h *HTTPHandler) handlePOST(w http.ResponseWriter, r *http.Request, sessID string, claims *auth.Claims) {
	defer r.Body.Close()
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		i18n.HTTPError(w, r, http.StatusUnsupportedMediaType, i18n.ReasonJSONMediaType)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, gate.MaxCommandBytes))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		httpStatusErr(w, r, http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		i18n.HTTPError(w, r, http.StatusBadRequest, i18n.ReasonBodyUnreadable)
		return
	}
	var out bytes.Buffer
	principal := ids.Principal(claims.JTI)
	s := &Server{
		Mux: h.Server.Mux, Catalog: h.Server.Catalog, IdentityClass: claims.IdentityClass,
		RequiredToken: h.Server.RequiredToken, Claims: claims, principal: principal,
		inflight: h.inflight, owner: [2]string{string(principal), sessID}, httpHeader: r.Header,
		oneMessage: true, in: bytes.NewReader(bytes.TrimSpace(raw)), out: &out,
	}
	if revoked, serveErr := h.runPOSTWithRevocation(r, s); revoked {
		httpStatusErr(w, r, http.StatusUnauthorized)
		return
	} else if serveErr != nil && !errors.Is(serveErr, context.Canceled) && serveErr != io.EOF {
		log.Printf("mcpserver: serve: %v", serveErr)
		httpStatusErr(w, r, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Mcp-Session-Id", sessID)
	resp := bytes.TrimSpace(out.Bytes())
	if len(resp) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	status := http.StatusOK
	if s.envelopeRefused.Load() {
		status = http.StatusBadRequest
	}
	w.WriteHeader(status)
	_, _ = w.Write(resp)
}
func (h *HTTPHandler) handleGET(w http.ResponseWriter, r *http.Request, sessID string, claims *auth.Claims) {
	if rpcErr := mcp.VersionHeaderError(r.Header.Values(mcp.ProtocolVersionHeader), ""); rpcErr != nil {
		body, _ := json.Marshal(mcp.Response{JSONRPC: "2.0", Error: rpcErr}) //gofastr:allow(discardeddecode) a fixed code and message, the header's trimmed value and a string list hold nothing that can fail to encode
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(append(body, '\n'))
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpStatusErr(w, r, http.StatusInternalServerError)
		return
	}
	principal := ""
	if claims != nil {
		principal = string(claims.JTI)
	}
	seat, release, seated := gate.Seat(w, h.Seats, principal)
	if !seated {
		i18n.HTTPError(w, r, http.StatusTooManyRequests, i18n.ReasonTooManyStreams)
		return
	}
	defer release()
	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", gate.NoStore)
	hdr.Set("Connection", "keep-alive")
	hdr.Set("Mcp-Session-Id", sessID)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	rc, ticker := http.NewResponseController(w), keepaliveTicker()
	defer ticker.Stop()
	revoked := gate.Revoked(r.Context(), h.recheck, func() error { _, err := gate.Verify(r, h.Encoder, h.Revocations); return err })
	for {
		select {
		case <-r.Context().Done():
			return
		case <-seat.Done:
			return
		case <-revoked:
			return
		case <-ticker.C:
			_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
			_ = rc.SetWriteDeadline(time.Time{})
		}
	}
}
