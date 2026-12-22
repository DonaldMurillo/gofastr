package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	itel "github.com/DonaldMurillo/gofastr/internal/telemetry"
)

const (
	mcpMaxRequests = 200
	mcpMaxLogs     = 500
	mcpLogBudget   = 10 * time.Second
)

type mcpTool struct {
	name, description string
	schema            map[string]any
	handler           func(ctx context.Context, params map[string]any) (any, error)
}

var errTenantCaller = errors.New("telemetry: these tools read every tenant's files and are for a caller with no tenant")

func (p *Plugin) registerMCPTools(app *framework.App) error {
	devImplied := !p.cfg.EnableMCP && dev.DevMCPEnabled()
	if !p.cfg.EnableMCP && !devImplied {
		return nil
	}
	gate := p.cfg.MCPGate
	if gate == nil {
		admin := framework.MCPRequireRole("admin")
		gate = func(ctx context.Context) error {
			if tenant.GetTenantID(ctx) != "" {
				return errTenantCaller
			}
			return admin(ctx)
		}
	}
	ts := map[string]any{"type": "string", "description": "RFC 3339 timestamp."}
	tools := []mcpTool{
		{
			name:        "telemetry_requests",
			description: "List kept requests (traces), newest first: every failed and slow one and a sample of the rest. Filters: `failed`, `slow`, `status_class` (\"4xx\" or \"5xx\"), `route` (exact, e.g. \"GET /orders/{id}\"), `search` (substring match on route, path, or error), `since_ts`/`until_ts`, `limit` (default 50, max 200). Each has a trace_id for telemetry_request.",
			schema: map[string]any{"type": "object", "properties": map[string]any{
				"failed":       map[string]any{"type": "boolean", "description": "Only requests that failed."},
				"slow":         map[string]any{"type": "boolean", "description": "Only requests at or over the slow threshold."},
				"status_class": map[string]any{"type": "string", "enum": []string{"4xx", "5xx"}, "description": "Only requests in the 4xx or 5xx status class."},
				"route":        map[string]any{"type": "string", "description": "Exact route."},
				"search":       map[string]any{"type": "string", "description": "Case-insensitive substring match on route, path, or error."},
				"since_ts":     ts, "until_ts": ts,
				"limit": map[string]any{"type": "integer", "minimum": 1},
			}},
			handler: p.toolRequests,
		},
		{
			name:        "telemetry_issues",
			description: "Group the failed requests of a time range by what went wrong (route, status and error with its numbers and IDs set aside), latest first: count, `triage_status` (open/resolved/muted/regressed), `users_affected`, first and last seen, an example trace_id. Filters: `since_ts`/`until_ts`, `limit` (default 50, max 200). The first tool to call when asked what is breaking.",
			schema: map[string]any{"type": "object", "properties": map[string]any{
				"since_ts": ts, "until_ts": ts,
				"limit": map[string]any{"type": "integer", "minimum": 1},
			}},
			handler: p.toolIssues,
		},
		{
			name:        "telemetry_stats",
			description: "Count every request of a time range, not only the kept ones: requests, failed, slow, status-class counts (s2xx..s5xx), and p50/p95/p99/mean durations (microseconds, each right to within a bucket), in total, by route (busiest first) and as a series of up to 60 steps, plus privacy-preserving `visitors` counts (unique, new, active_now, affected, arrivals), `release`, and disk usage. Filters: `since_ts` (default 24 hours ago), `until_ts` (default now), `route` (exact), `limit` on routes (default 50, max 200). `jobs` is background work (queue jobs, scheduled runs) by name with `runs`, `failed` and the same durations; it is not in the totals. `machine` is the latest reading of CPU (share of all cores, 0 to 1), memory, disk and this process, in bytes, with the peaks of the range. Includes the live in-progress minute. The tool to call for how busy, how failing and how slow the app is.",
			schema: map[string]any{"type": "object", "properties": map[string]any{
				"route":    map[string]any{"type": "string", "description": "Exact route."},
				"since_ts": ts, "until_ts": ts,
				"limit": map[string]any{"type": "integer", "minimum": 1},
			}},
			handler: p.toolStats,
		},
		{
			name:        "telemetry_request",
			description: "Return one request by `trace_id` (32 hex digits): its spans with start offsets and durations in microseconds, `err` (what went wrong) and `stack` (where, for a panic) when it failed, and the log lines written while it ran.",
			schema: map[string]any{"type": "object", "required": []string{"trace_id"}, "properties": map[string]any{
				"trace_id": map[string]any{"type": "string", "description": "The trace ID, from telemetry_requests or a log line's trace_id."},
			}},
			handler: p.toolRequest,
		},
		{
			name:        "telemetry_logs",
			description: "List log lines from the day files, newest first. Filters: `level` (minimum: DEBUG/INFO/WARN/ERROR), `text` (words the line must all hold, in any letter case; wrap in double quotes for an exact phrase), `since_ts`/`until_ts`, `limit` (default 100, max 500). A search that runs past ten seconds returns what it found with `stopped_at`: pass that as `until_ts` to carry on.",
			schema: map[string]any{"type": "object", "properties": map[string]any{
				"level":    map[string]any{"type": "string", "enum": []string{"DEBUG", "INFO", "WARN", "ERROR"}},
				"text":     map[string]any{"type": "string"},
				"since_ts": ts, "until_ts": ts,
				"limit": map[string]any{"type": "integer", "minimum": 1},
			}},
			handler: p.toolLogs,
		},
	}
	hints := mcp.WithAnnotations(mcp.Annotations{
		ReadOnlyHint:    mcp.Bool(true),
		DestructiveHint: mcp.Bool(false),
		IdempotentHint:  mcp.Bool(true),
		OpenWorldHint:   mcp.Bool(false),
	})
	for _, t := range tools {
		opts := []mcp.ToolOption{hints, mcp.WithToolGate(gate)}
		if devImplied {
			opts = []mcp.ToolOption{hints, mcp.WithDevImplied()}
		}
		if err := app.MCP.RegisterTool(t.name, t.description, t.schema, t.handler, opts...); err != nil {
			return fmt.Errorf("telemetry: register %s: %w", t.name, err)
		}
	}
	return nil
}

