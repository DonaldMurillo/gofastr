package framework

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/access"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
)

// DefaultLiveAdminIntrospectionPath is the read-only HTTP discovery path
// mounted by WithLiveAdminIntrospection unless DisableHTTP is true.
const DefaultLiveAdminIntrospectionPath = "/.admin/introspect"

// LiveAdminIntrospectionToolName is the read-only MCP tool name registered by
// WithLiveAdminIntrospection.
const LiveAdminIntrospectionToolName = "admin_introspect"

// LiveAdminIntrospectionConfig configures WithLiveAdminIntrospection.
// The zero value requires an authenticated caller with the "admin" role
// (narrowed by access.RoleScope("admin") when scope-restricted), redacts
// sensitive data, audits every access attempt, and exposes both the
// admin_introspect MCP tool and read-only HTTP endpoints at
// DefaultLiveAdminIntrospectionPath.
type LiveAdminIntrospectionConfig struct {
	// Roles lists the system administrator roles permitted to discover and
	// read live introspection diagnostics. Empty defaults to []string{"admin"}
	// unless Authorize is set, in which case Authorize replaces that role
	// check for callers without a scope restriction. Set Roles to
	// []string{"admin"} to require both the admin role and Authorize.
	// A scope-restricted caller must also hold access.RoleScope for an
	// admitting role.
	Roles []string

	// Authorize optionally provides a custom system-administrator check run
	// after authentication (handler.GetUser), embed-grant refusal,
	// access.Decider checks, and scope narrowing. When Roles is empty,
	// Authorize replaces the default "admin" role check for unscoped callers
	// while scope-restricted callers still require access.RoleScope("admin"),
	// matching WithDebugAuthorize. Returning an error or panicking denies
	// access (fail closed).
	Authorize func(ctx context.Context) error

	// Redact optionally transforms a shallow copy of each diagnostic section
	// payload after built-in sensitive-data redaction. Panics or unencodable
	// results fail closed with a redacted placeholder.
	Redact func(section string, payload map[string]any) map[string]any

	// Audit is an optional callback notified on every HTTP discovery or
	// section read attempt (both allowed and denied), every authorized MCP
	// discovery (tools/list and omitted-section admin_introspect calls), and
	// every MCP tools/call dispatched to admin_introspect (allowed, denied,
	// or invalid schema arguments). Malformed JSON-RPC envelopes (such as
	// non-object or null arguments) are rejected by core/mcp before tool
	// lookup; unauthorized callers and SSE notification checks are filtered
	// without emitting audit events so shared /mcp endpoints do not flood
	// audit storage.
	Audit func(ctx context.Context, event LiveAdminIntrospectionAuditEvent)

	// DisableHTTP skips mounting the read-only HTTP routes
	// (/.admin/introspect and /.admin/introspect/{section}), leaving only
	// the admin_introspect MCP tool registered. Pair DisableHTTP with
	// WithMCP() (or mount app.MCP on a custom transport); initialization logs
	// a warning if DisableHTTP is set while /mcp is not mounted.
	DisableHTTP bool
}

// LiveAdminIntrospectionAuditEvent records an access check or read on the
// live administrator introspection surface.
type LiveAdminIntrospectionAuditEvent struct {
	Surface string // "http" or "mcp"
	Action  string // "discover", "call", "read", "unknown_section", or section name
	ActorID string // scrubbed authenticated actor ID, or "" when unauthenticated
	Allowed bool
	Reason  string // empty when allowed; short refusal category when denied
}

// WithLiveAdminIntrospection enables the read-only, system-administrator-gated,
// redacted, and audited diagnostic surface for live servers. It is off by
// default and independent of development mode (GOFASTR_DEV, GOFASTR_DEV_MCP,
// and GOFASTR_DEV_MCP_EXPOSE never enable it).
//
// Both discovery and use require an authenticated system administrator and fail
// closed whenever identity or authorization is unavailable. Development tools
// (contracts_verify, contracts_fix) and mutating controls (app_module_enable,
// app_module_disable) are never part of this surface.
func WithLiveAdminIntrospection(cfg LiveAdminIntrospectionConfig) AppOption {
	copied := cfg
	copied.Roles = slices.Clone(cfg.Roles)
	return func(a *App) {
		a.liveAdminIntrospection = &copied
	}
}

