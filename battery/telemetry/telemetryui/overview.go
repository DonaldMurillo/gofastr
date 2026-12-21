package telemetryui

import (
	"cmp"
	"context"
	"log/slog"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	itel "github.com/DonaldMurillo/gofastr/internal/telemetry"
)

const routesShown = 8

const chartWidth, chartHeight = 520, 165

const liveStepMax = 15 * time.Minute

type span struct {
	window
	step time.Duration
	bar  i18n.Phrase
}

var spans = []span{
	{windows[0], time.Minute, i18nui.TelemetryBarMinute},
	{windows[1], 15 * time.Minute, i18nui.TelemetryBarQuarter},
	{windows[2], 2 * time.Hour, i18nui.TelemetryBarTwoHours},
}

func pickSpan(q url.Values) span {
	key := choice(q, "window")
	for _, sp := range spans {
		if sp.key == key {
			return sp
		}
	}
	return spans[1]
}

// OverviewPath is where the host serves the overview page.
func (s *Screens) OverviewPath() string { return s.base + "/overview" }

// Overview draws the combined Cockpit + Needs Attention Inbox over a time range:
// health verdict, KPIs with period deltas & unique/new users, ranked issues
// inbox, synchronized charts with deploy markers, route/job performance tables,
// machine dials & charts, and alerts/telemetry health.
func (s *Screens) Overview(ctx context.Context) render.HTML { return s.overview(ctx, false) }

// OverviewRows draws the overview's figures alone: what the page
// re-fetches on its timer (including live firing alerts).
func (s *Screens) OverviewRows(ctx context.Context) render.HTML { return s.overview(ctx, true) }

// HealthCard renders a compact 1-hour operational health summary for the main
// admin dashboard.
func (s *Screens) HealthCard(ctx context.Context) render.HTML {
	store := s.tel.Reader()
	if store == nil {
		return ui.Muted(render.Text(i18nui.TelemetryNotReady.Text(ctx)))
	}
	now := s.now()
	from := now.Add(-time.Hour)
	stats, err := store.StatsWithLive(itel.StatsQuery{From: from, To: now, Step: 5 * time.Minute}, s.tel.LiveRollup())
	if err != nil {
		return problem(ctx, i18nui.TelemetryLoadFailed)
	}
	vis, _, err := store.Visitors(from, now, 5*time.Minute, s.tel.Visitors())
	if err != nil {
		slog.WarnContext(ctx, "telemetry: read visitors for health card", "err", err)
	}
	firing := s.firing(ctx)
	items := []ui.MetricBandItem{
		{Label: i18nui.TelemetryChartRequests.Text(ctx), Value: i18n.Number(ctx, stats.Total.N)},
		{Label: i18nui.TelemetryStatFailed.Text(ctx), Value: i18n.Number(ctx, stats.Total.Failed),
			Hint: share(ctx, stats.Total.Failed, stats.Total.N)},
		{Label: i18nui.TelemetryStatP95.Text(ctx), Value: within(ctx, stats.Total.P95)},
	}
	if vis.Unique > 0 || vis.Arrivals > 0 {
		val := vis.Unique
		if val == 0 {
			val = vis.Arrivals
		}
		hint := ""
		if vis.NewUsers > 0 {
			hint = i18nui.TelemetryUsersNewOnly.Text(ctx, map[string]any{"new": i18n.Number(ctx, vis.NewUsers)})
		}
		items = append([]ui.MetricBandItem{{
			Label: i18nui.TelemetryStatUsers.Text(ctx),
			Value: i18n.Number(ctx, val),
			Hint:  hint,
		}}, items...)
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD},
		firing,
		ui.MetricBand(ui.MetricBandConfig{Label: i18nui.TelemetryDashboardCard.Text(ctx), Items: items}),
		ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd},
			ui.LinkButton(ui.LinkButtonConfig{
				Label:   i18nui.TelemetryOpenOverview.Text(ctx),
				Href:    s.OverviewPath(),
				Variant: ui.ButtonSecondary,
				Size:    ui.ButtonSizeSmall,
			})))
}

func (s *Screens) overview(ctx context.Context, rowsOnly bool) render.HTML {
	q := query(ctx)
	sp := pickSpan(q)
	live := s.Live != nil && sp.step <= liveStepMax
	header := ui.PageHeaderConfig{Title: i18nui.TelemetryOverview.Text(ctx)}
	if live {
		header.Actions = s.liveBadge(ctx, true)
	}
	store := s.tel.Reader()
	if store == nil {
		return s.overviewError(ctx, rowsOnly, header, i18nui.TelemetryNotReady)
	}
	now := s.now()
	from := now.Add(-sp.span)
	stats, err := store.StatsWithLive(itel.StatsQuery{From: from, To: now, Step: sp.step}, s.tel.LiveRollup())
	if err != nil {
		slog.ErrorContext(ctx, "telemetry: read request counts", "err", err)
		return s.overviewError(ctx, rowsOnly, header, i18nui.TelemetryLoadFailed)
	}
	body := s.overviewBody(ctx, store, q, sp, stats, from, now)
	if rowsOnly {
		return body
	}
	return s.wrapOverviewPage(ctx, q, sp, live, header, body)
}

func (s *Screens) overviewError(ctx context.Context, rowsOnly bool, header ui.PageHeaderConfig, msg i18n.Phrase) render.HTML {
	if rowsOnly {
		return ""
	}
	return page(s.tabNav(ctx, tabOverview), ui.PageHeader(header), problem(ctx, msg))
}

func (s *Screens) overviewBody(ctx context.Context, store *itel.Store, q url.Values, sp span, stats itel.Stats, from, now time.Time) render.HTML {
	// Stats truncates From to Step; align the previous window's upper bound to
	// that exact boundary so neither totals nor comparison series overlap.
	prevTo := from.UTC().Truncate(sp.step)
	prevStats, err := store.Stats(itel.StatsQuery{From: prevTo.Add(-sp.span), To: prevTo, Step: sp.step})
	if err != nil {
		slog.WarnContext(ctx, "telemetry: read previous stats window", "err", err)
	}
	vis, visPoints, err := store.Visitors(from, now, sp.step, s.tel.Visitors())
	if err != nil {
		slog.WarnContext(ctx, "telemetry: read visitors", "err", err)
	}
	wkey := windowParam(sp.key)
	machine := s.overviewMachine(ctx, store, sp, from, now)
	var jobs render.HTML
	if len(stats.Jobs) > 0 {
		jobs = s.jobTable(ctx, stats.Jobs, q, wkey)
	}
	verdict := s.healthVerdict(ctx, s.firing(ctx), stats.Total.N > 0, vis, store, from, now, wkey)
	if stats.Total.N == 0 {
		return page(verdict, ui.EmptyState(ui.EmptyStateConfig{
			Title:       i18nui.TelemetryOverviewEmpty.Text(ctx),
			Description: i18nui.TelemetryOverviewEmptySub.Text(ctx),
		}), jobs, machine)
	}
	return page(
		verdict,
		s.totals(ctx, stats.Total, prevStats.Total, vis, wkey),
		s.charts(ctx, sp, stats.Points, prevStats.Points, stats.Releases, vis, visPoints, now),
		s.routeTableWithDur(ctx, stats.Routes, stats.Total.TotalDur, q, wkey),
		jobs,
		s.overviewInbox(ctx, store, from, now, wkey),
		machine,
		s.alertsAndHealth(ctx, store),
	)
}

