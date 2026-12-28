package main

import (
	"context"
	"math/rand/v2"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const (
	liveDashTopic     = "live-dashboard-demo"
	liveDashStatsID   = "livedash-stats"
	liveDashFeedID    = "livedash-feed"
	liveDashJobsID    = "livedash-jobs"
	liveDashFeedCap   = 8
	liveDashSeriesCap = 16
)

var (
	dash              = store.New("dash")
	dashIncidentsOpen = dash.Int("incidentsOpen", 0)
	dashIncidentsAckd = dash.Int("incidentsAckd", 0)
	dashStatus        = store.Computed[string](dash, "status", "dash.status", "dash.incidentsOpen", "dash.incidentsAckd")
)

type liveDashJob struct {
	ID, Name, Status string
	Progress         int
}

type liveDashData struct {
	throughput, workers, depth, p99, ok, total int64
	series                                     []float64
	feed                                       []ui.TimelineEvent
	jobs                                       []liveDashJob
}

type liveDashState struct {
	mu sync.Mutex
	d  liveDashData
}

var liveDash = &liveDashState{d: liveDashData{
	throughput: 1840, workers: 12, depth: 46, p99: 142, ok: 1821, total: 1840,
	series: []float64{1620, 1700, 1680, 1755, 1810, 1840},
	jobs: []liveDashJob{
		{ID: "job-ingest-04", Name: "ingest-batch-04", Status: "running", Progress: 62},
		{ID: "job-index-12", Name: "reindex-users", Status: "running", Progress: 28},
		{ID: "job-export-21", Name: "export-csv-daily", Status: "queued", Progress: 0},
	},
	feed: []ui.TimelineEvent{
		{Title: "ingest-batch-03 completed", Meta: "just now", Variant: ui.TimelineSuccess},
		{Title: "Queue depth above 100", Meta: "12s ago", Variant: ui.TimelineWarn},
		{Title: "Worker pool scaled to 12", Meta: "45s ago", Variant: ui.TimelineInfo},
	},
}}

func (s *liveDashState) snapshot() liveDashData {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := s.d
	snap.series = append([]float64(nil), s.d.series...)
	snap.feed = append([]ui.TimelineEvent(nil), s.d.feed...)
	snap.jobs = append([]liveDashJob(nil), s.d.jobs...)
	return snap
}

func (s *liveDashState) tick() {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := &s.d
	d.throughput = min(max(d.throughput+int64(rand.IntN(400)-200), 500), 5000)
	d.workers = min(max(d.workers+int64(rand.IntN(3)-1), 4), 24)
	d.depth = min(max(d.depth+int64(rand.IntN(80)-40), 0), 800)
	d.p99 = min(max(d.p99+int64(rand.IntN(40)-20), 50), 500)
	d.total = d.throughput
	d.ok = d.total - int64(rand.IntN(6))

	d.series = append(d.series, float64(d.throughput))
	if len(d.series) > liveDashSeriesCap {
		d.series = d.series[len(d.series)-liveDashSeriesCap:]
	}
	if rand.IntN(10) < 7 {
		d.feed = append(d.feed, dashRandomEvent(d.depth, d.p99))
		if len(d.feed) > liveDashFeedCap*2 {
			d.feed = d.feed[len(d.feed)-liveDashFeedCap*2:]
		}
	}
	for i := range d.jobs {
		if d.jobs[i].Status != "running" {
			continue
		}
		if d.jobs[i].Progress += 8 + rand.IntN(18); d.jobs[i].Progress >= 100 {
			d.jobs[i].Progress, d.jobs[i].Status = 100, "done"
		}
	}
	if rand.IntN(4) == 0 {
		for i := range d.jobs {
			if d.jobs[i].Status == "done" {
				d.jobs[i] = dashRandomJob()
				break
			}
		}
	}
}

type dashIslandPusher interface {
	PresenceSessions(topic string) []string
	PushUpdate(island.IslandUpdate, string)
}

func (s *liveDashState) pushAll(push dashIslandPusher) {
	sessions := push.PresenceSessions(liveDashTopic)
	if len(sessions) == 0 {
		return
	}
	snap := s.snapshot()
	for _, isl := range []struct {
		id string
		h  render.HTML
	}{
		{liveDashStatsID, renderDashStats(snap)},
		{liveDashFeedID, renderDashFeed(snap)},
		{liveDashJobsID, renderDashJobs(snap)},
	} {
		update := island.IslandUpdate{IslandID: isl.id, HTML: string(isl.h)}
		for _, sid := range sessions {
			push.PushUpdate(update, sid)
		}
	}
}

func dashStatusLabel(open, _ int) string {
	switch {
	case open <= 0:
		return "All systems operational"
	case open <= 2:
		return "Degraded: " + strconv.Itoa(open) + " open"
	default:
		return "Major incident: " + strconv.Itoa(open) + " open"
	}
}

func dashRandomEvent(depth, p99 int64) ui.TimelineEvent {
	switch rand.IntN(4) {
	case 0:
		return ui.TimelineEvent{Title: "Batch processed", Meta: "just now", Variant: ui.TimelineSuccess}
	case 1:
		if depth > 200 {
			return ui.TimelineEvent{Title: "Queue depth above 200", Meta: "just now", Variant: ui.TimelineWarn}
		}
		return ui.TimelineEvent{Title: "Throughput nominal", Meta: "just now", Variant: ui.TimelineInfo}
	case 2:
		if p99 > 300 {
			return ui.TimelineEvent{Title: "p99 latency above 300ms", Meta: "just now", Variant: ui.TimelineDanger}
		}
		return ui.TimelineEvent{Title: "Latency steady", Meta: "just now", Variant: ui.TimelineInfo}
	default:
		return ui.TimelineEvent{Title: "Worker pool rebalanced", Meta: "just now", Variant: ui.TimelineInfo}
	}
}

var dashJobCounter atomic.Uint64

func dashRandomJob() liveDashJob {
	n := dashJobCounter.Add(1)
	names := []string{"ingest-batch", "reindex", "export-csv", "compact-segments", "snapshot-upload"}
	id := names[int(n)%len(names)] + "-" + strconv.FormatUint(n, 10)
	return liveDashJob{ID: id, Name: id, Status: "queued"}
}

func renderDashStats(s liveDashData) render.HTML {
	dir := func(prev, cur int64) ui.TrendDirection {
		if cur > prev {
			return ui.TrendUp
		}
		if cur < prev {
			return ui.TrendDown
		}
		return ui.TrendFlat
	}
	return ui.Grid(ui.GridConfig{Min: "12rem"},
		ui.StatCard(ui.StatCardConfig{Label: "Throughput", Value: strconv.FormatInt(s.throughput, 10) + " ev/s", Direction: ui.TrendUp, Trend: "live"}),
		ui.StatCard(ui.StatCardConfig{Label: "Active workers", Value: strconv.FormatInt(s.workers, 10), Direction: ui.TrendFlat, Trend: "steady"}),
		ui.StatCard(ui.StatCardConfig{Label: "Queue depth", Value: strconv.FormatInt(s.depth, 10), Direction: dir(50, s.depth), Trend: "live"}),
		ui.StatCard(ui.StatCardConfig{Label: "Latency p99", Value: strconv.FormatInt(s.p99, 10) + " ms", Direction: dir(150, s.p99), Trend: "live"}),
	)
}

func renderDashPollCards(s liveDashData) render.HTML {
	return ui.Grid(ui.GridConfig{Min: "12rem"},
		ui.StatCard(ui.StatCardConfig{Label: "Queue depth (polled)", Value: strconv.FormatInt(s.depth, 10), Direction: ui.TrendFlat, Trend: "every 5s"}),
		ui.StatCard(ui.StatCardConfig{Label: "Fragment rendered", Value: time.Now().Format("15:04:05"), Direction: ui.TrendFlat, Trend: "server clock"}),
	)
}

func renderDashFeed(s liveDashData) render.HTML {
	events := s.feed
	if len(events) > liveDashFeedCap {
		events = events[len(events)-liveDashFeedCap:]
	}
	if len(events) == 0 {
		return html.Paragraph(html.TextConfig{}, ui.Muted(render.Text("No activity yet. Events will appear here as they arrive.")))
	}
	return ui.Timeline(ui.TimelineConfig{Events: events})
}

func renderDashJobs(s liveDashData) render.HTML {
	rows := make([]ui.Row, len(s.jobs))
	for i, j := range s.jobs {
		progress := strconv.Itoa(j.Progress) + "%"
		if j.Status == "done" {
			progress = "100%"
		}
		rows[i] = ui.Row{ID: j.ID, Cells: map[string]render.HTML{
			"job": render.Text(j.Name), "status": render.Text(j.Status), "progress": render.Text(progress),
		}}
	}
	return ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{
		{Key: "job", Header: "Job"}, {Key: "status", Header: "Status"}, {Key: "progress", Header: "Progress", Align: "end"},
	}, rows)
}