type liveIntrospectionSection struct {
	name        string
	description string
	collect     func(ctx context.Context) map[string]any
}

func (a *App) liveIntrospectionSections() []liveIntrospectionSection {
	return []liveIntrospectionSection{
		{
			name:        "runtime",
			description: "Process runtime summary: Go version, uptime, CPU cores, goroutine and leak counts (no stacks), memory stats, and registered surface counts.",
			collect:     a.liveSectionRuntime,
		},
		{
			name:        "readiness",
			description: "Run registered readiness checks with error details redacted.",
			collect:     a.liveSectionReadiness,
		},
		{
			name:        "config",
			description: "Non-secret operational configuration snapshot (app name, role, timeouts, and wiring flags).",
			collect:     a.liveSectionConfig,
		},
		{
			name:        "routes",
			description: "Registered HTTP route methods and patterns.",
			collect:     a.liveSectionRoutes,
		},
		{
			name:        "modules",
			description: "Registered modules, manifest metadata, enabled state, and surface counts (read-only).",
			collect:     a.liveSectionModules,
		},
		{
			name:        "plugins",
			description: "Registered plugin names.",
			collect:     a.liveSectionPlugins,
		},
		{
			name:        "batteries",
			description: "Registered batteries, declared dependencies, and initialization state.",
			collect:     a.liveSectionBatteries,
		},
		{
			name:        "routines",
			description: "Registered stored routines with dialect, checksum, ledger state, and liveness (no SQL bodies).",
			collect:     a.liveSectionRoutines,
		},
		{
			name:        "unmounted",
			description: "Unmounted framework package copies compiled into this binary.",
			collect:     a.liveSectionUnmounted,
		},
	}
}

func (a *App) liveIntrospectionSectionNames() []string {
	sections := a.liveIntrospectionSections()
	names := make([]string, len(sections))
	for i, s := range sections {
		names[i] = s.name
	}
	return names
}

func (a *App) lookupLiveIntrospectionSection(name string) (liveIntrospectionSection, bool) {
	for _, s := range a.liveIntrospectionSections() {
		if s.name == name {
			return s, true
		}
	}
	return liveIntrospectionSection{}, false
}

func (a *App) registerLiveAdminIntrospection() error {
	if err := a.registerLiveAdminMCPTool(); err != nil {
		return err
	}
	if a.liveAdminIntrospection.DisableHTTP {
		if !a.mcpAutoMount && !a.routerHasMCPRoute() {
			a.Logger().Warn("WithLiveAdminIntrospection has DisableHTTP enabled but /mcp is not mounted: admin_introspect will be unreachable over HTTP; add framework.WithMCP() or mount app.MCP on a transport")
		}
		return nil
	}
	if a.liveAdminHTTPMounted.CompareAndSwap(false, true) {
		a.registerLiveAdminHTTPRoutes()
	}
	return nil
}

func (a *App) liveAdminMCPInputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"section": map[string]any{
				"type":        "string",
				"description": "Diagnostic section to inspect; omit to list available read-only sections.",
				"enum":        a.liveIntrospectionSectionNames(),
			},
		},
		"additionalProperties": false,
	}
}

func (a *App) registerLiveAdminMCPTool() error {
	desc := "Read-only, redacted, audited diagnostics for live servers. " +
		"Requires an authenticated system administrator. Omit section to discover available sections, " +
		"or pass a section name to read that diagnostic snapshot."
	if err := a.MCP.RegisterTool(
		LiveAdminIntrospectionToolName,
		desc,
		a.liveAdminMCPInputSchema(),
		a.toolLiveAdminIntrospect,
		readOnlyToolHints(),
		mcp.WithLaxArgs(),
		mcp.WithToolGate(a.liveAdminMCPGate),
	); err != nil {
		return fmt.Errorf("framework: register MCP live admin introspection tool %q: %w", LiveAdminIntrospectionToolName, err)
	}
	return nil
}