func (s *Screens) overviewMachine(ctx context.Context, store *itel.Store, sp span, from, now time.Time) render.HTML {
	host, err := store.Host(from, now, sp.step)
	if err != nil {
		slog.ErrorContext(ctx, "telemetry: read machine readings", "err", err)
		return ""
	}
	if host.Latest.Time.IsZero() {
		return ""
	}
	return s.machine(ctx, sp, host, now)
}

func (s *Screens) wrapOverviewPage(ctx context.Context, q url.Values, sp span, live bool, header ui.PageHeaderConfig, body render.HTML) render.HTML {
	choices := make([]window, len(spans))
	for i, o := range spans {
		choices[i] = o.window
	}
	sorted := func(path, window string) string {
		pairs := []string{"window", window}
		for _, name := range overviewSorts {
			pairs = append(pairs, name, param(q, name))
		}
		return link(path, pairs...)
	}
	filters := rangeLinksFull(ctx, choices, sp.key, func(key string) string { return sorted(s.OverviewPath(), key) })
	if live {
		body = s.rows(true, sorted(s.Live("overview"), windowParam(sp.key)), body)
	}
	return page(s.tabNav(ctx, tabOverview), ui.PageHeader(header), filters, body)
}

func (s *Screens) healthVerdict(ctx context.Context, firing render.HTML, hasTraffic bool, vis itel.VisitorSummary, store *itel.Store, from, now time.Time, wkey string) render.HTML {
	if firing != "" {
		return firing
	}
	if !hasTraffic {
		return ""
	}
	var pills []render.HTML
	issues, _, err := store.Issues(from, time.Time{}, itel.MaxIssues)
	if err != nil {
		slog.WarnContext(ctx, "telemetry: read issues for verdict", "err", err)
		pills = append(pills, ui.StatusBadge(ui.StatusBadgeConfig{
			Label:   i18nui.TelemetryLoadFailed.Text(ctx),
			Variant: ui.StatusWarning,
		}))
	} else if openCount := countOpenIssues(issues, s.tel.Triage(), now); openCount > 0 {
		pills = append(pills,
			ui.StatusBadge(ui.StatusBadgeConfig{
				Label:   i18nui.TelemetryNeedsAttention.Text(ctx) + " (" + i18n.Number(ctx, openCount) + ")",
				Variant: ui.StatusWarning,
			}),
			ui.Link(ui.LinkConfig{
				Href:    link(s.IssuesPath(), "window", wkey),
				Text:    i18nui.TelemetryViewAllIssues.Text(ctx),
				Variant: ui.LinkAction,
			}))
	} else {
		pills = append(pills, ui.StatusBadge(ui.StatusBadgeConfig{
			Label:   i18nui.TelemetryHealthNominal.Text(ctx),
			Variant: ui.StatusSuccess,
		}))
	}
	if vis.ActiveNow > 0 {
		pills = append(pills, ui.StatusBadge(ui.StatusBadgeConfig{
			Label:   i18nui.TelemetryActiveNow.Text(ctx) + ": " + i18n.Number(ctx, vis.ActiveNow),
			Variant: ui.StatusSuccess,
		}))
	}
	if rel := s.tel.Release(); rel != "" {
		pills = append(pills, ui.Tag(ui.TagConfig{
			Ctx:   ctx,
			Label: i18nui.TelemetryRelease.Text(ctx, map[string]any{"rel": rel}),
		}))
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter}, pills...)
}

func countOpenIssues(issues []itel.Issue, triage *itel.TriageStore, now time.Time) int {
	n := 0
	for _, is := range issues {
		st := triage.EffectiveStatus(is.ID, is.Last, now)
		if st == itel.IssueOpen || st == itel.IssueRegressed {
			n++
		}
	}
	return n
}

// overviewInbox renders Option A's compact Needs Attention triage preview on Overview
// using a flush responsive DataTable inside a Card so rows align cleanly on desktop
// and stay tight two-line rows on mobile with zero list-marker indent.
func (s *Screens) overviewInbox(ctx context.Context, store *itel.Store, from, now time.Time, wkey string) render.HTML {
	open := s.openIssues(store, from, now, 5)
	if len(open) == 0 {
		return ""
	}
	cols := []ui.Column{
		{Key: "issue", Header: i18nui.TelemetryColError.Text(ctx), Wrap: true, Phone: ui.PhoneTitle},
		{Key: "status", Header: i18nui.TelemetryColStatus.Text(ctx), Align: "end", Fit: true, Phone: ui.PhoneMeta},
		{Key: "count", Header: i18nui.TelemetryColCount.Text(ctx), Align: "end", Fit: true, Phone: ui.PhoneDetail},
		{Key: "seen", Header: i18nui.TelemetryColLastSeen.Text(ctx), Align: "end", Fit: true, Phone: ui.PhoneSubtitle},
		{Key: "trace", Header: i18nui.TelemetryColRequest.Text(ctx), Align: "end", Fit: true},
	}
	affected, err := store.IssuesAffected(from, now, issueIDs(open), s.tel.Visitors())
	if err != nil {
		slog.WarnContext(ctx, "telemetry: read affected users for overview", "err", err)
	}
	rows := make([]ui.Row, len(open))
	for i, is := range open {
		rows[i] = s.inboxRow(ctx, is, affected[is.ID], now, wkey)
	}
	table := ui.DataTableRows(ui.DataTableConfig{
		Ctx:           ctx,
		Caption:       i18nui.TelemetryNeedsAttention.Text(ctx),
		CaptionHidden: true,
		Flush:         true,
		Responsive:    ui.ResponsiveRows,
	}, cols, rows)
	return ui.Card(ui.CardConfig{
		Heading:      i18nui.TelemetryNeedsAttention.Text(ctx),
		Description:  i18nui.TelemetryNeedsAttentionSub.Text(ctx),
		Action:       ui.LinkButton(ui.LinkButtonConfig{Label: i18nui.TelemetryViewAllIssues.Text(ctx), Href: link(s.IssuesPath(), "window", wkey), Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall}),
		HeadingLevel: 2,
	}, table)
}