func renderDashConsole(ctx context.Context) render.HTML {
	dashStatus.Seed(ctx, dashStatusLabel(dashIncidentsOpen.Default(), dashIncidentsAckd.Default()))
	controls := ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
		ui.Button(ui.ButtonConfig{Label: "Open incident", AriaLabel: "Open a new incident", ExtraAttrs: html.Attrs{"data-cui-signal-inc": dashIncidentsOpen.Name() + ":1"}}),
		ui.Button(ui.ButtonConfig{Label: "Resolve incident", AriaLabel: "Resolve one open incident", Variant: ui.ButtonSecondary, ExtraAttrs: html.Attrs{"data-cui-signal-inc": dashIncidentsOpen.Name() + ":-1"}}),
		ui.Button(ui.ButtonConfig{Label: "Acknowledge", AriaLabel: "Acknowledge one incident", Variant: ui.ButtonSecondary, ExtraAttrs: html.Attrs{"data-cui-signal-inc": dashIncidentsAckd.Name() + ":1"}}),
	)
	statusPill := ui.StatusPill(ui.StatusPillConfig{
		Slice: dashStatus, Ctx: ctx, Tone: ui.StatusPillAccent,
		ExtraAttrs: html.Attrs{"aria-live": "polite", "aria-atomic": "true"},
	})
	return ui.Card(ui.CardConfig{
		Heading: "Operational status", HeadingLevel: 2,
		Description: "A store.Computed slice derives this label from two client-side signals. The +/- buttons mutate them locally; the reducer runs in the browser and the pill updates live. No RPC, no round-trip.",
	}, controls, html.Div(html.DivConfig{Role: "status", AriaLabel: "Operational status"}, ui.Stack(ui.StackConfig{Gap: ui.GapSM, Align: ui.AlignStart},
		statusPill,
		html.Paragraph(html.TextConfig{}, ui.Muted(
			render.Text("Open "), dashIncidentsOpen.Bind(ctx, "span", nil),
			render.Text(" · Acknowledged "), dashIncidentsAckd.Bind(ctx, "span", nil),
		)),
	)))
}

