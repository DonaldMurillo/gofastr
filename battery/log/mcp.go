package log

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

func (p *Plugin) registerMCPTools(app *framework.App) error {
	tools := []struct {
		name        string
		description string
		schema      map[string]any
		handler     func(ctx context.Context, params map[string]any) (any, error)
		gate        func(ctx context.Context) error
	}{
		{
			name:        "log_recent",
			description: "Return the most recent log entries from the in-memory ring buffer. Optional `limit` (default 50, max ring size) and `level` (DEBUG/INFO/WARN/ERROR) filters.",
			schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"limit": map[string]any{"type": "integer", "minimum": 1, "description": "Max entries to return; defaults to 50."},
					"level": map[string]any{"type": "string", "enum": []string{"DEBUG", "INFO", "WARN", "ERROR"}, "description": "Minimum level to include."},
				},
			},
			handler: p.toolRecent,
			gate:    p.readGate(),
		},
		{
			name:        "log_filter",
			description: "Query log entries by structured field match. Filters: `msg` (substring), `path` (substring), `request_id` (exact), `since_ts` / `until_ts` (RFC3339 timestamps), `level`, `limit`. When `historical=true` and the default file sink is in use, also searches the log file, newest first, for entries older than the ring window; `history_truncated: true` with a `note` means older entries were left unsearched.",
			schema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"msg":        map[string]any{"type": "string", "description": "Substring match on the entry's `msg` field."},
					"path":       map[string]any{"type": "string", "description": "Substring match on `path` (http.access / http.panic entries)."},
					"request_id": map[string]any{"type": "string", "description": "Exact match on `request_id`."},
					"since_ts":   map[string]any{"type": "string", "description": "RFC3339 timestamp; only entries at or after this time."},
					"until_ts":   map[string]any{"type": "string", "description": "RFC3339 timestamp; only entries at or before this time."},
					"level":      map[string]any{"type": "string", "enum": []string{"DEBUG", "INFO", "WARN", "ERROR"}},
					"limit":      map[string]any{"type": "integer", "minimum": 1, "description": "Max entries to return; defaults to 100."},
					"historical": map[string]any{"type": "boolean", "description": "Include entries from the log file (older than the ring window). Default false."},
				},
			},
			handler: hiddenPanelRead(p.toolFilter),
			gate:    p.readGate(),
		},
		{
			name:        "log_metrics",
			description: "Return a snapshot of the log plugin's counters: PostStopDrops, SinkWriteFailures, WebhookDropped, WebhookGaveUp. Use to gauge whether the logging system itself is healthy.",
			schema:      map[string]any{"type": "object"},
			handler:     p.toolMetrics,
			gate:        p.readGate(),
		},
	}
	if p.cfg.AllowMCPMutation {
		tools = append(tools, struct {
			name        string
			description string
			schema      map[string]any
			handler     func(ctx context.Context, params map[string]any) (any, error)
			gate        func(ctx context.Context) error
		}{
			name:        "log_set_level",
			description: "Change the minimum log level emitted by the fan-out handler. Useful for temporarily switching to DEBUG during an investigation, then restoring the previous level (returned in `.previous_level`). Returns the previous level. Only registered when log.Config.AllowMCPMutation is true.",
			schema: map[string]any{
				"type":     "object",
				"required": []string{"level"},
				"properties": map[string]any{
					"level": map[string]any{"type": "string", "enum": []string{"DEBUG", "INFO", "WARN", "ERROR"}, "description": "New minimum level."},
				},
			},
			handler: p.toolSetLevel,
			gate:    p.setLevelGate(),
		})
	}
	for _, t := range tools {
		opts := []mcp.ToolOption{mcp.WithAnnotations(mcp.Annotations{
			ReadOnlyHint:    mcp.Bool(t.name != "log_set_level"),
			DestructiveHint: mcp.Bool(false),
			IdempotentHint:  mcp.Bool(true),
			OpenWorldHint:   mcp.Bool(false),
		})}
		if t.gate != nil {
			opts = append(opts, mcp.WithToolGate(t.gate))
		}
		if (t.name == "log_set_level" && p.mutationDevImplied) || (t.name != "log_set_level" && p.mcpDevImplied) {
			opts = append(opts, mcp.WithDevImplied())
		}
		if err := app.MCP.RegisterTool(t.name, t.description, t.schema, t.handler, opts...); err != nil {
			return fmt.Errorf("register %s: %w", t.name, err)
		}
	}
	return nil
}

