// Package rest serves the HTTP+SSE control transport.
package rest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/gate"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/resources"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/session"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool/builtins"
)

// Server is the HTTP+SSE control transport.
type Server struct {
	Mux         *multiplex.Mux
	Catalog     *resources.Catalog
	Encoder     *auth.Encoder
	Revocations *auth.RevocationList

	Features []string
	// AllowedHosts are the exact Host headers admitted; empty admits any.
	AllowedHosts []string
	// AllowedOrigins are the exact browser Origins admitted; empty admits none.
	AllowedOrigins []string

	// Seats caps the /events streams per token; nil uses control.DefaultSeatTable.
	Seats *control.SeatTable
	// SessionStore, when set, serves GET /v1/sessions?past=true.
	SessionStore session.Store
	handler      http.Handler
	recheck      time.Duration
}
type claimsKey struct{}

func claimsFrom(r *http.Request) (auth.Claims, bool) {
	c, ok := r.Context().Value(claimsKey{}).(auth.Claims)
	return c, ok
}

// Handler returns the routes behind the control gate, built on first call.
func (s *Server) Handler() http.Handler {
	if s.handler != nil {
		return s.handler
	}
	mux := http.NewServeMux()
	for path, fn := range map[string]func(*http.Request) any{
		"/v1/handshake":      func(*http.Request) any { return s.Catalog.Handshake(s.Features) },
		"/v1/health":         func(*http.Request) any { return map[string]any{"status": "ok", "version": control.ProtocolVersion} },
		"/v1/profiles":       func(*http.Request) any { return s.Catalog.ListProfiles() },
		"/v1/providers":      func(r *http.Request) any { return s.Catalog.ListProviders(r.Context()) },
		"/v1/tools":          func(*http.Request) any { return s.Catalog.ListTools() },
		"/v1/skills":         func(*http.Request) any { return s.Catalog.ListSkills() },
		"/v1/slash-commands": func(*http.Request) any { return s.Catalog.ListSlashCommands() },
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, fn(r)) })
	}
	mux.HandleFunc("/v1/sessions", s.handleSessions)
	mux.HandleFunc("/v1/sessions/", s.handleSessionItem)
	s.handler = s.gateMiddleware(mux)
	return s.handler
}
func (s *Server) gateMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", gate.NoStore)
		if err := gate.CheckHostOrigin(r, s.AllowedHosts, s.AllowedOrigins); err != nil {
			reason, msg := "InvalidOrigin", "Origin header not in allowlist"
			if errors.Is(err, gate.ErrHostRefused) {
				reason, msg = "InvalidHost", "Host header not in allowlist"
			}
			writeError(w, http.StatusForbidden, reason, msg)
			return
		}
		if r.URL.Path != "/v1/handshake" && r.URL.Path != "/v1/health" {
			claims, err := gate.Verify(r, s.Encoder, s.Revocations)
			if err != nil {
				writeError(w, http.StatusUnauthorized, control.ReasonTokenExpired, err.Error())
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), claimsKey{}, claims))
		}
		next.ServeHTTP(w, r)
	})
}
func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "")
		return
	}
	claims, ok := claimsFrom(r)
	if !ok {
		writeError(w, http.StatusForbidden, "Forbidden", "no token claims")
		return
	}
	if r.URL.Query().Get("past") == "true" && s.SessionStore != nil {
		past, err := s.SessionStore.ListPastSessions(r.Context(), 50, claims.Sessions)
		if err != nil {
			log.Printf("rest: store: %v", err)
			writeError(w, http.StatusInternalServerError, "StoreError", "store operation failed")
			return
		}
		writeJSON(w, http.StatusOK, slices.DeleteFunc(past, func(p session.PastSession) bool { return !claims.AllowsSession(p.SessionID) }))
		return
	}
	writeJSON(w, http.StatusOK, resources.SessionsAllowed(s.Catalog.ListSessions(), claims))
}
func (s *Server) parseSessionRequest(w http.ResponseWriter, r *http.Request) (ids.SessionID, string, bool) {
	rawID, verb, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/")
	if rawID == "" {
		writeError(w, http.StatusBadRequest, "InvalidPath", "missing session ID")
		return "", "", false
	}
	sessID, err := ids.ParseSession(rawID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidSessionID", err.Error())
		return "", "", false
	}
	if claims, ok := claimsFrom(r); !ok || claims.Authorize("", sessID) != nil {
		writeError(w, http.StatusForbidden, "Forbidden", "token not bound to session")
		return "", "", false
	}
	return sessID, verb, true
}

func strictVerb[T control.Command](bind func(*T, ids.SessionID)) func([]byte, ids.SessionID) (control.Command, error) {
	return func(raw []byte, id ids.SessionID) (control.Command, error) {
		var c T
		if err := handler.UnmarshalStrict(raw, &c); err != nil {
			return nil, err
		}
		bind(&c, id)
		return c, nil
	}
}

type postVerb struct {
	kind   string
	decode func([]byte, ids.SessionID) (control.Command, error)
}