var (
	reasonLiveIntrospectForbidden = i18n.Define("error.live_introspection.forbidden", "forbidden")
	reasonLiveIntrospectNotFound  = i18n.Define("error.live_introspection.not_found", "not found")
	reasonLiveIntrospectInternal  = i18n.Define("error.live_introspection.internal", "internal server error")
)

func (a *App) liveAdminMCPGate(ctx context.Context) error {
	status, reason := a.authorizeLiveAdmin(ctx)
	if status == http.StatusOK {
		if mcp.IsListingCheck(ctx) {
			a.auditLiveAdminIntrospection(ctx, "mcp", "discover", true, "")
		}
		return nil
	}
	if !mcp.IsListingCheck(ctx) && !mcp.IsNotificationCheck(ctx) {
		a.auditLiveAdminIntrospection(ctx, "mcp", "call", false, reason)
	}
	return errors.New("live admin introspection denied")
}

func (a *App) toolLiveAdminIntrospect(ctx context.Context, params map[string]any) (any, error) {
	if params != nil {
		if err := mcp.ValidateToolArguments(a.liveAdminMCPInputSchema(), params); err != nil {
			a.auditLiveAdminIntrospection(ctx, "mcp", "invalid_args", true, "invalid_args")
			return nil, &mcp.RPCError{Code: mcp.ErrInvalidParams, Message: err.Error()}
		}
	}
	sectionName, _ := params["section"].(string)
	if sectionName == "" {
		a.auditLiveAdminIntrospection(ctx, "mcp", "discover", true, "")
		return a.liveIntrospectionDiscoveryPayload(false), nil
	}
	sec, _ := a.lookupLiveIntrospectionSection(sectionName)
	payload := a.collectRedactedLiveSection(ctx, sec)
	a.auditLiveAdminIntrospection(ctx, "mcp", sec.name, true, "")
	return payload, nil
}

func (a *App) registerLiveAdminHTTPRoutes() {
	a.router.Get(DefaultLiveAdminIntrospectionPath, http.HandlerFunc(a.handleLiveAdminDiscover))
	a.router.Get(DefaultLiveAdminIntrospectionPath+"/{section}", http.HandlerFunc(a.handleLiveAdminSection))
}

func (a *App) handleLiveAdminDiscover(w http.ResponseWriter, r *http.Request) {
	setLiveAdminSecurityHeaders(w)
	status, reason := a.authorizeLiveAdmin(r.Context())
	if status != http.StatusOK {
		a.auditLiveAdminIntrospection(r.Context(), "http", "discover", false, reason)
		writeLiveAdminHTTPError(w, r, status)
		return
	}
	a.auditLiveAdminIntrospection(r.Context(), "http", "discover", true, "")
	a.writeLiveAdminJSON(w, r, a.liveIntrospectionDiscoveryPayload(true))
}

func (a *App) handleLiveAdminSection(w http.ResponseWriter, r *http.Request) {
	setLiveAdminSecurityHeaders(w)
	status, reason := a.authorizeLiveAdmin(r.Context())
	if status != http.StatusOK {
		a.auditLiveAdminIntrospection(r.Context(), "http", "read", false, reason)
		writeLiveAdminHTTPError(w, r, status)
		return
	}
	sectionName := strings.TrimSpace(r.PathValue("section"))
	sec, ok := a.lookupLiveIntrospectionSection(sectionName)
	if !ok {
		a.auditLiveAdminIntrospection(r.Context(), "http", "unknown_section", true, "unknown_section")
		writeLiveAdminHTTPError(w, r, http.StatusNotFound)
		return
	}
	payload := a.collectRedactedLiveSection(r.Context(), sec)
	a.auditLiveAdminIntrospection(r.Context(), "http", sec.name, true, "")
	a.writeLiveAdminJSON(w, r, payload)
}

func writeLiveAdminHTTPError(w http.ResponseWriter, r *http.Request, status int) {
	switch status {
	case http.StatusUnauthorized:
		handler.WriteError(w, r, handler.Fail(http.StatusUnauthorized, handler.ReasonAuthenticationRequired))
	case http.StatusForbidden:
		handler.WriteError(w, r, handler.Fail(http.StatusForbidden, reasonLiveIntrospectForbidden))
	case http.StatusNotFound:
		handler.WriteError(w, r, handler.Fail(http.StatusNotFound, reasonLiveIntrospectNotFound))
	default:
		handler.WriteError(w, r, handler.Fail(http.StatusInternalServerError, reasonLiveIntrospectInternal))
	}
}

func setLiveAdminSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

func (a *App) writeLiveAdminJSON(w http.ResponseWriter, r *http.Request, payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		a.Logger().ErrorContext(r.Context(), "live admin introspection encode failed",
			"error", textsafe.ScrubControlBytes(err.Error()))
		writeLiveAdminHTTPError(w, r, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
	_, _ = w.Write([]byte("\n"))
}

func (a *App) authorizeLiveAdmin(ctx context.Context) (status int, reason string) {
	defer func() {
		if rec := recover(); rec != nil {
			a.Logger().ErrorContext(ctx, "live admin introspection authorization panicked; denying access",
				"panic", textsafe.Recovered(rec))
			status = http.StatusForbidden
			reason = "authorization_unavailable"
		}
	}()
	cfg := a.liveAdminIntrospection
	if cfg == nil {
		return http.StatusNotFound, "disabled"
	}
	if u, ok := handler.GetUser(ctx); !ok || u == nil {
		return http.StatusUnauthorized, "unauthenticated"
	}
	if _, embedded := fembed.GrantFromContext(ctx); embedded {
		return http.StatusForbidden, "embed_grant"
	}
	if deciderDenies(ctx) {
		return http.StatusForbidden, "decider_denied"
	}
	if !liveAdminRolesOrScopeAllowed(ctx, cfg) {
		return http.StatusForbidden, "forbidden"
	}
	if cfg.Authorize != nil {
		if err := cfg.Authorize(ctx); err != nil {
			return http.StatusForbidden, "forbidden"
		}
	}
	return http.StatusOK, ""
}

func liveAdminRolesOrScopeAllowed(ctx context.Context, cfg *LiveAdminIntrospectionConfig) bool {
	if len(cfg.Roles) > 0 {
		return callerHoldsAnyRole(ctx, cfg.Roles)
	}
	if cfg.Authorize != nil {
		return access.ScopeAllows(ctx, access.RoleScope("admin"))
	}
	return callerHoldsAnyRole(ctx, []string{"admin"})
}

func callerHoldsAnyRole(ctx context.Context, roles []string) bool {
	held := callerRoles(ctx)
	for _, r := range roles {
		if r != "" && slices.Contains(held, r) {
			return true
		}
	}
	return false
}

func (a *App) liveIntrospectionDiscoveryPayload(includeHTTPPaths bool) map[string]any {
	sections := a.liveIntrospectionSections()
	out := make([]map[string]any, 0, len(sections))
	for _, s := range sections {
		entry := map[string]any{
			"name":        s.name,
			"description": s.description,
		}
		if includeHTTPPaths {
			entry["path"] = DefaultLiveAdminIntrospectionPath + "/" + s.name
		}
		out = append(out, entry)
	}
	return map[string]any{
		"surface":   "live_admin_introspection",
		"read_only": true,
		"sections":  out,
	}
}

func (a *App) collectRedactedLiveSection(ctx context.Context, sec liveIntrospectionSection) map[string]any {
	redacted := redactDiagnosticMap(sec.collect(ctx))
	if a.liveAdminIntrospection.Redact != nil {
		redacted = a.applyCustomLiveRedact(ctx, sec.name, redacted, a.liveAdminIntrospection.Redact)
	}
	return redacted
}

func (a *App) applyCustomLiveRedact(
	ctx context.Context,
	section string,
	payload map[string]any,
	fn func(string, map[string]any) map[string]any,
) (out map[string]any) {
	failClosed := map[string]any{
		"section":  section,
		"redacted": true,
		"status":   "redaction_failed",
	}
	copied := make(map[string]any, len(payload))
	maps.Copy(copied, payload)
	defer func() {
		if rec := recover(); rec != nil {
			a.Logger().ErrorContext(ctx, "live admin introspection redactor panicked; failing closed",
				"section", section, "panic", textsafe.Recovered(rec))
			out = failClosed
		}
	}()
	res := fn(section, copied)
	if res == nil {
		return map[string]any{}
	}
	if _, err := json.Marshal(res); err != nil {
		return failClosed
	}
	return res
}

func (a *App) liveSectionRuntime(_ context.Context) map[string]any {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return map[string]any{
		"app":             a.Config.Name,
		"go_version":      runtime.Version(),
		"cpu_cores":       runtime.NumCPU(),
		"uptime_ms":       time.Since(startTime).Milliseconds(),
		"goroutines":      runtime.NumGoroutine(),
		"goroutine_leaks": goroutineLeakCount(),
		"memory": map[string]any{
			"alloc_bytes":      m.Alloc,
			"heap_alloc_bytes": m.HeapAlloc,
			"heap_inuse_bytes": m.HeapInuse,
			"sys_bytes":        m.Sys,
			"gc_cycles":        m.NumGC,
			"last_gc_pause_ms": float64(m.PauseNs[(m.NumGC+255)%256]) / 1e6,
		},
		"counts": map[string]any{
			"entities":  len(a.Registry.All()),
			"routes":    len(a.router.Routes()),
			"plugins":   len(a.Plugins.Names()),
			"batteries": len(a.Batteries.Names()),
			"modules":   len(a.Modules().List()),
		},
	}
}

func (a *App) liveSectionReadiness(ctx context.Context) map[string]any {
	return a.readinessSnapshot(ctx)
}

func (a *App) liveSectionConfig(_ context.Context) map[string]any {
	return map[string]any{
		"name":                    a.Config.Name,
		"role":                    string(a.Role()),
		"json_case":               string(a.Config.JSONCase),
		"debug_endpoints":         a.Config.DebugEndpoints,
		"no_llmmd":                a.Config.NoLLMMD,
		"request_timeout_ms":      a.Config.RequestTimeout.Milliseconds(),
		"disable_request_timeout": a.Config.DisableRequestTimeout,
		"http_server_timeouts_ms": a.effectiveServerTimeoutsMs(),
		"readiness_timeout_ms":    a.readinessTimeout().Milliseconds(),
		"db_wired":                a.DB != nil,
		"audit_log_wired":         a.auditTable != "" && a.DB != nil,
		"mcp_mounted":             a.mcpAutoMount || a.routerHasMCPRoute(),
	}
}

func (a *App) liveSectionRoutes(_ context.Context) map[string]any {
	return a.routesSnapshot()
}

func (a *App) liveSectionModules(_ context.Context) map[string]any {
	return a.modulesSnapshot()
}

func (a *App) liveSectionPlugins(_ context.Context) map[string]any {
	return a.pluginsSnapshot()
}

func (a *App) liveSectionBatteries(_ context.Context) map[string]any {
	return a.batteriesSnapshot()
}

func (a *App) liveSectionRoutines(ctx context.Context) map[string]any {
	return a.routinesSnapshot(ctx)
}

func (a *App) liveSectionUnmounted(_ context.Context) map[string]any {
	copies := a.Unmounted()
	out := make([]map[string]any, 0, len(copies))
	for _, c := range copies {
		out = append(out, map[string]any{
			"source":  c.Source,
			"version": c.Version,
			"path":    c.Path,
		})
	}
	return map[string]any{
		"unmounted": out,
		"count":     len(out),
	}
}

const redactedPlaceholder = "[REDACTED]"

var (
	reCookieHeader = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)\b((?:set-)?cookie\s*:\s*)[^\s;]+=[^\s;]*(?:\s*;\s*[^\s;]+(?:=[^\s;]*)?)*`)
	})
	reAuthSchemeSecret = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]+`)
	})
	reInlineKeySecret = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)(['"]?(?:[A-Za-z0-9_-]*[_-])?(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|client[_-]?secret|session[_-]?key|authorization|cookie|set-cookie)(?:[_-][A-Za-z0-9_-]*)?['"]?\s*[:=]\s*)(?:\[REDACTED\][^\s,;'"` + "`" + `}\]]*|"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^\s,;'"` + "`" + `}\]]+)`)
	})
	rePEMPrivateKey = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)
	})
)