var errBadParam = errors.New("telemetry: bad argument")

func strArg(params map[string]any, name string) (string, error) {
	v, ok := params[name]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok || len(s) > 1024 {
		return "", fmt.Errorf("%w: %s must be a string of at most 1024 bytes", errBadParam, name)
	}
	return s, nil
}

func boolArg(params map[string]any, name string) (bool, error) {
	v, ok := params[name]
	if !ok || v == nil {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("%w: %s must be true or false", errBadParam, name)
	}
	return b, nil
}

func timeArg(params map[string]any, name string) (time.Time, error) {
	s, err := strArg(params, name)
	if err != nil || s == "" {
		return time.Time{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %s must be an RFC 3339 timestamp", errBadParam, name)
	}
	return t, nil
}

func limitArg(params map[string]any, def, most int) (int, error) {
	v, ok := params["limit"]
	if !ok || v == nil {
		return def, nil
	}
	var n float64
	switch x := v.(type) {
	case float64:
		n = x
	case int:
		n = float64(x)
	case int64:
		n = float64(x)
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return 0, fmt.Errorf("%w: limit must be a whole number", errBadParam)
		}
		n = f
	default:
		return 0, fmt.Errorf("%w: limit must be a whole number", errBadParam)
	}
	if math.IsNaN(n) || n < 1 || n != math.Trunc(n) {
		return 0, fmt.Errorf("%w: limit must be a whole number of at least 1", errBadParam)
	}
	return int(math.Min(n, float64(most))), nil
}

func (p *Plugin) reader() (*itel.Store, error) {
	if s := p.store.Load(); s != nil {
		return s, nil
	}
	return nil, errors.New("telemetry: not started")
}