func (p *Plugin) toolRecent(_ context.Context, params map[string]any) (any, error) {
	limit := p.clampLimit(intParam(params, "limit", 50))
	minLevel, hasLevel := levelParam(params, "level")

	all := p.ring.SnapshotDecoded()
	out := make([]map[string]any, 0, limit)
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		e := all[i]
		if hasLevel && !levelAtLeast(e, minLevel) {
			continue
		}
		out = append(out, e)
	}
	slices.Reverse(out)
	return map[string]any{
		"entries": out,
		"count":   len(out),
	}, nil
}

const historyByteLimit = 32 << 20

func (p *Plugin) toolFilter(ctx context.Context, params map[string]any) (any, error) {
	limit := p.clampLimit(intParam(params, "limit", 100))
	filter, err := entryFilterFrom(params)
	if err != nil {
		return nil, err
	}

	ring := p.ring.SnapshotDecoded()
	out := make([]map[string]any, 0, limit)
	for i := len(ring) - 1; i >= 0 && len(out) < limit; i-- {
		if filter.match(ring[i]) {
			out = append(out, ring[i])
		}
	}
	slices.Reverse(out)

	res := map[string]any{}
	if boolParam(params, "historical", false) && p.resolvedFilePath != "" && len(out) < limit {
		older, note, err := p.history(ctx, ring, limit-len(out), filter)
		if err != nil {
			return nil, fmt.Errorf("historical read: %w", err)
		}
		out = slices.Insert(out, 0, older...)
		if note != "" {
			res["history_truncated"] = true
			res["note"] = note
		}
	}
	res["entries"] = out
	res["count"] = len(out)
	return res, nil
}

func (p *Plugin) history(ctx context.Context, ring []map[string]any, limit int, filter entryFilter) ([]map[string]any, string, error) {
	key := func(e map[string]any) [3]string {
		return [3]string{strParam(e, "time", ""), strParam(e, "msg", ""), strParam(e, "request_id", "")}
	}
	seen := make(map[[3]string]bool, len(ring))
	for _, e := range ring {
		seen[key(e)] = true
	}
	older, left, err := tailFile(ctx, p.resolvedFilePath, limit, historyByteLimit, func(e map[string]any) bool {
		return filter.match(e) && !seen[key(e)]
	})
	if err != nil || len(older) == limit {
		return older, "", err
	}
	var notes []string
	if left.overlong {
		notes = append(notes, fmt.Sprintf("Log lines over %d MiB were skipped; they may match too.", historyLineLimit>>20))
	}
	if left.older {
		notes = append(notes, fmt.Sprintf("Only the newest %d MiB of the log file were searched; older entries may match too.", historyByteLimit>>20))
	} else if _, err := os.Lstat(p.resolvedFilePath + ".1"); err == nil {
		notes = append(notes, fmt.Sprintf("Rotated files (%s.1 and up) were not searched; older entries may match too.", filepath.Base(p.resolvedFilePath)))
	}
	return older, strings.Join(notes, " "), nil
}

type entryFilter struct {
	minLevel             slog.Level
	since, until         time.Time
	hasLevel             bool
	hasSince, hasUntil   bool
	msg, path, requestID string
}

func entryFilterFrom(params map[string]any) (f entryFilter, err error) {
	f.minLevel, f.hasLevel = levelParam(params, "level")
	f.msg = strParam(params, "msg", "")
	f.path = strParam(params, "path", "")
	f.requestID = strParam(params, "request_id", "")
	if f.since, f.hasSince, err = timeParam(params, "since_ts"); err != nil {
		return f, err
	}
	if f.until, f.hasUntil, err = timeParam(params, "until_ts"); err != nil {
		return f, err
	}
	if f.hasSince && f.hasUntil && f.since.After(f.until) {
		return f, fmt.Errorf("since_ts is after until_ts")
	}
	return f, nil
}