func (s *Screens) openIssues(store *itel.Store, from, now time.Time, limit int) []itel.Issue {
	issues, _, err := store.Issues(from, time.Time{}, itel.MaxIssues)
	if err != nil || len(issues) == 0 {
		return nil
	}
	triage := s.tel.Triage()
	var open []itel.Issue
	for _, is := range issues {
		st := triage.EffectiveStatus(is.ID, is.Last, now)
		if st == itel.IssueOpen || st == itel.IssueRegressed {
			open = append(open, is)
			if len(open) == limit {
				break
			}
		}
	}
	return open
}

func (s *Screens) inboxRow(ctx context.Context, is itel.Issue, aff int64, now time.Time, wkey string) ui.Row {
	what := is.Err
	if what == "" {
		what = i18nui.TelemetryIssueNoError.Text(ctx)
	}
	titleParts := []render.HTML{
		ui.Link(ui.LinkConfig{Href: link(s.IssuesPath(), "sel", is.ID, "window", wkey), Text: what}),
	}
	if is.Route != "" {
		titleParts = append(titleParts, ui.Muted(render.Text(is.Route)))
	}
	badges := []render.HTML{statusBadge(ctx, is.Status, true, 0)}
	if s.tel.Triage().EffectiveStatus(is.ID, is.Last, now) == itel.IssueRegressed {
		badges = append(badges, ui.StatusBadge(ui.StatusBadgeConfig{Label: i18nui.TelemetryIssueRegressed.Text(ctx), Variant: ui.StatusDanger}))
	}
	if aff > 0 {
		badges = append(badges, ui.StatusBadge(ui.StatusBadgeConfig{
			Label:   i18nui.TelemetryUsersAffected.Text(ctx, map[string]any{"n": i18n.Number(ctx, aff)}),
			Variant: ui.StatusDanger,
		}))
	}
	return ui.Row{
		ID: "inb-" + is.ID,
		Cells: map[string]render.HTML{
			"issue":  ui.Stack(ui.StackConfig{Gap: ui.GapXS}, titleParts...),
			"status": ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS, Align: ui.AlignCenter, Justify: ui.JustifyEnd, NoWrap: true}, badges...),
			"count":  render.Text(i18n.Number(ctx, is.Count) + "×"),
			"seen":   ui.Muted(render.Text(ui.Ago(ctx, now, is.Last))),
			"trace": ui.Link(ui.LinkConfig{
				Href:    link(s.RequestsPath(), "show", "failed", "issue", is.ID, "window", wkey, "trace", is.LastTraceID) + atTop,
				Text:    i18nui.TelemetryIssueLatest.Text(ctx),
				Variant: ui.LinkAction,
			}),
		},
	}
}

type legendItem struct {
	label string
	tone  ui.StatusVariant
}

func seriesLegend(items ...legendItem) render.HTML {
	pills := make([]render.HTML, len(items))
	for i, it := range items {
		pills[i] = ui.StatusBadge(ui.StatusBadgeConfig{Label: it.label, Variant: it.tone})
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter}, pills...)
}

func buildChartMarkers(releases []itel.ReleaseMarker, first, now time.Time, step time.Duration, n int) []ui.ChartMarker {
	var markers []ui.ChartMarker
	for _, rm := range releases {
		if rm.Time.Before(first) || !rm.Time.Before(now) {
			continue
		}
		idx := int(rm.Time.Sub(first) / step)
		if idx > 0 && idx < n {
			markers = append(markers, ui.ChartMarker{Index: idx, Label: rm.Release, Color: "warning"})
		}
	}
	return markers
}

func share(ctx context.Context, part, whole int64) string {
	if whole <= 0 {
		return i18n.Percent(ctx, 0)
	}
	f := float64(part) / float64(whole)
	switch {
	case part > 0 && f < 0.001:
		return i18n.Percent(ctx, max(f, 0.0001), i18n.MaxFraction(2))
	case part > 0 && f < 0.1:
		return i18n.Percent(ctx, f, i18n.MaxFraction(1))
	}
	return i18n.Percent(ctx, f)
}

func within(ctx context.Context, d time.Duration) string {
	text := ui.DurationText(ctx, itel.RoundDuration(d))
	if d >= itel.StatsCeiling {
		return i18nui.TelemetryOrMore.Text(ctx, map[string]any{"duration": text})
	}
	return text
}

func pctDelta(ctx context.Context, cur, prev int64) string {
	if prev <= 0 {
		return ""
	}
	diff := float64(cur-prev) / float64(prev)
	sign := "+"
	if diff < 0 {
		sign = "−"
		diff = -diff
	}
	return i18nui.TelemetryDeltaVsPrev.Text(ctx, map[string]any{
		"delta": sign + i18n.Percent(ctx, diff, i18n.MaxFraction(1)),
	})
}

func (s *Screens) totals(ctx context.Context, t, prev itel.StatsCount, vis itel.VisitorSummary, wkey string) render.HTML {
	ofAll := func(n int64) string {
		return i18nui.TelemetryStatShare.Text(ctx, map[string]any{"share": share(ctx, n, t.N)})
	}
	slowLabel := i18nui.TelemetryStatSlow.Text(ctx)
	if at := s.tel.SlowThreshold(); at > 0 {
		slowLabel = i18nui.TelemetryStatSlowAt.Text(ctx, map[string]any{"duration": ui.DurationText(ctx, at)})
	}
	failedTrend := ofAll(t.Failed)
	if vis.Affected > 0 {
		failedTrend += " · " + i18nui.TelemetryUsersAffected.Text(ctx, map[string]any{"n": i18n.Number(ctx, vis.Affected)})
	}
	failed := ui.StatCardConfig{
		Label: i18nui.TelemetryStatFailed.Text(ctx), Value: i18n.Number(ctx, t.Failed),
		Trend: failedTrend, Plain: true,
		Href: link(s.RequestsPath(), "show", "failed", "window", wkey),
	}
	if t.Failed > 0 {
		failed.Direction = ui.TrendDown
	}
	reqCard := ui.StatCardConfig{
		Label: i18nui.TelemetryChartRequests.Text(ctx),
		Value: i18n.Number(ctx, t.N),
		Trend: pctDelta(ctx, t.N, prev.N),
		Plain: true,
	}
	p95Card := ui.StatCardConfig{
		Label: i18nui.TelemetryStatP95.Text(ctx),
		Value: within(ctx, t.P95),
		Plain: true,
	}
	if t.P99 > 0 {
		p95Card.Trend = i18nui.TelemetryStatP99Detail.Text(ctx, map[string]any{"duration": within(ctx, t.P99)})
	}
	// Keep StatStrip even-count (4 or 6 cells) so 2-column mobile never leaves
	// an awkward lonely full-width orphan cell.
	cells := make([]render.HTML, 0, 6)
	if vis.Unique > 0 || vis.NewUsers > 0 || vis.Arrivals > 0 {
		val := vis.Unique
		if val == 0 {
			val = vis.Arrivals
		}
		trend := ""
		switch {
		case vis.ActiveNow > 0:
			trend = i18nui.TelemetryUsersTrend.Text(ctx, map[string]any{
				"new": i18n.Number(ctx, vis.NewUsers), "active": i18n.Number(ctx, vis.ActiveNow),
			})
		case vis.NewUsers > 0:
			trend = i18nui.TelemetryUsersNewOnly.Text(ctx, map[string]any{"new": i18n.Number(ctx, vis.NewUsers)})
		case vis.Arrivals > 0:
			trend = i18nui.TelemetryUsersArrivals.Text(ctx, map[string]any{"n": i18n.Number(ctx, vis.Arrivals)})
		}
		cells = append(cells,
			ui.StatCard(ui.StatCardConfig{
				Label: i18nui.TelemetryStatUsers.Text(ctx),
				Value: i18n.Number(ctx, val),
				Trend: trend,
				Plain: true,
			}),
			ui.StatCard(ui.StatCardConfig{
				Label: i18nui.TelemetryNewUsers.Text(ctx),
				Value: i18n.Number(ctx, vis.NewUsers),
				Trend: share(ctx, vis.NewUsers, max(val, 1)),
				Plain: true,
			}),
		)
	}
	cells = append(cells,
		ui.StatCard(reqCard),
		ui.StatCard(failed),
		ui.StatCard(ui.StatCardConfig{
			Label: slowLabel, Value: i18n.Number(ctx, t.Slow), Trend: ofAll(t.Slow), Plain: true,
			Href: link(s.RequestsPath(), "show", "slow", "window", wkey),
		}),
		ui.StatCard(p95Card),
	)
	return ui.StatStrip(ui.StatStripConfig{Label: i18nui.TelemetryStats.Text(ctx), Cells: cells})
}