func redactDiagnosticString(s string) string {
	s = textsafe.ScrubControlBytes(s)
	s = rePEMPrivateKey().ReplaceAllString(s, redactedPlaceholder)
	s = reCookieHeader().ReplaceAllString(s, "${1}"+redactedPlaceholder)
	s = reAuthSchemeSecret().ReplaceAllString(s, "$1 "+redactedPlaceholder)
	s = reInlineKeySecret().ReplaceAllString(s, "${1}"+redactedPlaceholder)
	s = dsnredact.Redact(s)
	return s
}

func redactDiagnosticMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		if isDefaultSensitiveField(k) {
			out[k] = redactedPlaceholder
			continue
		}
		out[k] = redactDiagnosticValue(v)
	}
	return out
}

func redactDiagnosticValue(v any) any {
	switch x := v.(type) {
	case string:
		return redactDiagnosticString(x)
	case map[string]any:
		return redactDiagnosticMap(x)
	case []map[string]any:
		out := make([]map[string]any, len(x))
		for i, item := range x {
			out[i] = redactDiagnosticMap(item)
		}
		return out
	case []string:
		out := make([]string, len(x))
		for i, item := range x {
			out[i] = redactDiagnosticString(item)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = redactDiagnosticValue(item)
		}
		return out
	default:
		return v
	}
}

