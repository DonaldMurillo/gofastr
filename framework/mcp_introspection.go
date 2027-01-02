package framework

import (
	"bytes"
	"context"
	"fmt"
	"runtime"
	"runtime/pprof"
	"slices"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// WithMCPIntrospection installs the read-only app_* MCP tools that report
// the running App's routes, plugins, batteries, modules, config,
// readiness, goroutine leaks, routines and unmounted copies.
func WithMCPIntrospection() AppOption { return func(a *App) { a.mcpIntrospection = true } }

type mcpToolSpec struct {
	name        string
	description string
	schema      map[string]any
	handler     mcp.ToolHandler
	hints       mcp.ToolOption // per-tool annotations, after the shared options
}

func snapshotTool(fn func() map[string]any) mcp.ToolHandler {
	return func(_ context.Context, _ map[string]any) (any, error) { return fn(), nil }
}

func ctxSnapshotTool(fn func(context.Context) map[string]any) mcp.ToolHandler {
	return func(ctx context.Context, _ map[string]any) (any, error) { return fn(ctx), nil }
}

func noCtxSection(fn func() map[string]any) func(context.Context) map[string]any {
	return func(_ context.Context) map[string]any { return fn() }
}

func (a *App) registerBuiltinTools(kind string, tools []mcpToolSpec, opts ...mcp.ToolOption) error {
	return a.registerBuiltinToolsOn(a.MCP, kind, tools, opts...)
}

func (a *App) registerBuiltinToolsOn(srv *mcp.Server, kind string, tools []mcpToolSpec, opts ...mcp.ToolOption) error {
	for _, t := range tools {
		if a.devInspect.adds(t.name) || a.skipDevEntityMCPCollision(t.name) {
			continue
		}
		toolOpts := opts
		if t.hints != nil {
			toolOpts = append(slices.Clip(opts), t.hints)
		}
		if err := srv.RegisterTool(t.name, t.description, t.schema, t.handler, toolOpts...); err != nil {
			return fmt.Errorf("framework: register MCP %s %q: %w", kind, t.name, err)
		}
	}
	return nil
}

func (a *App) introspectionToolOptions() []mcp.ToolOption {
	opts := []mcp.ToolOption{readOnlyToolHints()}
	if a.mcpIntrospectionDevImplied {
		opts = append(opts, mcp.WithDevImplied())
	}
	return opts
}

func (a *App) registerIntrospectionTools() error {
	return a.registerIntrospectionToolsOn(a.MCP)
}

func (a *App) registerIntrospectionToolsOn(srv *mcp.Server) error {
	obj := func() map[string]any { return map[string]any{"type": "object"} }
	tools := []mcpToolSpec{
		{
			name:        "app_routes",
			description: "List every HTTP route registered on the App's router. Each entry has method (GET/POST/…) and pattern (Go 1.22 ServeMux syntax). Use to discover the surface area before issuing requests.",
			schema:      obj(),
			handler:     snapshotTool(a.routesSnapshot),
		},
		{
			name:        "app_plugins",
			description: "List registered plugin names in registration order. Plugins are lightweight modules: see app_batteries for heavier modules with dependency declarations.",
			schema:      obj(),
			handler:     snapshotTool(a.pluginsSnapshot),
		},
		{
			name:        "app_batteries",
			description: "List registered batteries with their dependency declarations and initialized state. Batteries are heavyweight modules with dependency-ordered Init and optional OnStart/OnStop lifecycle.",
			schema:      obj(),
			handler:     snapshotTool(a.batteriesSnapshot),
		},
		{
			name:        "app_modules",
			description: "List registered modules with their manifest metadata (version, description, dependencies, migration group), enabled state, and owned surface counts (routes, entities, MCP tools). Modules are batteries that carry a manifest and support runtime enable/disable.",
			schema:      obj(),
			handler:     snapshotTool(a.modulesSnapshot),
		},
		{
			name:        "app_config",
			description: "Return the current AppConfig snapshot: Name, JSONCase, DebugEndpoints, NoLLMMD, RequestTimeout, DisableRequestTimeout, and the resolved http.Server connection timeouts (read_header/read/write/idle in ms). Read-only.",
			schema:      obj(),
			handler:     snapshotTool(a.configSnapshot),
		},
		{
			name:        "app_readiness",
			description: "Run every registered readiness check (the same set /readyz consults) and return per-check status. Use to verify the app is ready to serve traffic before issuing real requests.",
			schema:      obj(),
			handler:     ctxSnapshotTool(a.readinessSnapshot),
		},
		{
			name:        "app_goroutine_leaks",
			description: "Report goroutines the Go runtime has proven leaked — blocked forever on channels or sync primitives nothing can reach (the goroutineleak profile). Returns count plus the leaked stacks; zero is healthy, a count that grows across calls means a worker or stream is being abandoned. Read-only.",
			schema:      obj(),
			handler:     a.toolGoroutineLeaks,
		},
		{
			name:        "app_routines",
			description: "List every registered stored routine (function / procedure / trigger / view-as-routine) with its name, declared dialect (empty = all), sha256 checksum of the Up body, ledger state (present | drifted | missing | skipped_for_dialect | unknown; skipped_for_dialect means the routine's declared dialect doesn't match the active DB engine), and best-effort liveness (does the object exist in pg_proc / pg_views on Postgres, unknown on SQLite). Read-only. Use to verify a routine body change has propagated, or to spot a routine the code still registers but the boot no longer applies.",
			schema:      obj(),
			handler:     ctxSnapshotTool(a.routinesSnapshot),
		},
		{
			name:        "app_unmounted",
			description: "List the gofastr packages this binary carries as unmounted copies (made with gofastr unmount): each with source (the upstream import path), version (the gofastr release copied, or dev) and path (the copy's import path in the app). A copy no longer receives framework fixes on upgrade. Read-only.",
			schema:      obj(),
			handler:     snapshotTool(a.unmountedSnapshot),
		},
	}
	return a.registerBuiltinToolsOn(srv, "tool", tools, a.introspectionToolOptions()...)
}

func (a *App) routesSnapshot() map[string]any {
	routes := a.router.Routes()
	out := make([]map[string]any, 0, len(routes))
	for _, r := range routes {
		out = append(out, map[string]any{"method": r.Method, "pattern": r.Pattern})
	}
	return map[string]any{"routes": out, "count": len(out)}
}

func (a *App) pluginsSnapshot() map[string]any {
	names := a.Plugins.Names()
	return map[string]any{"plugins": names, "count": len(names)}
}

func (a *App) batteriesSnapshot() map[string]any {
	names := a.Batteries.Names()
	out := make([]map[string]any, 0, len(names))
	for _, n := range names {
		entry := a.Batteries.entries[n]
		if entry == nil {
			continue
		}
		out = append(out, map[string]any{
			"name":        n,
			"deps":        append([]string{}, entry.deps...),
			"initialized": entry.initialized,
		})
	}
	return map[string]any{"batteries": out, "count": len(out)}
}

func (a *App) modulesSnapshot() map[string]any {
	mods := a.Modules().List()
	out := make([]map[string]any, 0, len(mods))
	for _, m := range mods {
		out = append(out, map[string]any{
			"name":            m.Name,
			"version":         m.Version,
			"description":     m.Description,
			"depends_on":      m.DependsOn,
			"migration_group": m.MigrationGroup,
			"enabled":         m.Enabled,
			"entity_count":    m.EntityCount,
			"route_count":     m.RouteCount,
			"tool_count":      m.ToolCount,
		})
	}
	return map[string]any{"modules": out, "count": len(out)}
}

func (a *App) configSnapshot() map[string]any {
	return map[string]any{
		"name":                    a.Config.Name,
		"json_case":               string(a.Config.JSONCase),
		"debug_endpoints":         a.Config.DebugEndpoints,
		"no_llmmd":                a.Config.NoLLMMD,
		"request_timeout_ms":      a.Config.RequestTimeout.Milliseconds(),
		"disable_request_timeout": a.Config.DisableRequestTimeout,
		"http_server_timeouts_ms": a.effectiveServerTimeoutsMs(),
	}
}

func (a *App) effectiveServerTimeoutsMs() map[string]int64 {
	rh, r, w, idle := defaultServerReadHeaderTimeout, defaultServerReadTimeout, defaultServerWriteTimeout, defaultServerIdleTimeout
	a.serverMu.Lock()
	if srv := a.server; srv != nil {
		rh, r, w, idle = srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout
	}
	a.serverMu.Unlock()
	return map[string]int64{
		"read_header_ms": rh.Milliseconds(),
		"read_ms":        r.Milliseconds(),
		"write_ms":       w.Milliseconds(),
		"idle_ms":        idle.Milliseconds(),
	}
}

func (a *App) toolGoroutineLeaks(_ context.Context, _ map[string]any) (any, error) {
	p := pprof.Lookup("goroutineleak")
	if p == nil {
		return nil, fmt.Errorf("goroutineleak profile unavailable in this runtime")
	}
	runtime.GC()
	var buf bytes.Buffer
	if err := p.WriteTo(&buf, 1); err != nil {
		return nil, err
	}
	const maxStackBytes = 64 << 10
	stacks := buf.String()
	truncated := len(stacks) > maxStackBytes
	if truncated {
		stacks = stacks[:maxStackBytes]
	}
	return map[string]any{"count": p.Count(), "stacks": stacks, "truncated": truncated}, nil
}

func (a *App) readinessSnapshot(ctx context.Context) map[string]any {
	resp := a.probeReadiness(ctx, false)
	out := make([]map[string]any, 0, len(resp.Checks))
	if resp.Status == "draining" {
		return map[string]any{"ready": false, "reason": "draining", "checks": out}
	}
	if len(resp.Checks) == 0 {
		return map[string]any{"ready": false, "reason": "no readiness checks registered", "checks": out}
	}
	for _, c := range resp.Checks {
		entry := map[string]any{"name": c.Name, "status": c.Status, "duration_ms": c.DurMS}
		if c.Error != "" {
			entry["error"] = c.Error
		}
		out = append(out, entry)
	}
	return map[string]any{"ready": resp.Status == "ready", "checks": out}
}

func (a *App) routinesSnapshot(ctx context.Context) map[string]any {
	registered := a.migrationRoutines
	out := make([]map[string]any, 0, len(registered))

	if a.DB == nil {
		for _, r := range registered {
			out = append(out, map[string]any{
				"name":         r.Name,
				"dialect":      migrate.DialectLabel(r.Dialect),
				"checksum":     migrate.RoutineChecksum(r),
				"ledger_state": "unknown",
				"liveness":     "unknown",
			})
		}
		return map[string]any{
			"routines": out,
			"count":    len(out),
			"db_wired": false,
		}
	}

	dialect, dialectErr := a.txDialect()
	ledger, ledgerRead := map[string]string{}, false
	if dialectErr == nil {
		ledger, ledgerRead = a.readRoutineLedger(ctx, dialect)
	}

	for _, r := range registered {
		newSum := migrate.RoutineChecksum(r)
		entry := map[string]any{
			"name":     r.Name,
			"dialect":  migrate.DialectLabel(r.Dialect),
			"checksum": newSum,
		}
		if dialectErr == nil && r.Dialect != "" && r.Dialect != dialect {
			entry["ledger_state"] = "skipped_for_dialect"
		} else if !ledgerRead {
			entry["ledger_state"] = "unknown"
		} else if oldSum, ok := ledger[r.Name]; ok {
			if oldSum == newSum {
				entry["ledger_state"] = "present"
			} else {
				entry["ledger_state"] = "drifted"
			}
		} else {
			entry["ledger_state"] = "missing"
		}
		entry["liveness"] = a.probeRoutineLiveness(ctx, r.Name, dialect)
		out = append(out, entry)
	}

	return map[string]any{
		"routines": out,
		"count":    len(out),
		"db_wired": true,
	}
}

func (a *App) readRoutineLedger(ctx context.Context, dialect migrate.Dialect) (map[string]string, bool) {
	ledger := map[string]string{}
	rows, err := a.DB.QueryContext(ctx, `SELECT name, checksum FROM gofastr_routines`)
	if err != nil {
		exists, xerr := migrate.TableExistsBulk(ctx, a.DB, []string{"gofastr_routines"}, dialect)
		return ledger, xerr == nil && !exists["gofastr_routines"]
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name, checksum string
		if err := rows.Scan(&name, &checksum); err != nil {
			return nil, false
		}
		ledger[name] = checksum
	}
	if rows.Err() != nil {
		return nil, false
	}
	return ledger, true
}

func (a *App) probeRoutineLiveness(ctx context.Context, name string, dialect migrate.Dialect) string {
	switch dialect {
	case migrate.DialectPostgres:
		const q = `SELECT EXISTS (
				SELECT 1 FROM pg_proc WHERE proname = $1
				UNION ALL
				SELECT 1 FROM pg_views WHERE viewname = $1
			)`
		var exists bool
		err := a.DB.QueryRowContext(ctx, q, name).Scan(&exists)
		if err != nil {
			return "unknown"
		}
		if exists {
			return "present"
		}
		return "absent"
	default:
		return "unknown"
	}
}

func (a *App) runMCPRegistrars() error {
	if a.mcpRegistrarsRan {
		return nil
	}
	for _, register := range a.mcpRegistrars {
		if err := register(a.MCP); err != nil {
			return fmt.Errorf("register MCP tools: %w", err)
		}
	}
	a.mcpRegistrarsRan = true
	return nil
}

// scratchMCPServerForDiscovery builds a throwaway *mcp.Server populated from
// configured registrars, MCP apps, and explicit introspection tools so a
// pre-boot ExportStatic can inspect anonymous capabilities without mutating
// a.MCP or consuming mcpRegistrarsRan before InitPlugins runs.
func (a *App) scratchMCPServerForDiscovery() *mcp.Server {
	scratch := mcp.NewServer()
	if a.mcpGate != nil {
		scratch.SetGate(a.mcpGate)
	}
	for _, register := range a.mcpRegistrars {
		_ = register(scratch)
	}
	for _, appCfg := range a.mcpApps {
		_ = scratch.RegisterApp(appCfg)
	}
	if a.mcpIntrospection && !a.mcpIntrospectionDevImplied {
		_ = a.registerIntrospectionToolsOn(scratch)
		_ = a.registerContractToolsOn(scratch)
	}
	return scratch
}

func (a *App) initMCPTools() error {
	if err := a.runMCPRegistrars(); err != nil {
		return err
	}
	if err := a.registerAddedDevTools(); err != nil {
		return err
	}
	if err := a.initMCPIntrospection(); err != nil {
		return err
	}
	if err := a.initMCPControl(); err != nil {
		return err
	}
	liveRegistered := false
	if a.liveAdminIntrospection != nil {
		if err := a.registerLiveAdminIntrospection(); err != nil {
			return err
		}
		liveRegistered = true
	}
	for _, appCfg := range a.mcpApps {
		if err := a.MCP.RegisterApp(appCfg); err != nil {
			if liveRegistered {
				a.MCP.UnregisterTool(LiveAdminIntrospectionToolName)
			}
			return fmt.Errorf("framework: register MCP app %q: %w", appCfg.Name, err)
		}
	}
	return nil
}

func (a *App) initMCPIntrospection() error {
	if !a.mcpIntrospection {
		return nil
	}
	if err := a.registerIntrospectionTools(); err != nil {
		if !a.mcpIntrospectionDevImplied {
			return err
		}
		a.Logger().Warn("dev MCP introspection tools partially skipped", "error", err)
	}
	if err := a.registerContractTools(); err != nil {
		if !a.mcpIntrospectionDevImplied {
			return err
		}
		a.Logger().Warn("dev MCP contract tools partially skipped", "error", err)
	}
	if dev.DevMCPEnabled() {
		a.registerDevTools()
	}
	return nil
}

func (a *App) registerDevTools() {
	for _, set := range []struct {
		name     string
		register func() error
	}{
		{"contract source", a.registerLinkedContractTools}, {"loop", a.registerDevLoopTools}, {"shape", a.registerDevShapeTools}, {"inspection", a.registerDevInspectTools},
	} {
		if err := set.register(); err != nil {
			a.Logger().Warn("dev MCP "+set.name+" tools partially skipped", "error", err)
		}
	}
}

func (a *App) registerLinkedContractTools() error {
	if !contractAnalyzersLinked() {
		a.Logger().Info("contracts_verify and contracts_fix are off: this binary was built without the built-in contract analyzers",
			"fix", "start the app with gofastr dev, from a CLI at least as new as its framework, or build it with -tags gofastr_dev")
		return nil
	}
	return a.registerContractDevTools()
}

func (a *App) initMCPControl() error {
	if !a.mcpControl {
		return nil
	}
	if err := a.registerControlTools(); err != nil {
		if !a.mcpControlDevImplied {
			return err
		}
		a.Logger().Warn("dev MCP control tools partially skipped", "error", err)
	}
	return nil
}

func readOnlyToolHints() mcp.ToolOption {
	return mcp.WithAnnotations(mcp.Annotations{
		ReadOnlyHint:    mcp.Bool(true),
		DestructiveHint: mcp.Bool(false),
		IdempotentHint:  mcp.Bool(true),
		OpenWorldHint:   mcp.Bool(false),
	})
}