type LiveDashboardScreen struct{ component.ContextOnly }

func (*LiveDashboardScreen) ScreenTitle(context.Context) string { return "Live dashboard" }
func (*LiveDashboardScreen) ScreenDescription(context.Context) string {
	return "Live-data reference: SSE island push, computed signals, bounded feed"
}
func (*LiveDashboardScreen) ScreenType() app.ScreenType              { return app.ScreenPage }
func (*LiveDashboardScreen) PresenceTopics(context.Context) []string { return []string{liveDashTopic} }

func (*LiveDashboardScreen) RenderCtx(ctx context.Context) render.HTML {
	snap := liveDash.snapshot()
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.NetworkRetryBanner(ui.NetworkRetryBannerConfig{
			HealthEndpoint: "/__site/livedash/health", Title: "Live updates paused", RetryLabel: "Reconnect",
			Description: "The dashboard's SSE stream went quiet. Your last-known values are still on screen; reconnect to refresh.",
		}),
		ui.PageHeader(ui.PageHeaderConfig{
			Eyebrow: "Example · Live dashboards", Title: "Queue ops: live dashboard",
			Subtitle: "A realistic ops dashboard composed from existing primitives: SSE island push for metric StatCards, a bounded Timeline activity feed, a keyed jobs DataTable, a store.Computed status label, and the connection-health banner. See /docs/live-dashboards for the composition guide.",
		}),
		html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-cui-push": "", "data-island": liveDashStatsID}, AriaLabel: "Live metrics"}, renderDashStats(snap)),
		ui.Card(ui.CardConfig{
			Heading: "The same metrics, polled", HeadingLevel: 2,
			Description: "This block is rung 3 of the reactivity ladder: data-cui-poll re-fetches a server-rendered fragment every 5 seconds. No SSE, no held connection, no fanout: any replica answers the GET. The stat cards above are rung 4: the server pushes the moment a tick lands. See /docs/reactivity for when each rung fits.",
		}, html.Div(html.DivConfig{
			AriaLabel: "Polled metrics", ExtraAttrs: html.Attrs{"data-cui-poll": "5s", "data-cui-poll-src": "/__site/livedash/poll-fragment"},
		}, renderDashPollCards(snap))),
		ui.Grid(ui.GridConfig{Min: "24rem", Gap: ui.GapLG},
			ui.Card(ui.CardConfig{Heading: "Activity feed", HeadingLevel: 2},
				html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-cui-push": "", "data-island": liveDashFeedID}, Role: "status", AriaLabel: "Recent activity"}, renderDashFeed(snap))),
			ui.Card(ui.CardConfig{Heading: "Jobs", HeadingLevel: 2},
				html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-cui-push": "", "data-island": liveDashJobsID}, AriaLabel: "Job status"}, renderDashJobs(snap))),
		),
		renderDashConsole(ctx),
		ui.Section(ui.SectionConfig{Heading: "How this is wired", Compact: true},
			html.UnorderedList(html.ListConfig{},
				html.ListItem(html.ListItemConfig{}, render.Text("Open this page in a second browser (or private window). Both see the same metric ticks because the push is broadcast to every session on the "+liveDashTopic+" presence topic.")),
				html.ListItem(html.ListItemConfig{}, render.Text("SSE is best-effort: a dropped frame is gone. The dashboard reconstructs on reconnect: point a fetch at /__site/livedash/refresh?island=stats to reconcile.")),
				html.ListItem(html.ListItemConfig{}, render.Text("On an authenticated app you would set host.Islands.AuthorizeTopic to gate "+liveDashTopic+" by tenant: the push wiring is identical, only the ACL changes.")),
				html.ListItem(html.ListItemConfig{}, render.Text("Metric StatCards are NOT aria-live (high-frequency numbers would flood screen readers); the activity feed carries the polite-announcement lane.")),
			)),
	)
}
