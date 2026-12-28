package chat

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
	"github.com/DonaldMurillo/gofastr/kiln/internal/kid"
	"github.com/DonaldMurillo/gofastr/kiln/internal/toolargs"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

const maxChatBody = 4 << 20

//go:embed assets/host.html
var hostHTML string

// WidgetTag returns the cache-busted script tag for the floating panel runtime.
func WidgetTag() string { return widget.RuntimeTag() }

// Server hosts Kiln's auxiliary HTTP endpoints for the chat panel, world state, tool dispatch, and SSE.
type Server struct {
	live  *live.Live
	tools *protocol.Tools
}

// New constructs a chat Server.
func New(l *live.Live, t *protocol.Tools) *Server {
	return &Server{live: l, tools: t}
}

var journaledTools = map[string]bool{
	"set_app_config":      true,
	"set_scaffold":        true,
	"add_entity":          true,
	"update_entity":       true,
	"delete_entity":       true,
	"add_field":           true,
	"delete_field":        true,
	"add_page":            true,
	"delete_page":         true,
	"update_page_element": true,
	"add_hook":            true,
	"delete_hook":         true,
	"add_route":           true,
	"delete_route":        true,
	"add_seed":            true,
	"set_theme":           true,
}

// Mount registers Kiln's CSS, world, status, tool, chat, and SSE routes on r.
func (s *Server) Mount(r *router.Router) {
	r.Get("/kiln/chat/widget.css", http.HandlerFunc(s.serveWidgetCSS))
	r.Get("/kiln/chat/base.css", http.HandlerFunc(s.serveBaseCSS))
	r.Get("/kiln/theme.css", http.HandlerFunc(s.serveThemeCSS))
	r.Get("/kiln/world", sameOriginOnly(http.HandlerFunc(s.serveWorld)))
	r.Get("/kiln/status", sameOriginOnly(http.HandlerFunc(s.serveStatus)))
	r.Post("/kiln/chat/message", sameOriginOnly(http.HandlerFunc(s.serveChatMessage)))
	r.Post("/kiln/tool/{name}", sameOriginOnly(http.HandlerFunc(s.serveToolDispatch)))
	r.Get("/.kiln/events", sameOriginOnly(http.HandlerFunc(s.live.ServeSSE)))
	r.Get("/.kiln/reload.js", http.HandlerFunc(live.ServeReloadJS))
}

// HostHTML returns the static fallback HTML shell targeting http://localhost:8765.
func HostHTML() string {
	return strings.NewReplacer(
		`<script src="/__gofastr/runtime.js"></script>`, WidgetTag()+`<script src="/.kiln/reload.js"></script>`,
		`__KILN_BASE__`, `http://localhost:8765`,
		`__KILN_LEAD__`, defaultEmptyLead,
	).Replace(hostHTML)
}

// HostHTMLForRequest returns the fallback HTML shell with the base URL derived from r.
func HostHTMLForRequest(r *http.Request) string {
	return strings.NewReplacer(
		`<script src="/__gofastr/runtime.js"></script>`, WidgetTag()+`<script src="/.kiln/reload.js"></script>`,
		`__KILN_BASE__`, render.Escape(baseFromRequest(r)),
		`__KILN_LEAD__`, defaultEmptyLead,
	).Replace(hostHTML)
}

// HostHTMLForLive returns a per-request fallback HTML renderer with a world-aware lead paragraph.
func HostHTMLForLive(l *live.Live) func(*http.Request) string {
	return func(r *http.Request) string {
		var lead string
		l.ReadSession(func(sess *journal.Session) { lead = leadForWorld(sess.World) })
		return strings.NewReplacer(
			`<script src="/__gofastr/runtime.js"></script>`, WidgetTag()+`<script src="/.kiln/reload.js"></script>`,
			`__KILN_BASE__`, render.Escape(baseFromRequest(r)),
			`__KILN_LEAD__`, lead,
		).Replace(hostHTML)
	}
}

const defaultEmptyLead = "Empty world. Drive the build by chatting with an agent in the floating panel, or by calling the tool API directly. Every change journals + re-renders live."