func (p *Plugin) toolRequests(_ context.Context, params map[string]any) (any, error) {
	store, err := p.reader()
	if err != nil {
		return nil, err
	}
	q, limit, err := p.parseRequestsParams(params)
	if err != nil {
		return nil, err
	}
	sums, err := store.Traces(q, limit)
	if err != nil {
		return nil, errors.New("telemetry: the trace files could not be read")
	}
	out := make([]map[string]any, len(sums))
	for i, s := range sums {
		out[i] = itel.RequestRow(s)
	}
	return map[string]any{"requests": out, "count": len(out)}, nil
}

func (p *Plugin) parseRequestsParams(params map[string]any) (itel.TraceQuery, int, error) {
	var q itel.TraceQuery
	var err error
	if q.Failed, err = boolArg(params, "failed"); err != nil {
		return q, 0, err
	}
	slow, err := boolArg(params, "slow")
	if err != nil {
		return q, 0, err
	}
	if slow {
		q.MinDur = p.SlowThreshold()
	}
	if q.Route, err = strArg(params, "route"); err != nil {
		return q, 0, err
	}
	if q.Search, err = strArg(params, "search"); err != nil {
		return q, 0, err
	}
	if q.StatusClass, err = statusClassArg(params); err != nil {
		return q, 0, err
	}
	if q.From, err = timeArg(params, "since_ts"); err != nil {
		return q, 0, err
	}
	if q.To, err = timeArg(params, "until_ts"); err != nil {
		return q, 0, err
	}
	limit, err := limitArg(params, 50, mcpMaxRequests)
	if err != nil {
		return q, 0, err
	}
	return q, limit, nil
}

func statusClassArg(params map[string]any) (string, error) {
	sc, err := strArg(params, "status_class")
	if err != nil || sc == "" {
		return "", err
	}
	if sc != "4xx" && sc != "5xx" {
		return "", fmt.Errorf("%w: status_class must be 4xx or 5xx", errBadParam)
	}
	return sc, nil
}

func (p *Plugin) toolIssues(_ context.Context, params map[string]any) (any, error) {
	store, err := p.reader()
	if err != nil {
		return nil, err
	}
	from, err := timeArg(params, "since_ts")
	if err != nil {
		return nil, err
	}
	to, err := timeArg(params, "until_ts")
	if err != nil {
		return nil, err
	}
	limit, err := limitArg(params, 50, mcpMaxRequests)
	if err != nil {
		return nil, err
	}
	issues, leftOut, err := store.Issues(from, to, limit)
	if err != nil {
		return nil, errors.New("telemetry: the trace files could not be read")
	}
	now := time.Now()
	triage := p.Triage()
	vt := p.Visitors()
	ids := make([]string, len(issues))
	for i, is := range issues {
		ids[i] = is.ID
	}
	affected, err := store.IssuesAffected(from, to, ids, vt)
	if err != nil {
		return nil, errors.New("telemetry: the visitor files could not be read")
	}
	out := make([]map[string]any, len(issues))
	for i, is := range issues {
		row := itel.IssueRow(is)
		row["triage_status"] = string(triage.EffectiveStatus(is.ID, is.Last, now))
		row["users_affected"] = affected[is.ID]
		out[i] = row
	}
	firing := []string{}
	for _, a := range p.Firing() {
		firing = append(firing, a.Text())
	}
	return map[string]any{"issues": out, "count": len(out), "failures_not_listed": leftOut, "alerts_firing": firing}, nil
}

const statsSteps = 60

type statsParams struct {
	query itel.StatsQuery
	limit int
}