func (f entryFilter) match(e map[string]any) bool {
	return (!f.hasLevel || levelAtLeast(e, f.minLevel)) &&
		strings.Contains(strParam(e, "msg", ""), f.msg) &&
		strings.Contains(strParam(e, "path", ""), f.path) &&
		(f.requestID == "" || strParam(e, "request_id", "") == f.requestID) &&
		f.inWindow(e)
}

func (f entryFilter) inWindow(e map[string]any) bool {
	if !f.hasSince && !f.hasUntil {
		return true
	}
	t, ok, err := timeParam(e, "time")
	return err == nil && ok && !(f.hasSince && t.Before(f.since)) && !(f.hasUntil && t.After(f.until))
}

func (p *Plugin) toolMetrics(_ context.Context, _ map[string]any) (any, error) {
	m := p.Metrics()
	return map[string]any{
		"post_stop_drops":     m.PostStopDrops,
		"sink_write_failures": m.SinkWriteFailures,
		"webhook_dropped":     m.WebhookDropped,
		"webhook_gave_up":     m.WebhookGaveUp,
	}, nil
}

func (p *Plugin) toolSetLevel(_ context.Context, params map[string]any) (any, error) {
	level, ok := levelParam(params, "level")
	if !ok {
		return nil, fmt.Errorf("level is required (one of DEBUG/INFO/WARN/ERROR)")
	}
	prev := p.level.Level()
	p.level.Set(level)
	return map[string]any{
		"previous_level": prev.String(),
		"current_level":  level.String(),
	}, nil
}

func (p *Plugin) clampLimit(n int) int {
	max := p.ring.Cap()
	if n > max {
		return max
	}
	return n
}

func intParam(params map[string]any, name string, def int) int {
	switch v := params[name].(type) {
	case float64:
		if v > math.MaxInt32 {
			return math.MaxInt32
		}
		if v > 0 {
			return int(v)
		}
	case int:
		if v > 0 {
			return v
		}
	}
	return def
}

func strParam(params map[string]any, name, def string) string {
	if v, ok := params[name].(string); ok {
		return v
	}
	return def
}

func boolParam(params map[string]any, name string, def bool) bool {
	if v, ok := params[name].(bool); ok {
		return v
	}
	return def
}

func timeParam(params map[string]any, name string) (time.Time, bool, error) {
	v, present := params[name]
	if !present {
		return time.Time{}, false, nil
	}
	s, ok := v.(string)
	if !ok {
		return time.Time{}, false, fmt.Errorf("%s: want RFC3339 timestamp string, got %T", name, v)
	}
	if s == "" {
		return time.Time{}, false, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t, err = time.Parse(time.RFC3339, s)
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("%s: %w", name, err)
	}
	return t, true, nil
}

func levelParam(params map[string]any, name string) (slog.Level, bool) {
	s, ok := params[name].(string)
	if !ok {
		return 0, false
	}
	switch strings.ToUpper(s) {
	case "DEBUG":
		return slog.LevelDebug, true
	case "INFO":
		return slog.LevelInfo, true
	case "WARN", "WARNING":
		return slog.LevelWarn, true
	case "ERROR":
		return slog.LevelError, true
	}
	return 0, false
}

func levelAtLeast(entry map[string]any, min slog.Level) bool {
	var lv slog.Level
	err := lv.UnmarshalText([]byte(strParam(entry, "level", "")))
	return err == nil && lv >= min
}

var errTenantCaller = errors.New("log: these tools read or change the server-wide log stream and are for a caller with no tenant")

func (p *Plugin) defaultGate() func(ctx context.Context) error {
	if p.cfg.MCPGate != nil {
		return p.cfg.MCPGate
	}
	admin := framework.MCPRequireRole("admin")
	return func(ctx context.Context) error {
		if tenant.GetTenantID(ctx) != "" {
			return errTenantCaller
		}
		return admin(ctx)
	}
}

func (p *Plugin) readGate() func(ctx context.Context) error {
	if p.mcpDevImplied {
		return nil
	}
	return p.defaultGate()
}

func (p *Plugin) setLevelGate() func(ctx context.Context) error {
	if p.mutationDevImplied {
		return nil
	}
	return p.defaultGate()
}