// byteText writes a size the way a machine's are read.
func byteText(ctx context.Context, n int64) string {
	v, unit := itel.ByteSize(n)
	if unit == "GB" {
		return i18nui.TelemetryBytesGB.Text(ctx, map[string]any{"n": i18n.Number(ctx, v, i18n.MaxFraction(1))})
	}
	return i18nui.TelemetryBytesMB.Text(ctx, map[string]any{"n": i18n.Number(ctx, v)})
}

const diskWarnAt = 90

func (s *Screens) machine(ctx context.Context, sp span, host itel.HostSeries, now time.Time) render.HTML {
	l := host.Latest
	const dash = "–"
	unknown := i18nui.TelemetryNotKnown.Text(ctx)
	usedOf := func(used, total int64) string {
		return i18nui.TelemetryUsedOf.Text(ctx, map[string]any{"used": byteText(ctx, used), "total": byteText(ctx, total)})
	}
	cpu := ui.StatCardConfig{Label: i18nui.TelemetryCPU.Text(ctx), Value: dash, Trend: unknown, Plain: true}
	if l.CPU >= 0 {
		cpu.Value, cpu.Trend = i18n.Percent(ctx, l.CPU), i18nui.TelemetryAllCores.Text(ctx)
	}
	mem := ui.StatCardConfig{Label: i18nui.TelemetryMemory.Text(ctx), Value: dash, Trend: unknown, Plain: true}
	if p := l.MemPercent(); p >= 0 {
		mem.Value, mem.Trend = i18n.Percent(ctx, float64(p)/100), usedOf(l.MemUsed, l.MemTotal)
	}
	disk := ui.StatCardConfig{Label: i18nui.TelemetryDisk.Text(ctx), Value: dash, Trend: unknown, Plain: true}
	if p := l.DiskPercent(); p >= 0 {
		disk.Value, disk.Trend = i18n.Percent(ctx, float64(p)/100), usedOf(l.DiskUsed, l.DiskTotal)
		if p >= diskWarnAt {
			disk.Direction = ui.TrendDown
			disk.Trend = i18nui.TelemetryDiskNearlyFull.Text(ctx, map[string]any{"used": disk.Trend})
		}
	}
	proc := ui.StatCardConfig{Label: i18nui.TelemetryProcess.Text(ctx), Value: byteText(ctx, l.HeldBytes()), Plain: true,
		Trend: i18nui.TelemetryGoroutines.Text(ctx, map[string]any{"n": i18n.Number(ctx, l.Goroutines)})}
	strip := ui.StatStrip(ui.StatStripConfig{Label: i18nui.TelemetryMachineStats.Text(ctx), Cells: []render.HTML{
		ui.StatCard(cpu), ui.StatCard(mem), ui.StatCard(disk), ui.StatCard(proc)}})

	var haveCPU, haveMem bool
	cpuVals := make([]float64, len(host.Points))
	memVals := make([]float64, len(host.Points))
	cpuBars := make([]ui.BarChartBar, len(host.Points))
	memBars := make([]ui.BarChartBar, len(host.Points))
	for i, p := range host.Points {
		at := barTime(ctx, p.Time, now)
		cpuVals[i], memVals[i] = math.NaN(), math.NaN()
		cpuBars[i] = ui.BarChartBar{Label: at, Value: math.NaN()}
		memBars[i] = ui.BarChartBar{Label: at, Value: math.NaN(), Color: "info"}
		if p.CPU >= 0 {
			v := math.Round(p.CPU*1000) / 10
			cpuVals[i], cpuBars[i].Value, haveCPU = v, v, true
		}
		if p.MemTotal > 0 {
			v := math.Round(float64(min(p.MemUsed, p.MemTotal))/float64(p.MemTotal)*1000) / 10
			memVals[i], memBars[i].Value, haveMem = v, v, true
		}
	}
	var cards []render.HTML
	if haveCPU {
		cards = append(cards, s.lineOrBarPercentCard(ctx, sp, "telemetry-chart-cpu", i18nui.TelemetryChartCPU, i18nui.TelemetrySeriesCPU.Text(ctx), "primary", cpuVals, cpuBars, host.Points[0].Time, now))
	}
	if haveMem {
		cards = append(cards, s.lineOrBarPercentCard(ctx, sp, "telemetry-chart-memory", i18nui.TelemetryChartMemory, i18nui.TelemetrySeriesMemory.Text(ctx), "info", memVals, memBars, host.Points[0].Time, now))
	}
	var charts render.HTML
	if len(cards) > 0 {
		charts = ui.Grid(ui.GridConfig{Min: "22rem", Gap: ui.GapLG, Fill: true}, cards...)
	}
	read := i18nui.TelemetryUTC.Text(ctx, map[string]any{"time": i18n.Time(ctx, l.Time.UTC(), i18n.TimeShort)})
	if n := now.UTC(); l.Time.UTC().Year() != n.Year() || l.Time.UTC().YearDay() != n.YearDay() {
		read = i18nui.TelemetryUTC.Text(ctx, map[string]any{"time": i18n.DateTime(ctx, l.Time.UTC(), i18n.DateShort, i18n.TimeShort)})
	}
	return ui.Section(ui.SectionConfig{Heading: i18nui.TelemetryMachine.Text(ctx), Description: i18nui.TelemetryMachineSub.Text(ctx, map[string]any{"time": read}), Compact: true, Ctx: ctx},
		page(strip, charts))
}