func parseStatsParams(params map[string]any) (statsParams, error) {
	from, err := timeArg(params, "since_ts")
	if err != nil {
		return statsParams{}, err
	}
	to, err := timeArg(params, "until_ts")
	if err != nil {
		return statsParams{}, err
	}
	route, err := strArg(params, "route")
	if err != nil {
		return statsParams{}, err
	}
	limit, err := limitArg(params, 50, mcpMaxRequests)
	if err != nil {
		return statsParams{}, err
	}
	if to.IsZero() {
		to = time.Now()
	}
	if from.IsZero() {
		from = to.Add(-24 * time.Hour)
	}
	if !to.After(from) || to.Sub(from) > 366*24*time.Hour {
		return statsParams{}, fmt.Errorf("%w: since_ts must be before until_ts, and within a year of it", errBadParam)
	}
	step := max((to.Sub(from)/statsSteps + time.Minute - 1).Truncate(time.Minute), time.Minute)
	return statsParams{
		query: itel.StatsQuery{From: from, To: to, Step: step, Route: route},
		limit: limit,
	}, nil
}

func formatStatsCount(c itel.StatsCount) map[string]any {
	return map[string]any{
		"requests": c.N, "failed": c.Failed, "slow": c.Slow,
		"s2xx": c.S2xx, "s3xx": c.S3xx, "s4xx": c.S4xx, "s5xx": c.S5xx,
		"p50_us": c.P50.Microseconds(), "p95_us": c.P95.Microseconds(), "p99_us": c.P99.Microseconds(), "mean_us": c.Mean.Microseconds(),
	}
}

func formatRouteStats(rows []itel.RouteStats, limit int) []map[string]any {
	n := min(len(rows), limit)
	out := make([]map[string]any, 0, n)
	for _, r := range rows[:n] {
		m := formatStatsCount(r.StatsCount)
		m["route"] = r.Route
		out = append(out, m)
	}
	return out
}

func formatJobStats(rows []itel.RouteStats, limit int) []map[string]any {
	n := min(len(rows), limit)
	out := make([]map[string]any, 0, n)
	for _, j := range rows[:n] {
		m := formatStatsCount(j.StatsCount)
		m["name"] = j.Route
		delete(m, "slow")
		m["runs"] = m["requests"]
		delete(m, "requests")
		out = append(out, m)
	}
	return out
}

func formatStatsSeries(points []itel.StatsPoint) []map[string]any {
	series := make([]map[string]any, len(points))
	for i, pt := range points {
		series[i] = map[string]any{
			"time":     pt.Time.UTC().Format(time.RFC3339),
			"requests": pt.N, "failed": pt.Failed, "slow": pt.Slow, "p95_us": pt.P95.Microseconds(),
		}
	}
	return series
}

func formatMachineStats(store *itel.Store, from, to time.Time, step time.Duration) map[string]any {
	host, err := store.Host(from, to, step)
	if err != nil || host.Latest.Time.IsZero() {
		return nil
	}
	l := host.Latest
	machine := map[string]any{
		"time":     l.Time.UTC().Format(time.RFC3339),
		"mem_used": l.MemUsed, "mem_total": l.MemTotal, "disk_used": l.DiskUsed, "disk_total": l.DiskTotal,
		"disk_percent": l.DiskPercent(), "goroutines": l.Goroutines, "heap": l.HeapBytes, "rss": l.RSSBytes,
	}
	if l.CPU >= 0 {
		machine["cpu"] = l.CPU
	}
	peakCPU, peakMem := -1.0, int64(0)
	for _, pt := range host.Points {
		peakCPU, peakMem = max(peakCPU, pt.CPUMax), max(peakMem, pt.MemUsed)
	}
	if peakCPU >= 0 {
		machine["cpu_peak"] = peakCPU
	}
	machine["mem_used_peak"] = peakMem
	return machine
}