func leadForWorld(w *world.World) string {
	if w == nil {
		return defaultEmptyLead
	}
	parts := []string{}
	if n := len(w.Entities); n > 0 {
		parts = append(parts, pluralize(n, "entity", "entities"))
	}
	if n := len(w.Pages); n > 0 {
		parts = append(parts, pluralize(n, "page", "pages"))
	}
	if n := len(w.Routes); n > 0 {
		parts = append(parts, pluralize(n, "custom route", "custom routes"))
	}
	if len(parts) == 0 {
		return defaultEmptyLead
	}
	return strings.Join(parts, " · ") + " live. Open the floating panel to keep building, or visit /kiln/world for the IR."
}

func baseFromRequest(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (s *Server) serveWidgetCSS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, widgetCSS())
}

func (s *Server) serveBaseCSS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, baseCSS())
}

func (s *Server) serveThemeCSS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	var css string
	s.live.ReadSession(func(sess *journal.Session) {
		app := sess.World.App
		css = pageCSSFor(&app)
	})
	fmt.Fprint(w, css)
}

func (s *Server) serveStatus(w http.ResponseWriter, r *http.Request) {
	want := parseStatusFields(r.URL.Query().Get("fields"))
	recentN := parseRecentN(r.URL.Query().Get("recent_n"))

	var buf bytes.Buffer
	var encErr error
	s.live.ReadSession(func(sess *journal.Session) {
		encErr = json.NewEncoder(&buf).Encode(buildStatusPayload(sess, want, recentN))
	})
	if encErr != nil {
		log.Printf("kiln: status response could not be encoded: %v", encErr)
		http.Error(w, "the status could not be encoded", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(buf.Bytes())
}

func parseStatusFields(raw string) map[string]bool {
	want := map[string]bool{}
	if raw == "" {
		for _, f := range []string{"counts", "last_user", "last_assistant", "pending_plans", "recent"} {
			want[f] = true
		}
		return want
	}
	for f := range strings.SplitSeq(raw, ",") {
		if f = strings.TrimSpace(f); f != "" {
			want[f] = true
		}
	}
	return want
}

func parseRecentN(raw string) int {
	if raw == "" {
		return 10
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 10
	}
	return min(n, 200)
}

func buildStatusPayload(sess *journal.Session, want map[string]bool, recentN int) map[string]any {
	out := map[string]any{}
	if want["counts"] {
		out["counts"] = statusCounts(sess)
	}
	if want["last_user"] || want["last_assistant"] {
		addLastChatEvents(out, sess.Chat, want)
	}
	if want["pending_plans"] {
		out["pending_plans"] = pendingPlans(sess.Plans)
	}
	if want["recent"] {
		out["recent"] = sess.Chat[max(len(sess.Chat)-recentN, 0):]
	}
	addRedactedWorldFields(out, sess.World, want)
	if want["plans"] {
		out["plans"] = sess.Plans
	}
	if want["chat"] {
		out["chat"] = sess.Chat
	}
	return out
}

func statusCounts(sess *journal.Session) map[string]int {
	return map[string]int{
		"entities": len(sess.World.Entities),
		"pages":    len(sess.World.Pages),
		"hooks":    len(sess.World.Hooks),
		"routes":   len(sess.World.Routes),
		"seeds":    len(sess.World.Seeds),
		"plans":    len(sess.Plans),
		"chat":     len(sess.Chat),
	}
}

func addLastChatEvents(out map[string]any, chat []journal.ChatEvent, want map[string]bool) {
	var lastUser, lastAssistant *journal.ChatEvent
	for _, e := range slices.Backward(chat) {
		if lastUser == nil && e.Kind == journal.KindChatUser {
			cp := e
			lastUser = &cp
		}
		if lastAssistant == nil && e.Kind == journal.KindChatAssistant {
			cp := e
			lastAssistant = &cp
		}
		if lastUser != nil && lastAssistant != nil {
			break
		}
	}
	if want["last_user"] {
		out["last_user"] = lastUser
	}
	if want["last_assistant"] {
		out["last_assistant"] = lastAssistant
	}
}

func pendingPlans(plans map[string]*journal.Plan) []*journal.Plan {
	pending := []*journal.Plan{}
	for _, p := range plans {
		if !p.Approved && !p.Rejected {
			pending = append(pending, p)
		}
	}
	return pending
}

func addRedactedWorldFields(out map[string]any, w *world.World, want map[string]bool) {
	if !want["world"] && !want["app"] {
		return
	}
	redacted := world.Redacted(w)
	if want["world"] {
		out["world"] = redacted
	}
	if want["app"] && redacted != nil {
		out["app"] = redacted.App
	}
}

func (s *Server) serveWorld(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	var encErr error
	s.live.ReadSession(func(sess *journal.Session) {
		resp := map[string]any{
			"world": world.Redacted(sess.World),
			"session": map[string]any{
				"chat":  sess.Chat,
				"plans": sess.Plans,
			},
		}
		enc := json.NewEncoder(&buf)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		encErr = enc.Encode(resp)
	})
	if encErr != nil {
		log.Printf("kiln: world response could not be encoded: %v", encErr)
		http.Error(w, "the world could not be encoded", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(buf.Bytes())
}

func (s *Server) serveChatMessage(w http.ResponseWriter, r *http.Request) {
	var args protocol.ChatArgs
	r.Body = http.MaxBytesReader(w, r.Body, maxChatBody)
	if err := handler.DecodeStrict(r.Body, &args); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	res := s.tools.Chat(r.Context(), args)
	writeResult(w, res)
}

func (s *Server) serveToolDispatch(w http.ResponseWriter, r *http.Request) {
	name := router.Param(r, "name")
	if name == "" {
		http.Error(w, "missing tool name", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxChatBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}

	var callID string
	if journaledTools[name] {
		var args map[string]any
		if len(body) > 0 {
			if err := toolargs.Decode(body, &args); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		callID = s.nextCallID()
		_ = s.applyEntry(journal.KindToolCall, journal.ToolCallPayload{
			CallID: callID,
			Name:   name,
			Args:   maskCredentialArgs(args),
		})
	}

	res, err := s.dispatch(r.Context(), name, body)
	if err != nil {
		if callID != "" {
			_ = s.applyEntry(journal.KindToolResult, journal.ToolResultPayload{
				CallID: callID,
				OK:     false,
				Error:  err.Error(),
				Kind:   "validation",
			})
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if callID != "" {
		_ = s.applyEntry(journal.KindToolResult, journal.ToolResultPayload{
			CallID: callID,
			OK:     res.OK,
			Result: res.Result,
			Error:  res.Error,
			Kind:   res.Kind,
			Hint:   res.Hint,
		})
	}
	writeResult(w, res)
}

func maskCredentialArgs(args map[string]any) map[string]any {
	if args == nil {
		return nil
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		out[k] = maskCredentialValue(k, v)
	}
	return out
}

func maskCredentialValue(key string, v any) any {
	switch {
	case strings.EqualFold(key, "jwt_secret"), strings.EqualFold(key, "seed_password"):
		if v == nil {
			return nil
		}
		return world.RedactedSecret
	case strings.EqualFold(key, "db_url"):
		if s, ok := v.(string); ok && dsnredact.HasSecret(s) {
			return world.RedactedSecret
		}
		return v
	}
	if m, ok := v.(map[string]any); ok {
		return maskCredentialArgs(m)
	}
	return v
}

func (s *Server) nextCallID() string {
	return "c" + kid.Hex(16)
}

func (s *Server) applyEntry(kind journal.Kind, payload any) error {
	id := kid.Hex(16)
	entry, err := journal.NewEntry(id, time.Now().UTC(), kind, "", payload)
	if err != nil {
		return err
	}
	return s.live.Apply(entry)
}

func writeResult(w http.ResponseWriter, res protocol.Result) {
	b, err := json.Marshal(res)
	if err != nil {
		log.Printf("kiln: tool result could not be encoded: %v", err)
		http.Error(w, "the result could not be encoded", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(append(b, '\n'))
}

func (s *Server) dispatch(ctx context.Context, name string, body []byte) (protocol.Result, error) {
	return toolargs.Call(ctx, s.tools, name, body)
}