func (s *Screens) lineOrBarPercentCard(ctx context.Context, sp span, id string, title i18n.Phrase, seriesName, color string, vals []float64, bars []ui.BarChartBar, first, now time.Time) render.HTML {
	finiteCount := 0
	for _, v := range vals {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			finiteCount++
		}
	}
	if finiteCount < 2 {
		return s.chartCard(ctx, sp, id, title, bars, 100, first, now, percentOf100, 3)
	}
	about := sp.bar.Text(ctx)
	if p := peak(ctx, bars, percentOf100); p != "" {
		about += " " + p
	}
	chart := ui.LineChart(ui.LineChartConfig{
		Ctx:        ctx,
		Width:      chartWidth,
		Height:     chartHeight,
		FullWidth:  true,
		ShowAxis:   true,
		Max:        100,
		LabelledBy: id + "-title",
		Series: []ui.LineSeries{
			{Name: seriesName, Values: vals, Color: color, Area: true},
		},
	})
	return s.wrapChartCard(ctx, id, title, about, chart, first, now, 3)
}

type chartSeriesData struct {
	reqVals, failVals, s4Vals, p50Vals, p95Vals, p99Vals []float64
	reqBars, failBars, p95Bars                           []ui.BarChartBar
	has4xx                                               bool
}

func extractChartSeries(ctx context.Context, points []itel.StatsPoint, now time.Time) chartSeriesData {
	n := len(points)
	d := chartSeriesData{
		reqVals: make([]float64, n), failVals: make([]float64, n), s4Vals: make([]float64, n),
		p50Vals: make([]float64, n), p95Vals: make([]float64, n), p99Vals: make([]float64, n),
		reqBars: make([]ui.BarChartBar, n), failBars: make([]ui.BarChartBar, n), p95Bars: make([]ui.BarChartBar, n),
	}
	for i, p := range points {
		at := barTime(ctx, p.Time, now)
		d.reqVals[i], d.failVals[i], d.s4Vals[i] = float64(p.N), float64(p.Failed), float64(p.S4xx)
		if p.S4xx > 0 {
			d.has4xx = true
		}
		d.p50Vals[i] = float64(p.P50.Microseconds()) / 1000
		d.p95Vals[i] = float64(p.P95.Microseconds()) / 1000
		d.p99Vals[i] = float64(p.P99.Microseconds()) / 1000
		d.reqBars[i] = ui.BarChartBar{Label: at, Value: d.reqVals[i]}
		d.failBars[i] = ui.BarChartBar{Label: at, Value: d.failVals[i], Color: "danger"}
		d.p95Bars[i] = ui.BarChartBar{Label: at, Value: d.p95Vals[i], Color: "warning"}
	}
	return d
}

func (s *Screens) charts(ctx context.Context, sp span, points, prevPoints []itel.StatsPoint, releases []itel.ReleaseMarker, vis itel.VisitorSummary, visPoints []itel.VisitorPoint, now time.Time) render.HTML {
	d := extractChartSeries(ctx, points, now)
	first := points[0].Time
	markers := buildChartMarkers(releases, first, now, sp.step, len(points))
	cards := []render.HTML{
		s.requestsChartCard(ctx, sp, d, prevPoints, markers, first, now),
		s.failedChartCard(ctx, sp, d, markers, first, now),
		s.latencyChartCard(ctx, sp, d, markers, first, now),
	}
	if uc := s.usersChartCard(ctx, sp, releases, vis, visPoints, now); uc != "" {
		cards = append(cards, uc)
	}
	return ui.Grid(ui.GridConfig{Min: "26rem", Gap: ui.GapLG}, cards...)
}

func chartAbout(ctx context.Context, sp span, bars []ui.BarChartBar, fig func(context.Context, float64) string) string {
	about := sp.bar.Text(ctx)
	if pk := peak(ctx, bars, fig); pk != "" {
		about += " " + pk
	}
	return about
}

func wholeCount(ctx context.Context, v float64) string { return i18n.Number(ctx, int(math.Round(v))) }

func millisText(ctx context.Context, v float64) string {
	return ui.DurationText(ctx, time.Duration(v*float64(time.Millisecond)))
}

func (s *Screens) requestsChartCard(ctx context.Context, sp span, d chartSeriesData, prevPoints []itel.StatsPoint, markers []ui.ChartMarker, first, now time.Time) render.HTML {
	series := []ui.LineSeries{{Name: i18nui.TelemetrySeriesRequests.Text(ctx), Values: d.reqVals, Color: "primary", Area: true}}
	var legend render.HTML
	if n := min(len(prevPoints), len(d.reqVals)); n > 0 && anyPositive(prevPoints[:n]) {
		prevVals := make([]float64, n)
		for i, pp := range prevPoints[:n] {
			prevVals[i] = float64(pp.N)
		}
		series = append(series, ui.LineSeries{Name: i18nui.TelemetrySeriesPrev.Text(ctx), Values: prevVals, Color: "info", Dashed: true})
		legend = seriesLegend(legendItem{i18nui.TelemetrySeriesRequests.Text(ctx), ui.StatusInfo}, legendItem{i18nui.TelemetrySeriesPrev.Text(ctx), ui.StatusNeutral})
	}
	chart := ui.LineChart(ui.LineChartConfig{
		Ctx: ctx, Width: chartWidth, Height: chartHeight, FullWidth: true, ShowAxis: true,
		Markers: markers, LabelledBy: "telemetry-chart-requests-title", Series: series,
	})
	return s.wrapChartCardLegend(ctx, "telemetry-chart-requests", i18nui.TelemetryChartRequests, chartAbout(ctx, sp, d.reqBars, wholeCount), legend, chart, first, now, 2)
}

func (s *Screens) failedChartCard(ctx context.Context, sp span, d chartSeriesData, markers []ui.ChartMarker, first, now time.Time) render.HTML {
	series := []ui.LineSeries{{Name: i18nui.TelemetrySeriesFailed.Text(ctx), Values: d.failVals, Color: "danger", Area: true}}
	var legend render.HTML
	if d.has4xx {
		series = append(series, ui.LineSeries{Name: i18nui.TelemetrySeries4xx.Text(ctx), Values: d.s4Vals, Color: "warning"})
		legend = seriesLegend(legendItem{i18nui.TelemetrySeriesFailed.Text(ctx), ui.StatusDanger}, legendItem{i18nui.TelemetrySeries4xx.Text(ctx), ui.StatusWarning})
	}
	chart := ui.LineChart(ui.LineChartConfig{
		Ctx: ctx, Width: chartWidth, Height: chartHeight, FullWidth: true, ShowAxis: true,
		Markers: markers, LabelledBy: "telemetry-chart-failed-title", Series: series,
	})
	return s.wrapChartCardLegend(ctx, "telemetry-chart-failed", i18nui.TelemetryChartFailed, chartAbout(ctx, sp, d.failBars, wholeCount), legend, chart, first, now, 2)
}