func (a *App) liveAdminActorID(ctx context.Context) string {
	var id string
	if a.auditActor != nil {
		id = a.auditActor(ctx)
	} else {
		id = access.UserID(ctx)
	}
	return textsafe.ScrubControlBytes(sanitizeAuditField(id))
}

func (a *App) auditLiveAdminIntrospection(ctx context.Context, surface, action string, allowed bool, reason string) {
	event := LiveAdminIntrospectionAuditEvent{
		Surface: textsafe.ScrubControlBytes(surface),
		Action:  textsafe.ScrubControlBytes(action),
		ActorID: a.liveAdminActorID(ctx),
		Allowed: allowed,
		Reason:  textsafe.ScrubControlBytes(reason),
	}
	a.logLiveAdminAudit(ctx, event)
	a.persistLiveAdminAudit(ctx, event)
	if a.liveAdminIntrospection.Audit != nil {
		a.invokeLiveAdminAuditHook(ctx, event, a.liveAdminIntrospection.Audit)
	}
}

func (a *App) logLiveAdminAudit(ctx context.Context, event LiveAdminIntrospectionAuditEvent) {
	attrs := []any{
		slog.String("surface", event.Surface),
		slog.String("action", event.Action),
		slog.String("actor_id", event.ActorID),
		slog.Bool("allowed", event.Allowed),
	}
	if event.Reason != "" {
		attrs = append(attrs, slog.String("reason", event.Reason))
	}
	if event.Allowed {
		a.Logger().InfoContext(ctx, "live admin introspection access", attrs...)
		return
	}
	a.Logger().WarnContext(ctx, "live admin introspection denied", attrs...)
}

func (a *App) persistLiveAdminAudit(ctx context.Context, event LiveAdminIntrospectionAuditEvent) {
	if a.auditTable == "" || a.DB == nil {
		return
	}
	op := "introspect_deny"
	if event.Allowed {
		op = "introspect_allow"
	}
	diff := map[string]any{
		"surface": event.Surface,
		"action":  event.Action,
		"allowed": event.Allowed,
	}
	if event.Reason != "" {
		diff["reason"] = event.Reason
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	recordID := event.Surface + ":" + event.Action
	if err := AppendAuditEvent(auditCtx, a.DB, a.auditTable, "live_introspection", op, recordID, event.ActorID, diff); err != nil {
		a.Logger().ErrorContext(ctx, "live admin introspection audit write failed",
			"surface", event.Surface, "action", event.Action, "error", textsafe.ScrubControlBytes(err.Error()))
	}
}

func (a *App) invokeLiveAdminAuditHook(
	ctx context.Context,
	event LiveAdminIntrospectionAuditEvent,
	hook func(context.Context, LiveAdminIntrospectionAuditEvent),
) {
	defer func() {
		if rec := recover(); rec != nil {
			a.Logger().ErrorContext(ctx, "live admin introspection audit hook panicked",
				"panic", textsafe.Recovered(rec))
		}
	}()
	hook(ctx, event)
}
