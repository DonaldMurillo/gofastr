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
	Seats *control.SeatTable

	recheck time.Duration

	inflight *inflightTable
}

// NewHTTPHandler returns an HTTPHandler; with a nil enc it refuses every request with 503.
func NewHTTPHandler(s *Server, enc *auth.Encoder, rl *auth.RevocationList) *HTTPHandler {
	return &HTTPHandler{
		Server:      s,
		Encoder:     enc,
		Revocations: rl,
		inflight:    newInflightTable(),
	}
}

// ServeHTTP checks Host and Origin, verifies the token and serves POST, GET and DELETE on the MCP endpoint.
func (h *HTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", gate.NoStore)
	switch err := gate.CheckHostOrigin(r, h.AllowedHosts, h.AllowedOrigins); {
	case errors.Is(err, gate.ErrHostRefused):
		i18n.HTTPError(w, r, http.StatusForbidden, i18n.ReasonCrossOriginHost)
		return
	case err != nil:
		i18n.HTTPError(w, r, http.StatusForbidden, i18n.ReasonOriginRefused)
		return
	}
	if h.Encoder == nil {
		i18n.HTTPError(w, r, http.StatusServiceUnavailable, reasonNoAuthEncoder)
		return
	}
	c, err := gate.Verify(r, h.Encoder, h.Revocations)
	if err != nil {
		i18n.HTTPError(w, r, http.StatusUnauthorized, i18n.StatusPhrase(http.StatusUnauthorized))
		return
	}
	claims := &c
	sessID := sanitizeSessionID(r.Header.Get("Mcp-Session-Id"))
	if sessID == "" {
		sessID = string(ids.NewSessionID())
	}
	switch r.Method {
	case http.MethodPost:
		h.handlePOST(w, r, sessID, claims)
	case http.MethodGet:
		h.handleGET(w, r, sessID, claims)
	case http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		i18n.HTTPError(w, r, http.StatusMethodNotAllowed, i18n.StatusPhrase(http.StatusMethodNotAllowed))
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

func (h *HTTPHandler) runPOSTWithRevocation(r *http.Request, s *Server) (revoked bool, err error) {
	postCtx, postCancel := context.WithCancelCause(r.Context())
	defer postCancel(nil)
	verify := func() error { _, err := gate.Verify(r, h.Encoder, h.Revocations); return err }
	var didRevoke atomic.Bool
	revCh := gate.Revoked(postCtx, h.recheck, verify)
	go func() {
		select {
		case <-revCh:
			didRevoke.Store(true)
			postCancel(errTokenRevoked)
		case <-postCtx.Done():
		}
	}()
	err = s.Serve(postCtx)
	if didRevoke.Load() || verify() != nil {
		return true, nil
	}
	return false, err
}

func (h *HTTPHandler) handlePOST(w http.ResponseWriter, r *http.Request, sessID string, claims *auth.Claims) {
	defer r.Body.Close()
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		i18n.HTTPError(w, r, http.StatusUnsupportedMediaType, i18n.ReasonJSONMediaType)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, gate.MaxCommandBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		i18n.HTTPError(w, r, http.StatusRequestEntityTooLarge, i18n.StatusPhrase(http.StatusRequestEntityTooLarge))
		return
	}
	if err != nil {
		i18n.HTTPError(w, r, http.StatusBadRequest, i18n.ReasonBodyUnreadable)
		return
	}
	in := bytes.NewReader(bytes.TrimSpace(raw))
	var out bytes.Buffer
	s := New(h.Server.Mux, h.Server.Catalog)
	s.IdentityClass = claims.IdentityClass
	s.RequiredToken = h.Server.RequiredToken
	s.Claims = claims
	s.principal = ids.Principal(claims.JTI)
	s.inflight = h.inflight
	s.owner = inflightOwner{principal: string(s.principal), session: sessID}
	s.httpHeader = r.Header
	s.oneMessage = true
	s.WithIO(in, &out)
	revoked, serveErr := h.runPOSTWithRevocation(r, s)
	if revoked {
		i18n.HTTPError(w, r, http.StatusUnauthorized, i18n.StatusPhrase(http.StatusUnauthorized))
		return
	}
	if serveErr != nil && !errors.Is(serveErr, context.Canceled) && serveErr != io.EOF {
		log.Printf("mcpserver: serve: %v", serveErr)
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Mcp-Session-Id", sessID)
	resp := bytes.TrimSpace(out.Bytes())
	if len(resp) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if s.envelopeRefused.Load() {
		w.WriteHeader(http.StatusBadRequest)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	_, _ = w.Write(resp)
}

func (h *HTTPHandler) handleGET(w http.ResponseWriter, r *http.Request, sessID string, claims *auth.Claims) {
	if rpcErr := mcp.VersionHeaderError(r.Header.Values(mcp.ProtocolVersionHeader), ""); rpcErr != nil {
		body, _ := json.Marshal(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: rpcErr.Code, Message: rpcErr.Message, Data: rpcErr.Data}}) //gofastr:allow(discardeddecode) a fixed code and message, the header's trimmed value and a string list hold nothing that can fail to encode
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(append(body, '\n'))
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	var principal string
	if claims != nil {
		principal = string(claims.JTI)
	}
	seat, release, seated := gate.Seat(w, h.Seats, principal)
	if !seated {
		i18n.HTTPError(w, r, http.StatusTooManyRequests, i18n.ReasonTooManyStreams)
		return
	}
	defer release()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", gate.NoStore)
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("Mcp-Session-Id", sessID)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	rc := http.NewResponseController(w)
	revoked := gate.Revoked(r.Context(), h.recheck, func() error {
		_, err := gate.Verify(r, h.Encoder, h.Revocations)
		return err
	})
	ticker := keepaliveTicker()
	defer ticker.Stop()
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

const sseWriteTimeout = 10 * time.Second

var keepaliveTicker = realKeepaliveTicker