func (s *Screens) latencyChartCard(ctx context.Context, sp span, d chartSeriesData, markers []ui.ChartMarker, first, now time.Time) render.HTML {
	series := []ui.LineSeries{
		{Name: i18nui.TelemetrySeriesP99.Text(ctx), Values: d.p99Vals, Color: "danger"},
		{Name: i18nui.TelemetrySeriesP95.Text(ctx), Values: d.p95Vals, Color: "warning", Area: true},
		{Name: i18nui.TelemetrySeriesP50.Text(ctx), Values: d.p50Vals, Color: "info"},
	}
	legend := seriesLegend(
		legendItem{i18nui.TelemetrySeriesP50.Text(ctx), ui.StatusInfo},
		legendItem{i18nui.TelemetrySeriesP95.Text(ctx), ui.StatusWarning},
		legendItem{i18nui.TelemetrySeriesP99.Text(ctx), ui.StatusDanger},
	)
	var slowRef *ui.ChartReference
	if th := s.tel.SlowThreshold(); th > 0 {
		slowRef = &ui.ChartReference{Value: float64(th.Microseconds()) / 1000, Label: ui.DurationText(ctx, th), Color: "warning"}
	}
	chart := ui.LineChart(ui.LineChartConfig{
		Ctx: ctx, Width: chartWidth, Height: chartHeight, FullWidth: true, ShowAxis: true,
		Markers: markers, Reference: slowRef, LabelledBy: "telemetry-chart-p95-title", Series: series,
		FormatY: func(v float64) string { return millisText(ctx, v) },
	})
	return s.wrapChartCardLegend(ctx, "telemetry-chart-p95", i18nui.TelemetryChartP95, chartAbout(ctx, sp, d.p95Bars, millisText), legend, chart, first, now, 2)
}

func (s *Screens) usersChartCard(ctx context.Context, sp span, releases []itel.ReleaseMarker, vis itel.VisitorSummary, visPoints []itel.VisitorPoint, now time.Time) render.HTML {
	if (vis.Unique == 0 && vis.NewUsers == 0) || len(visPoints) < 2 {
		return ""
	}
	uVals, nVals, uBars := make([]float64, len(visPoints)), make([]float64, len(visPoints)), make([]ui.BarChartBar, len(visPoints))
	for i, vp := range visPoints {
		uVals[i], nVals[i] = float64(vp.Unique), float64(vp.NewUsers)
		uBars[i] = ui.BarChartBar{Label: barTime(ctx, vp.Time, now), Value: uVals[i]}
	}
	uFirst := visPoints[0].Time
	uChart := ui.LineChart(ui.LineChartConfig{
		Ctx: ctx, Width: chartWidth, Height: chartHeight, FullWidth: true, ShowAxis: true,
		Markers: buildChartMarkers(releases, uFirst, now, sp.step, len(visPoints)), LabelledBy: "telemetry-chart-users-title",
		Series: []ui.LineSeries{
			{Name: i18nui.TelemetrySeriesUnique.Text(ctx), Values: uVals, Color: "primary", Area: true},
			{Name: i18nui.TelemetrySeriesNew.Text(ctx), Values: nVals, Color: "success"},
		},
	})
	uParts := []render.HTML{
		seriesLegend(legendItem{i18nui.TelemetrySeriesUnique.Text(ctx), ui.StatusInfo}, legendItem{i18nui.TelemetrySeriesNew.Text(ctx), ui.StatusSuccess}),
		uChart,
		s.chartTimeRange(ctx, uFirst, now),
	}
	if prog := newUsersProgress(ctx, vis); prog != "" {
		uParts = append(uParts, prog)
	}
	return ui.Card(ui.CardConfig{
		Heading: i18nui.TelemetryChartUsers.Text(ctx), Description: chartAbout(ctx, sp, uBars, wholeCount),
		ID: "telemetry-chart-users", HeadingLevel: 2,
	}, ui.Stack(ui.StackConfig{Gap: ui.GapSM}, uParts...))
}

func newUsersProgress(ctx context.Context, vis itel.VisitorSummary) render.HTML {
	if vis.Unique <= 0 || vis.NewUsers <= 0 {
		return ""
	}
	returning := max(vis.Unique-vis.NewUsers, 0)
	pct := min(100, float64(vis.NewUsers)*100/float64(vis.Unique))
	desc := share(ctx, vis.NewUsers, vis.Unique) + " " + i18nui.TelemetrySeriesNew.Text(ctx) +
		" · " + i18n.Number(ctx, returning) + " " + i18nui.TelemetryReturningUsers.Text(ctx)
	if vis.Arrivals > 0 {
		desc += " · " + i18n.Number(ctx, vis.Arrivals) + " " + i18nui.TelemetryArrivals.Text(ctx)
	}
	return ui.Progress(ui.ProgressConfig{
		Label: i18nui.TelemetryNewShare.Text(ctx), ShowLabel: true, Value: pct, Max: 100, Description: desc,
	})
}

func anyPositive(pts []itel.StatsPoint) bool {
	for _, p := range pts {
		if p.N > 0 {
			return true
		}
	}
	return false
}