func (p *Plugin) toolStats(_ context.Context, params map[string]any) (any, error) {
	store, err := p.reader()
	if err != nil {
		return nil, err
	}
	sp, err := parseStatsParams(params)
	if err != nil {
		return nil, err
	}
	got, err := store.StatsWithLive(sp.query, p.LiveRollup())
	if err != nil {
		return nil, errors.New("telemetry: the request counts could not be read")
	}
	routes := formatRouteStats(got.Routes, sp.limit)
	jobs := formatJobStats(got.Jobs, sp.limit)
	series := formatStatsSeries(got.Points)
	machine := formatMachineStats(store, sp.query.From, sp.query.To, sp.query.Step)
	vis, _, err := store.Visitors(sp.query.From, sp.query.To, sp.query.Step, p.Visitors())
	if err != nil {
		return nil, errors.New("telemetry: visitor metrics could not be read")
	}
	storageBytes, sealedDays, _, _ := store.DiskUsage()
	return map[string]any{
		"machine": machine,
		"visitors": map[string]any{
			"unique":     vis.Unique,
			"new":        vis.NewUsers,
			"active_now": vis.ActiveNow,
			"affected":   vis.Affected,
			"arrivals":   vis.Arrivals,
		},
		"release":       p.Release(),
		"storage_bytes": storageBytes,
		"sealed_days":   sealedDays,
		"jobs":          jobs, "jobs_not_listed": len(got.Jobs) - len(jobs),
		"total": formatStatsCount(got.Total), "routes": routes, "routes_not_listed": len(got.Routes) - len(routes),
		"series": series, "step_seconds": int(sp.query.Step / time.Second),
		"slow_at_us": p.SlowThreshold().Microseconds(), "duration_ceiling_us": itel.StatsCeiling.Microseconds(),
	}, nil
}

func (p *Plugin) toolRequest(_ context.Context, params map[string]any) (any, error) {
	store, err := p.reader()
	if err != nil {
		return nil, err
	}
	id, err := strArg(params, "trace_id")
	if err != nil {
		return nil, err
	}
	line, ok, err := store.TraceByID(id)
	switch {
	case errors.Is(err, itel.ErrBadTraceID):
		return nil, fmt.Errorf("%w: trace_id must be 32 hex digits", errBadParam)
	case err != nil:
		return nil, errors.New("telemetry: the trace files could not be read")
	case !ok:
		return map[string]any{"found": false}, nil
	}
	tr, err := itel.ParseTrace(line)
	if err != nil {
		return nil, errors.New("telemetry: the trace line could not be read")
	}
	from, to := tr.LogWindow()
	logs, err := store.LogsForTrace(id, from, to)
	if err != nil {
		return nil, errors.New("telemetry: the log files could not be read")
	}
	return map[string]any{"found": true, "request": json.RawMessage(line), "logs": rawLines(logs)}, nil
}

func (p *Plugin) toolLogs(_ context.Context, params map[string]any) (any, error) {
	store, err := p.reader()
	if err != nil {
		return nil, err
	}
	q := itel.LogQuery{MinLevel: slog.LevelDebug - 100}
	level, err := strArg(params, "level")
	if err != nil {
		return nil, err
	}
	if level != "" {
		if err := q.MinLevel.UnmarshalText([]byte(level)); err != nil {
			return nil, fmt.Errorf("%w: level must be DEBUG, INFO, WARN or ERROR", errBadParam)
		}
	}
	if q.Text, err = strArg(params, "text"); err != nil {
		return nil, err
	}
	if q.From, err = timeArg(params, "since_ts"); err != nil {
		return nil, err
	}
	if q.To, err = timeArg(params, "until_ts"); err != nil {
		return nil, err
	}
	limit, err := limitArg(params, 100, mcpMaxLogs)
	if err != nil {
		return nil, err
	}
	lines, stopped, err := store.LogsWithin(q, limit, mcpLogBudget)
	if err != nil {
		return nil, errors.New("telemetry: the log files could not be read")
	}
	out := map[string]any{"entries": rawLines(lines), "count": len(lines)}
	if !stopped.IsZero() {
		out["stopped_at"] = stopped.UTC().Format(time.RFC3339Nano)
		out["note"] = "The search ran out of time at stopped_at. Call again with until_ts set to it to read older lines."
	}
	return out, nil
}

func rawLines(lines []itel.LogEntry) []any {
	out := make([]any, len(lines))
	for i, l := range lines {
		if json.Valid(l.Line) {
			out[i] = l.Line
		} else {
			out[i] = string(l.Line)
		}
	}
	return out
}