var postVerbs = map[string]postVerb{
	"input": {"SendInput", strictVerb(func(c *control.SendInput, id ids.SessionID) { c.SessionID = id })},
	"cancel": {"CancelTurn", func(_ []byte, id ids.SessionID) (control.Command, error) {
		return control.CancelTurn{SessionID: id}, nil
	}},
	"permission": {"AnswerPermission", strictVerb(func(c *control.AnswerPermission, id ids.SessionID) { c.SessionID = id })},
	"model":      {"SetModel", strictVerb(func(c *control.SetModel, id ids.SessionID) { c.SessionID = id })},
}

func (s *Server) handleSessionItem(w http.ResponseWriter, r *http.Request) {
	sessID, verb, ok := s.parseSessionRequest(w, r)
	if !ok {
		return
	}
	if pv, ok := postVerbs[verb]; r.Method == http.MethodPost && ok {
		s.handlePOST(w, r, sessID, pv)
		return
	}
	if r.Method == http.MethodGet {
		switch verb {
		case "":
			sessions := s.Catalog.ListSessions()
			if idx := slices.IndexFunc(sessions, func(si resources.SessionInfo) bool { return si.SessionID == sessID }); idx >= 0 {
				writeJSON(w, http.StatusOK, sessions[idx])
				return
			}
			writeError(w, http.StatusNotFound, "UnknownSession", "")
			return
		case "events":
			s.handleSSE(w, r, sessID)
			return
		case "tasks":
			items, updated := builtins.TaskListSnapshot(sessID)
			if items == nil {
				items = []builtins.TaskItem{}
			}
			writeJSON(w, http.StatusOK, map[string]any{"tasks": items, "updated": updated})
			return
		}
	}
	writeError(w, http.StatusNotFound, "UnknownRoute", r.Method+" "+r.URL.Path)
}
func (s *Server) handlePOST(w http.ResponseWriter, r *http.Request, sessID ids.SessionID, pv postVerb) {
	defer r.Body.Close()
	claims, ok := claimsFrom(r)
	if !ok || claims.Authorize(pv.kind, sessID) != nil {
		writeError(w, http.StatusForbidden, "Forbidden", "token not permitted for command "+pv.kind)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, gate.MaxCommandBytes))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		writeError(w, http.StatusRequestEntityTooLarge, "BodyTooLarge", "request body exceeds maximum size")
		return
	}
	var cmd control.Command
	if err == nil {
		cmd, err = pv.decode(raw, sessID)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidBody", err.Error())
		return
	}
	c := &restClient{ids.NewClientID(), ids.Principal(claims.JTI), claims.IdentityClass}
	if err := s.Mux.Dispatch(r.Context(), c, cmd); err != nil {
		reason := control.ReasonInvalidCommand
		if _, busy := errors.AsType[*multiplex.TurnInProgressError](err); busy {
			reason = control.ReasonTurnInProgress
		}
		writeError(w, http.StatusConflict, reason, err.Error())
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request, sessID ids.SessionID) {
	eng := s.Mux.EngineFor(sessID)
	if eng == nil {
		writeError(w, http.StatusNotFound, "UnknownSession", "")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "NoFlusher", "")
		return
	}
	since, resume, err := control.ParseEventID(r.Header.Get("Last-Event-ID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidLastEventID", "")
		return
	}
	claims, _ := claimsFrom(r)
	seat, release, ok := gate.Seat(w, s.Seats, string(claims.JTI))
	if !ok {
		writeError(w, http.StatusTooManyRequests, "TooManyStreams", "token already holds the maximum number of concurrent event streams")
		return
	}
	defer release()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var ch <-chan control.EventEnvelope
	if resume {
		ch = eng.Bus.SubscribeSince(ctx, since)
	} else {
		ch = eng.Bus.Subscribe(ctx)
	}
	verify := func() error { _, err := gate.Verify(r, s.Encoder, s.Revocations); return err }
	gate.StreamEvents(ctx, w, flusher, seat, ch, func() bool { return verify() == nil }, gate.Revoked(ctx, s.recheck, verify))
}
func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Cache-Control", gate.NoStore)
	w.Header().Set("Content-Type", "application/json")
	b, err := json.Marshal(body)
	if err != nil {
		log.Printf("harness rest: encode %T: %v", body, err)
		w.WriteHeader(http.StatusInternalServerError)
		//gofastr:allow(rawtext) the control API is an agent contract, writeError's posture: reason is the stable code, message the English detail
		_, _ = w.Write([]byte(`{"reason":"InternalError","message":"the response could not be encoded"}` + "\n"))
		return
	}
	w.WriteHeader(code)
	_, _ = w.Write(append(b, '\n'))
}

//gofastr:allow(rawtext) the control API is an agent contract: reason is its stable code and msg the English detail an agent reads, never a page
func writeError(w http.ResponseWriter, code int, reason, msg string) {
	writeJSON(w, code, control.Error{Reason: reason, Message: msg})
}

var closedEvents = func() chan control.EventEnvelope { ch := make(chan control.EventEnvelope); close(ch); return ch }()

type restClient struct {
	id        ids.ClientID
	principal ids.Principal
	class     control.IdentityClass
}

func (c *restClient) ID() ids.ClientID                                     { return c.id }
func (c *restClient) Principal() ids.Principal                             { return c.principal }
func (c *restClient) IdentityClass() control.IdentityClass                 { return c.class }
func (*restClient) Subscribe(context.Context) <-chan control.EventEnvelope { return closedEvents }
func (*restClient) Send(context.Context, control.Command) error            { return nil }
func (*restClient) Close() error                                           { return nil }