func (s *Screens) alertsAndHealth(ctx context.Context, store *itel.Store) render.HTML {
	rules := s.tel.AlertRules()
	firing := s.tel.Firing()
	firingByName := map[string]bool{}
	for _, a := range firing {
		firingByName[a.Rule.Name] = true
	}

	var ruleCard render.HTML
	if len(rules) > 0 {
		cols := []ui.Column{
			{Key: "rule", Header: i18nui.TelemetryAlertRuleCol.Text(ctx), Phone: ui.PhoneTitle, Wrap: true},
			{Key: "state", Header: i18nui.TelemetryAlertStateCol.Text(ctx), Align: "end", Phone: ui.PhoneMeta},
		}
		rows := make([]ui.Row, len(rules))
		for i, r := range rules {
			badge := ui.StatusBadge(ui.StatusBadgeConfig{Label: i18nui.TelemetryAlertStateOK.Text(ctx), Variant: ui.StatusSuccess})
			if firingByName[r.Name] {
				badge = ui.StatusBadge(ui.StatusBadgeConfig{Label: i18nui.TelemetryAlertStateFiring.Text(ctx), Variant: ui.StatusDanger})
			}
			desc := r.Name
			if r.Route != "" {
				desc += " (" + r.Route + ")"
			}
			rows[i] = ui.Row{ID: "rule-" + strconv.Itoa(i), Cells: map[string]render.HTML{
				"rule":  render.Text(desc),
				"state": badge,
			}}
		}
		ruleCard = ui.Card(ui.CardConfig{Heading: i18nui.TelemetryAlertRules.Text(ctx), HeadingLevel: 3},
			ui.DataTableRows(ui.DataTableConfig{Ctx: ctx, Caption: i18nui.TelemetryAlertRules.Text(ctx), CaptionHidden: true, Responsive: ui.ResponsiveRows}, cols, rows))
	}

	st := s.tel.Stats()
	used, sealed, _, _ := store.DiskUsage()
	capBytes := store.MaxDiskBytes()
	storageVal := byteText(ctx, used)
	storageTrend := i18nui.TelemetrySealedDays.Text(ctx, map[string]any{"n": i18n.Number(ctx, sealed)})
	if capBytes > 0 {
		storageVal = i18nui.TelemetryUsedOf.Text(ctx, map[string]any{"used": byteText(ctx, used), "total": byteText(ctx, capBytes)})
	}
	dropped := st.TracesDropped + st.LinesDropped + st.SpansDropped
	healthCard := ui.Card(ui.CardConfig{Heading: i18nui.TelemetryAlertsHeading.Text(ctx), HeadingLevel: 3},
		ui.MetricBand(ui.MetricBandConfig{
			Label: i18nui.TelemetryAlertsHeading.Text(ctx),
			Items: []ui.MetricBandItem{
				{Label: i18nui.TelemetryStorageUsed.Text(ctx), Value: storageVal, Hint: storageTrend},
				{Label: i18nui.TelemetryTracesKept.Text(ctx), Value: i18n.Number(ctx, st.Traces),
					Hint: i18nui.TelemetrySampledOut.Text(ctx, map[string]any{"n": i18n.Number(ctx, st.TracesSampledOut)})},
				{Label: i18nui.TelemetryDropped.Text(ctx), Value: i18n.Number(ctx, dropped)},
			},
		}))

	if ruleCard == "" {
		return healthCard
	}
	return ui.Grid(ui.GridConfig{Min: "22rem", Gap: ui.GapLG}, ruleCard, healthCard)
}

func (s *Screens) routeTable(ctx context.Context, routes []itel.RouteStats, q url.Values, wkey string) render.HTML {
	return s.routeTableWithDur(ctx, routes, 0, q, wkey)
}

func (s *Screens) routeTableWithDur(ctx context.Context, routes []itel.RouteStats, totalDur time.Duration, q url.Values, wkey string) render.HTML {
	return s.countTable(ctx, routes, totalDur, q, wkey, i18nui.TelemetryRoutes, i18nui.TelemetryColRoute, i18nui.TelemetryColRequests, true, "sort", "dir")
}

func (s *Screens) jobTable(ctx context.Context, jobs []itel.RouteStats, q url.Values, wkey string) render.HTML {
	return s.countTable(ctx, jobs, 0, q, wkey, i18nui.TelemetryJobs, i18nui.TelemetryColJob, i18nui.TelemetryColRuns, false, "jsort", "jdir")
}

var sortKeys = map[string]func(a, b itel.RouteStats) int{
	"n":      func(a, b itel.RouteStats) int { return cmp.Compare(b.N, a.N) },
	"failed": func(a, b itel.RouteStats) int { return cmp.Compare(b.Failed, a.Failed) },
	"slow":   func(a, b itel.RouteStats) int { return cmp.Compare(b.Slow, a.Slow) },
	"p50":    func(a, b itel.RouteStats) int { return cmp.Compare(b.P50, a.P50) },
	"p95":    func(a, b itel.RouteStats) int { return cmp.Compare(b.P95, a.P95) },
	"p99":    func(a, b itel.RouteStats) int { return cmp.Compare(b.P99, a.P99) },
	"time":   func(a, b itel.RouteStats) int { return cmp.Compare(b.TotalDur, a.TotalDur) },
	"route":  func(a, b itel.RouteStats) int { return strings.Compare(b.Route, a.Route) },
}

var overviewSorts = []string{"sort", "dir", "jsort", "jdir"}

func sortOf(q url.Values, sortParam, dirParam string, slow bool) (key string, dir ui.SortDir) {
	key, dir = param(q, sortParam), ui.SortDesc
	if _, ok := sortKeys[key]; !ok || ((key == "slow" || key == "time") && !slow) {
		return "n", ui.SortDesc
	}
	if param(q, dirParam) == "asc" {
		dir = ui.SortAsc
	}
	return key, dir
}

func (s *Screens) countTable(ctx context.Context, routes []itel.RouteStats, totalDur time.Duration, q url.Values, wkey string, caption, name, count i18n.Phrase, slow bool, sortParam, dirParam string) render.HTML {
	key, dir := sortOf(q, sortParam, dirParam, slow)
	routes = sortRouteStats(routes, key, dir)
	left := max(len(routes)-routesShown, 0)
	routes = routes[:len(routes)-left]
	cols := countTableColumns(ctx, name, count, slow, totalDur)
	carried := countTableCarried(q, wkey)
	var slowTh time.Duration
	if s.tel != nil {
		slowTh = s.tel.SlowThreshold()
	}
	rows := make([]ui.Row, len(routes))
	for i, r := range routes {
		rows[i] = s.countTableRow(ctx, r, sortParam+strconv.Itoa(i), totalDur, slowTh, slow, wkey)
	}
	var note render.HTML
	if left > 0 {
		note = ui.Muted(render.Text(i18nui.TelemetryRoutesMore.Text(ctx, map[string]any{"n": i18n.Number(ctx, left)})))
	}
	return page(
		ui.DataTableRows(ui.DataTableConfig{Ctx: ctx, Responsive: ui.ResponsiveRows,
			Caption: caption.Text(ctx), SortBy: key, SortDir: dir,
			Path: s.OverviewPath(), Query: carried, SortParam: sortParam, DirParam: dirParam}, cols, rows),
		note)
}

func sortRouteStats(routes []itel.RouteStats, key string, dir ui.SortDir) []itel.RouteStats {
	out := slices.Clone(routes)
	slices.SortStableFunc(out, func(a, b itel.RouteStats) int {
		c := sortKeys[key](a, b)
		if dir == ui.SortAsc {
			return -c
		}
		return c
	})
	return out
}

func countTableColumns(ctx context.Context, name, count i18n.Phrase, slow bool, totalDur time.Duration) []ui.Column {
	cols := []ui.Column{
		{Key: "route", Header: name.Text(ctx), Wrap: true, Sortable: true, Phone: ui.PhoneTitle},
		{Key: "n", Header: count.Text(ctx), Align: "end", Sortable: true, Phone: ui.PhoneDetail},
		{Key: "failed", Header: i18nui.TelemetryColFailed.Text(ctx), Align: "end", Sortable: true, Phone: ui.PhoneMeta},
	}
	if slow {
		cols = append(cols, ui.Column{Key: "slow", Header: i18nui.TelemetryColSlow.Text(ctx), Align: "end", Sortable: true})
	}
	cols = append(cols,
		ui.Column{Key: "p50", Header: i18nui.TelemetryColHalf.Text(ctx), Align: "end", Sortable: true},
		ui.Column{Key: "p95", Header: i18nui.TelemetryColP95.Text(ctx), Align: "end", Sortable: true, Phone: ui.PhoneSubtitle},
		ui.Column{Key: "p99", Header: i18nui.TelemetryColP99.Text(ctx), Align: "end", Sortable: true})
	if slow && totalDur > 0 {
		cols = append(cols, ui.Column{Key: "time", Header: i18nui.TelemetryColTimeShare.Text(ctx), Align: "end", Sortable: true})
	}
	return cols
}

func countTableCarried(q url.Values, wkey string) url.Values {
	carried := url.Values{}
	if wkey != "" {
		carried.Set("window", wkey)
	}
	for _, name := range overviewSorts {
		if v := param(q, name); v != "" {
			carried.Set(name, v)
		}
	}
	return carried
}

func (s *Screens) countTableRow(ctx context.Context, r itel.RouteStats, rowID string, totalDur, slowTh time.Duration, slow bool, wkey string) ui.Row {
	route := render.Text(r.Route)
	if r.Route != itel.OtherRoute {
		route = ui.Link(ui.LinkConfig{Href: link(s.RequestsPath(), "route", r.Route, "window", wkey), Text: r.Route})
	}
	p95Cell := render.HTML(render.Text(within(ctx, r.P95)))
	if slow && slowTh > 0 && r.P95 >= slowTh {
		p95Cell = ui.StatusBadge(ui.StatusBadgeConfig{Label: within(ctx, r.P95), Variant: ui.StatusWarning})
	}
	cells := map[string]render.HTML{
		"route":  route,
		"n":      render.Text(i18n.Number(ctx, r.N)),
		"failed": failedShareBadge(ctx, r.Failed, r.N),
		"p50":    render.Text(within(ctx, r.P50)),
		"p95":    p95Cell,
		"p99":    render.Text(within(ctx, r.P99)),
	}
	if slow {
		cells["slow"] = countWithShare(ctx, r.Slow, r.N)
		if totalDur > 0 {
			cells["time"] = render.Text(share(ctx, r.TotalDur.Microseconds(), totalDur.Microseconds()))
		}
	}
	return ui.Row{ID: rowID, Cells: cells}
}

func countWithShare(ctx context.Context, n, of int64) render.HTML {
	if n == 0 {
		return ui.Muted(render.Text(i18n.Number(ctx, 0)))
	}
	return render.Text(i18nui.TelemetryCountShare.Text(ctx, map[string]any{"count": i18n.Number(ctx, n), "share": share(ctx, n, of)}))
}

func failedShareBadge(ctx context.Context, n, of int64) render.HTML {
	if n == 0 {
		return ui.Muted(render.Text(i18n.Number(ctx, 0)))
	}
	lbl := i18nui.TelemetryCountShare.Text(ctx, map[string]any{"count": i18n.Number(ctx, n), "share": share(ctx, n, of)})
	variant := ui.StatusWarning
	if of > 0 && float64(n)/float64(of) >= 0.05 {
		variant = ui.StatusDanger
	}
	return ui.StatusBadge(ui.StatusBadgeConfig{Label: lbl, Variant: variant})
}

func barTime(ctx context.Context, t, now time.Time) string {
	u, n := t.UTC(), now.UTC()
	if u.Year() == n.Year() && u.YearDay() == n.YearDay() {
		return i18n.Time(ctx, u, i18n.TimeShort)
	}
	return i18n.DateTime(ctx, u, i18n.DateShort, i18n.TimeShort)
}

func percentOf100(ctx context.Context, v float64) string { return i18n.Percent(ctx, v/100) }

func peak(ctx context.Context, bars []ui.BarChartBar, figure func(context.Context, float64) string) string {
	at := -1
	for i, b := range bars {
		if b.Value > 0 && (at < 0 || b.Value >= bars[at].Value) {
			at = i
		}
	}
	if at < 0 {
		return ""
	}
	return i18nui.TelemetryChartPeak.Text(ctx, map[string]any{"value": figure(ctx, bars[at].Value), "time": bars[at].Label})
}

func (s *Screens) chartCard(ctx context.Context, sp span, id string, title i18n.Phrase, bars []ui.BarChartBar, top float64, first, now time.Time, figure func(context.Context, float64) string, level int) render.HTML {
	about := sp.bar.Text(ctx)
	if p := peak(ctx, bars, figure); p != "" {
		about += " " + p
	}
	chart := ui.BarChart(ui.BarChartConfig{Ctx: ctx, Bars: bars, Width: chartWidth, Height: chartHeight, ShowAxis: true, HideValues: true, Max: top, LabelledBy: id + "-title"})
	return s.wrapChartCard(ctx, id, title, about, chart, first, now, level)
}

func (s *Screens) wrapChartCard(ctx context.Context, id string, title i18n.Phrase, about string, chart render.HTML, first, now time.Time, level int) render.HTML {
	return s.wrapChartCardLegend(ctx, id, title, about, "", chart, first, now, level)
}

func (s *Screens) wrapChartCardLegend(ctx context.Context, id string, title i18n.Phrase, about string, legend, chart render.HTML, first, now time.Time, level int) render.HTML {
	parts := make([]render.HTML, 0, 3)
	if legend != "" {
		parts = append(parts, legend)
	}
	parts = append(parts, chart, s.chartTimeRange(ctx, first, now))
	return ui.Card(ui.CardConfig{Heading: title.Text(ctx), Description: about, ID: id, HeadingLevel: level},
		ui.Stack(ui.StackConfig{Gap: ui.GapSM}, parts...))
}

func (s *Screens) chartTimeRange(ctx context.Context, first, now time.Time) render.HTML {
	end := func(t time.Time, zone bool) render.HTML {
		u := t.UTC()
		text := i18n.Time(ctx, u, i18n.TimeShort)
		if f, n := first.UTC(), now.UTC(); !zone && (f.Year() != n.Year() || f.YearDay() != n.YearDay()) {
			text = i18n.DateTime(ctx, u, i18n.DateShort, i18n.TimeShort)
		}
		if zone {
			text = i18nui.TelemetryUTC.Text(ctx, map[string]any{"time": text})
		}
		return ui.Muted(html.Time(html.TimeConfig{Datetime: u.Format(time.RFC3339)}, render.Text(text)))
	}
	return ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyBetween, NoWrap: true}, end(first, false), end(now, true))
}
