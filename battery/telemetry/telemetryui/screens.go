// Package telemetryui draws the request and log screens over the files
// battery/telemetry writes: the kept requests, one request's steps and
// log lines, and the log itself, each filtered through its query string.
package telemetryui

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/battery/telemetry"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/browserzone"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
	itel "github.com/DonaldMurillo/gofastr/internal/telemetry"
)

const (
	requestsPerPage = 25
	logsPerPage     = 25
	maxParam        = 256
)

// Screens draws the pages for one telemetry plugin at one place in the
// app's URLs.
type Screens struct {
	tel          *telemetry.Plugin
	base         string
	tabs         bool
	now          func() time.Time
	searchBudget time.Duration
	firingNow    func() []telemetry.Alert

	// Live, when set, returns the URL that serves a list's rows alone
	// ("requests" or "logs", drawn by RequestsRows and LogsRows).
	Live func(list string) string

	// TriageURL, when set, is the POST endpoint that handles issue triage
	// mutations via HandleTriage.
	TriageURL string
}

const liveEvery = 10 * time.Second

func (s *Screens) rows(live bool, src string, parts ...render.HTML) render.HTML {
	body := page(parts...)
	if !live {
		return body
	}
	return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{
		"data-cui-poll":     liveEvery.String(),
		"data-cui-poll-src": src,
	}}, body)
}

const liveWindowMax = 24 * time.Hour

func (s *Screens) keepsCurrent(cur cursor, win window, narrowed bool) bool {
	return s.Live != nil && !cur.set() && win.span > 0 && win.span <= liveWindowMax && !narrowed
}

func (s *Screens) liveBadge(ctx context.Context, live bool) render.HTML {
	if !live {
		return ""
	}
	return ui.PollingIndicator(ui.PollingIndicatorConfig{Ctx: ctx})
}

// NewScreens returns the screens for tel, linking to each other under
// base ("/telemetry", "/admin/telemetry").
func NewScreens(tel *telemetry.Plugin, base string, tabs bool) *Screens {
	return &Screens{tel: tel, base: strings.TrimRight(base, "/"), tabs: tabs, now: time.Now, searchBudget: 3 * time.Second, firingNow: tel.Firing}
}

// RequestsPath, IssuesPath and LogsPath are where the host serves the
// three pages.
func (s *Screens) RequestsPath() string { return s.base + "/requests" }

// IssuesPath is where the host serves the issues page.
func (s *Screens) IssuesPath() string { return s.base + "/issues" }

// LogsPath is where the host serves the logs page.
func (s *Screens) LogsPath() string { return s.base + "/logs" }

func param(q url.Values, name string) string {
	v := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, q.Get(name))
	for len(v) > maxParam {
		_, size := utf8.DecodeLastRuneInString(v)
		v = v[:len(v)-size]
	}
	return v
}

func choice(q url.Values, name string) string {
	return asciicase.Lower(strings.TrimSpace(param(q, name)))
}

func query(ctx context.Context) url.Values {
	if r := appui.RequestFromContext(ctx); r != nil && r.URL != nil {
		return r.URL.Query()
	}
	return url.Values{}
}

type window struct {
	key   string
	label i18n.Phrase
	span  time.Duration
}

var windows = []window{
	{"1h", i18nui.TelemetryWindowHour, time.Hour},
	{"24h", i18nui.TelemetryWindowDay, 24 * time.Hour},
	{"7d", i18nui.TelemetryWindowWeek, 7 * 24 * time.Hour},
	{"all", i18nui.TelemetryWindowAll, 0},
}

const defaultWindow = "24h"

func (s *Screens) pickWindow(q url.Values) (window, time.Time) {
	key := choice(q, "window")
	for _, w := range windows {
		if w.key == key || (key == "" && w.key == defaultWindow) {
			if w.span == 0 {
				return w, time.Time{}
			}
			return w, s.now().Add(-w.span)
		}
	}
	return s.pickWindow(url.Values{})
}

// windowParam is the window a URL carries: nothing for the default
// window, which every page reads anyway.
func windowParam(key string) string {
	if key == defaultWindow {
		return ""
	}
	return key
}

// carriedWindow is the window parameter of q as a link carries it:
// windowParam of the chosen key, and nothing for a key that is no
// choice, which a link must not repeat.
func carriedWindow(q url.Values) string {
	key := choice(q, "window")
	if !slices.ContainsFunc(windows, func(w window) bool { return w.key == key }) {
		return ""
	}
	return windowParam(key)
}

type cursor struct{ before, after time.Time }

func (c cursor) set() bool { return !c.before.IsZero() || !c.after.IsZero() }

func readCursor(q url.Values) cursor {
	var c cursor
	if t, err := time.Parse(time.RFC3339Nano, param(q, "before")); err == nil {
		c.before = t
	}
	if t, err := time.Parse(time.RFC3339Nano, param(q, "after")); err == nil && c.before.IsZero() {
		c.after = t
	}
	return c
}

func (c cursor) bounds(from time.Time) (lo, hi time.Time, oldestFirst bool) {
	lo, hi = from, c.before
	if !c.after.IsZero() {
		if c.after.After(lo) {
			lo = c.after
		}
		oldestFirst = true
	}
	return lo, hi, oldestFirst
}

func stampParam(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func cursorParam(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return stampParam(t)
}

func trim[T any](c cursor, rows []T, limit int) (page []T, hasNewer, hasOlder bool) {
	extra := len(rows) > limit
	switch {
	case !c.after.IsZero():
		if extra {
			rows = rows[len(rows)-limit:]
		}
		return rows, extra, true
	default:
		if extra {
			rows = rows[:limit]
		}
		return rows, !c.before.IsZero(), extra
	}
}

func pagerSummary(ctx context.Context, c cursor, n int, newerAt, olderAt, newest, oldest time.Time) string {
	if (!c.set() && olderAt.IsZero() && newerAt.IsZero()) || n == 0 {
		return ""
	}
	o, nw := browserzone.In(ctx, oldest), browserzone.In(ctx, newest)
	fromStr, toStr := i18n.Time(ctx, o, i18n.TimeShort), i18n.Time(ctx, nw, i18n.TimeShort)
	if !sameDay(ctx, oldest, newest) {
		fromStr = i18n.DateTime(ctx, o, i18n.DateShort, i18n.TimeShort)
		toStr = i18n.DateTime(ctx, nw, i18n.DateShort, i18n.TimeShort)
	}
	if zoneName(ctx, oldest) != zoneName(ctx, newest) {
		fromStr = zoned(ctx, oldest, fromStr)
	}
	toStr = zoned(ctx, newest, toStr)
	return i18nui.TelemetryPageRange.Text(ctx, map[string]any{
		"n":    i18n.Number(ctx, n),
		"from": fromStr,
		"to":   toStr,
	})
}

func pagerNav(ctx context.Context, c cursor, n int, newerAt, olderAt time.Time, here func(before, after string) string) render.HTML {
	if !c.set() && olderAt.IsZero() && newerAt.IsZero() {
		return ""
	}
	step := func(label i18n.Phrase, href string, on bool) render.HTML {
		if !on {
			return ui.Button(ui.ButtonConfig{Ctx: ctx, Label: label.Text(ctx), Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall, Disabled: true})
		}
		return ui.LinkButton(ui.LinkButtonConfig{Label: label.Text(ctx), Href: href, Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall})
	}
	links := make([]render.HTML, 0, 3)
	if c.set() {
		links = append(links, ui.LinkButton(ui.LinkButtonConfig{Label: i18nui.TelemetryNewest.Text(ctx), Href: here("", ""), Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall}))
	}
	if n > 0 || !newerAt.IsZero() || !olderAt.IsZero() {
		links = append(links,
			step(i18nui.TelemetryNewer, here("", stampParam(newerAt)), !newerAt.IsZero()),
			step(i18nui.TelemetryOlder, here(stampParam(olderAt), ""), !olderAt.IsZero()))
	}
	return html.Nav(html.NavConfig{Label: i18nui.TelemetryPaging.Text(ctx)},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS, Align: ui.AlignCenter, NoWrap: true}, links...))
}

func neighbours(n int, hasNewer, hasOlder bool, newest, oldest time.Time) (newerAt, olderAt time.Time) {
	if n > 0 && hasNewer {
		newerAt = newest.Add(time.Nanosecond)
	}
	if n > 0 && hasOlder {
		olderAt = oldest.Add(-time.Nanosecond)
	}
	return newerAt, olderAt
}

func link(path string, pairs ...string) string {
	q := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			q.Set(pairs[i], pairs[i+1])
		}
	}
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

const atTop = "#top"

const (
	tabOverview = iota
	tabRequests
	tabIssues
	tabLogs
)

func (s *Screens) tabNav(ctx context.Context, current int) render.HTML {
	if !s.tabs {
		return ""
	}
	wkey := carriedWindow(query(ctx))
	to := func(path string) string { return link(path, "window", wkey) }
	return ui.TabNav(ui.TabNavConfig{
		Label: i18nui.TelemetryNav.Text(ctx),
		Items: []ui.TabNavItem{
			{Text: i18nui.TelemetryOverview.Text(ctx), Href: to(s.OverviewPath()), Current: current == tabOverview},
			{Text: i18nui.TelemetryRequests.Text(ctx), Href: to(s.RequestsPath()), Current: current == tabRequests},
			{Text: i18nui.TelemetryIssues.Text(ctx), Href: to(s.IssuesPath()), Current: current == tabIssues},
			{Text: i18nui.TelemetryLogs.Text(ctx), Href: to(s.LogsPath()), Current: current == tabLogs},
		},
	})
}

// RequestsTitle names the requests page for the browser tab and the route
// announcement: one request, the failed or slow ones, or all.
func (s *Screens) RequestsTitle(ctx context.Context) string {
	q := query(ctx)
	if id := strings.TrimSpace(param(q, "trace")); id != "" {
		return i18nui.TelemetryTitleRequest.Text(ctx, map[string]any{"id": id[:min(len(id), 8)]})
	}
	switch choice(q, "show") {
	case "failed":
		return i18nui.TelemetryTitleFailed.Text(ctx)
	case "slow":
		return i18nui.TelemetryTitleSlow.Text(ctx)
	}
	return i18nui.TelemetryRequests.Text(ctx)
}

// LogsTitle names the logs page, with the search when there is one.
func (s *Screens) LogsTitle(ctx context.Context) string {
	if text := strings.TrimSpace(param(query(ctx), "q")); text != "" {
		return i18nui.TelemetryTitleLogSearch.Text(ctx, map[string]any{"text": text})
	}
	return i18nui.TelemetryLogs.Text(ctx)
}

// Tabs draws the links between the four pages for a host that puts them
// in its own frame, outside the page's main region (a skip link then
// skips them).
func (s *Screens) Tabs(ctx context.Context, path string) render.HTML {
	current := tabOverview
	switch strings.TrimRight(path, "/") {
	case s.RequestsPath():
		current = tabRequests
	case s.IssuesPath():
		current = tabIssues
	case s.LogsPath():
		current = tabLogs
	}
	on := *s
	on.tabs = true
	return on.tabNav(ctx, current)
}

func (s *Screens) firing(ctx context.Context) render.HTML {
	alerts := s.firingNow()
	if len(alerts) == 0 {
		return ""
	}
	lines := make([]render.HTML, len(alerts))
	for i, a := range alerts {
		if a.Rule.Kind == telemetry.AlertDisk {
			lines[i] = html.Div(html.DivConfig{}, render.Text(i18nui.TelemetryAlertDisk.Text(ctx, map[string]any{
				"name": a.Rule.Name, "share": i18n.Percent(ctx, float64(a.Count)/100)})))
			continue
		}
		phrase := i18nui.TelemetryAlertFailed
		if a.Rule.Kind == telemetry.AlertSlow {
			phrase = i18nui.TelemetryAlertSlow
		}
		within := a.Rule.Within
		if within == 0 {
			within = 5 * time.Minute
		}
		lines[i] = html.Div(html.DivConfig{}, render.Text(phrase.Text(ctx, map[string]any{
			"name": a.Rule.Name, "count": i18n.Number(ctx, a.Count), "minutes": i18n.Number(ctx, int(within/time.Minute))})))
	}
	return ui.Callout(ui.CalloutConfig{Variant: ui.StatusDanger, Standing: true}, ui.Stack(ui.StackConfig{Gap: ui.GapSM}, lines...))
}

func page(parts ...render.HTML) render.HTML {
	kept := parts[:0:0]
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG}, kept...)
}

func problem(ctx context.Context, msg i18n.Phrase) render.HTML {
	return ui.Callout(ui.CalloutConfig{Variant: ui.StatusDanger}, render.Text(msg.Text(ctx)))
}

func timeCell(ctx context.Context, now, t time.Time) render.HTML {
	at := browserzone.In(ctx, t)
	full := i18n.DateTime(ctx, at, i18n.DateMedium, i18n.TimeLong)
	shown := full
	if sameDay(ctx, t, now) {
		shown = i18n.Time(ctx, at, i18n.TimeLong)
	}
	return html.Time(html.TimeConfig{Datetime: t.UTC().Format(time.RFC3339Nano),
		ExtraAttrs: html.Attrs{"title": full + " (" + ui.Ago(ctx, now, t) + ")"}},
		render.Text(shown))
}

func rangeLinksFull(ctx context.Context, choices []window, current string, href func(key string) string) render.HTML {
	items := make([]ui.SegmentLink, len(choices))
	for i, w := range choices {
		items[i] = ui.SegmentLink{Text: w.label.Text(ctx), Href: href(windowParam(w.key)), Current: w.key == current}
	}
	return ui.SegmentedLinks(ui.SegmentedLinksConfig{Label: i18nui.TelemetryWindow.Text(ctx), Items: items, FullWidth: true, Ctx: ctx})
}

func windowFacet(ctx context.Context, current string) ui.Facet {
	opts := make([]ui.FacetOption, len(windows))
	for i, w := range windows {
		val := windowParam(w.key)
		opts[i] = ui.FacetOption{Label: w.label.Text(ctx), Value: val}
	}
	return ui.Facet{
		Name:    "window",
		Label:   i18nui.TelemetryWindow.Text(ctx),
		Options: opts,
		Value:   windowParam(current),
	}
}

// Requests draws the list of kept requests, or one request when the query
// names a trace.
func (s *Screens) Requests(ctx context.Context) render.HTML { return s.requests(ctx, false) }

// RequestsRows draws the requests list's table and pager alone, for the
// same query: what the newest page re-fetches.
func (s *Screens) RequestsRows(ctx context.Context) render.HTML { return s.requests(ctx, true) }

func (s *Screens) requests(ctx context.Context, rowsOnly bool) render.HTML {
	q := query(ctx)
	if id, ok := requestedTraceID(q, rowsOnly); ok {
		if rowsOnly {
			return ""
		}
		return s.request(ctx, id, q)
	}
	store := s.tel.Reader()
	header := ui.PageHeader(ui.PageHeaderConfig{
		Title:    i18nui.TelemetryRequests.Text(ctx),
		Subtitle: i18nui.TelemetryRequestsSub.Text(ctx),
	})
	if store == nil {
		return page(s.tabNav(ctx, tabRequests), header, problem(ctx, i18nui.TelemetryNotReady))
	}
	return s.renderRequestsList(ctx, store, q, header, rowsOnly)
}

func requestedTraceID(q url.Values, rowsOnly bool) (string, bool) {
	if id := strings.ToLower(strings.TrimSpace(param(q, "trace"))); id != "" {
		return id, true
	}
	search := strings.TrimSpace(param(q, "q"))
	if !rowsOnly && isHexLen(search, 32) {
		return strings.ToLower(search), true
	}
	return "", false
}

type reqFilter struct {
	path, show, route, issue, search, minMS, maxMS, sinceP, untilP, wkey string
	minDur, maxDur                                                       time.Duration
	since, until                                                         time.Time
}

func (f reqFilter) link(extra ...string) string {
	args := []string{
		"show", f.show, "route", f.route, "issue", f.issue, "q", f.search,
		"min_ms", f.minMS, "max_ms", f.maxMS, "since", f.sinceP, "until", f.untilP, "window", f.wkey,
	}
	args = append(args, extra...)
	return link(f.path, args...)
}

func (s *Screens) renderRequestsList(ctx context.Context, store *itel.Store, q url.Values, header render.HTML, rowsOnly bool) render.HTML {
	show, route, issue := choice(q, "show"), param(q, "route"), param(q, "issue")
	search := strings.TrimSpace(param(q, "q"))
	win, from := s.pickWindow(q)
	cur := readCursor(q)
	since, until := parseLogBounds(q)
	lo, hi, oldestFirst := applyLogBounds(cur, from, since, until)
	minDur, maxDur := parseDurRange(q)
	tq := itel.TraceQuery{Route: route, Search: search, Issue: issue, From: lo, To: hi, MinDur: minDur, MaxDur: maxDur, OldestFirst: oldestFirst}
	show = s.narrowByShow(&tq, show)
	traces, err := store.Traces(tq, requestsPerPage+1)
	if err != nil {
		slog.ErrorContext(ctx, "telemetry: list requests", "err", err)
		return page(s.tabNav(ctx, tabRequests), header, problem(ctx, i18nui.TelemetryLoadFailed))
	}
	traces, hasNewer, hasOlder := trim(cur, traces, requestsPerPage)
	f := reqFilter{
		path: s.RequestsPath(), show: show, route: route, issue: issue, search: search,
		minMS: param(q, "min_ms"), maxMS: param(q, "max_ms"),
		sinceP: cursorParam(since), untilP: cursorParam(until),
		wkey: windowParam(win.key), minDur: minDur, maxDur: maxDur, since: since, until: until,
	}
	heatmap := s.maybeRequestHeatmap(ctx, store, tq, cur, win, from, len(traces), f)
	topPager, table := s.requestsTableAndPager(ctx, traces, cur, hasNewer, hasOlder, f)
	if rowsOnly {
		return page(heatmap, topPager, table)
	}
	filters := s.requestsFilterToolbar(ctx, f, win.key)
	chips := s.requestsChips(ctx, f)
	narrowed := route != "" || issue != "" || search != "" || minDur > 0 || maxDur > 0 || !since.IsZero() || !until.IsZero()
	live := s.keepsCurrent(cur, win, narrowed)
	var src string
	if live {
		src = link(s.Live("requests"), "show", show, "route", route, "issue", issue, "window", f.wkey)
	}
	header = ui.PageHeader(ui.PageHeaderConfig{
		Title:    i18nui.TelemetryRequests.Text(ctx),
		Subtitle: i18nui.TelemetryRequestsSub.Text(ctx),
		Actions:  s.liveBadge(ctx, live),
	})
	return page(s.tabNav(ctx, tabRequests), header, s.firing(ctx), filters, chips, s.rows(live, src, heatmap, topPager, table))
}

func (s *Screens) maybeRequestHeatmap(ctx context.Context, store *itel.Store, tq itel.TraceQuery, cur cursor, win window, from time.Time, count int, f reqFilter) render.HTML {
	if cur.set() || win.span == 0 || count == 0 || !f.since.IsZero() || !f.until.IsZero() {
		return ""
	}
	return s.requestHeatmap(ctx, store, tq, from, s.now(), func(band itel.LatencyBand, colFrom, colTo time.Time) string {
		lo := max(band.Min, f.minDur)
		hi := band.Max
		if f.maxDur > 0 && (hi == 0 || f.maxDur < hi) {
			hi = f.maxDur
		}
		minStr, maxStr := "", ""
		if lo > 0 {
			minStr = strconv.FormatInt(lo.Milliseconds(), 10)
		}
		if hi > 0 {
			maxStr = strconv.FormatInt(hi.Milliseconds(), 10)
		}
		nf := f
		nf.minMS, nf.maxMS = minStr, maxStr
		nf.sinceP, nf.untilP = cursorParam(colFrom), cursorParam(colTo)
		nf.wkey = "all"
		return nf.link()
	})
}

func (s *Screens) requestsFilterToolbar(ctx context.Context, f reqFilter, winKey string) render.HTML {
	carried := slices.DeleteFunc([]ui.HiddenField{
		{Name: "route", Value: f.route}, {Name: "issue", Value: f.issue},
		{Name: "min_ms", Value: f.minMS}, {Name: "max_ms", Value: f.maxMS},
		{Name: "since", Value: f.sinceP}, {Name: "until", Value: f.untilP},
	}, func(h ui.HiddenField) bool { return h.Value == "" })
	return ui.FilterToolbar(ui.FilterToolbarConfig{
		Action: f.path, ClientNavigation: true, Dropdown: true, Compact: true, Ctx: ctx,
		Label: i18nui.TelemetryFilters.Text(ctx), ApplyLabel: i18nui.TelemetryFind.Text(ctx),
		Search: &ui.FilterSearch{Name: "q", Value: f.search, Label: i18nui.TelemetrySearchRequests.Text(ctx), Placeholder: i18nui.TelemetrySearchRequestsHint.Text(ctx)},
		Facets: []ui.Facet{
			{
				Name: "show", Label: i18nui.TelemetryShow.Text(ctx), Value: f.show,
				Options: []ui.FacetOption{
					{Label: i18nui.TelemetryShowAll.Text(ctx), Value: ""},
					{Label: i18nui.TelemetryShowFailed.Text(ctx), Value: "failed"},
					{Label: i18nui.TelemetryShowSlow.Text(ctx), Value: "slow"},
					{Label: i18nui.TelemetryShow4xx.Text(ctx), Value: "4xx"},
					{Label: i18nui.TelemetryShow5xx.Text(ctx), Value: "5xx"},
				},
			},
			windowFacet(ctx, winKey),
		},
		Hidden: carried,
	})
}

func (s *Screens) requestsChips(ctx context.Context, f reqFilter) render.HTML {
	noRoute := f
	noRoute.route = ""
	noIssue := f
	noIssue.issue = ""
	noSearch := f
	noSearch.search = ""
	noDur := f
	noDur.minMS, noDur.maxMS = "", ""
	noTime := f
	noTime.sinceP, noTime.untilP = "", ""
	chips := requestFilterChips(ctx, f.route, f.issue, f.search, f.minDur, f.maxDur,
		noRoute.link(), noIssue.link(), noSearch.link(), noDur.link())
	if !f.since.IsZero() || !f.until.IsZero() {
		now := s.now()
		fromText, toText := "…", "…"
		if !f.since.IsZero() {
			fromText = barTime(ctx, f.since, now)
		}
		if !f.until.IsZero() {
			toText = barTime(ctx, f.until, now)
		}
		chips = page(chips, ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Tag(ui.TagConfig{Ctx: ctx, Label: i18nui.TelemetryTimeFilter.Text(ctx, map[string]any{"from": fromText, "to": toText}), Variant: ui.StatusInfo}),
			ui.Link(ui.LinkConfig{Href: noTime.link(), Text: i18nui.TelemetryFilterClear.Text(ctx), Variant: ui.LinkMuted})))
	}
	return chips
}

func (s *Screens) requestsTableAndPager(ctx context.Context, traces []itel.TraceSummary, cur cursor, hasNewer, hasOlder bool, f reqFilter) (topPager, table render.HTML) {
	emptySub := i18nui.TelemetryRequestsEmptySub
	if f.route != "" || f.issue != "" || f.search != "" || f.minDur > 0 || f.maxDur > 0 || !f.since.IsZero() || !f.until.IsZero() {
		emptySub = i18nui.TelemetryRequestsEmptyNarrow
	}
	cols := []ui.Column{
		{Key: "route", Header: i18nui.TelemetryColRoute.Text(ctx), Phone: ui.PhoneTitle, Wrap: true},
		{Key: "status", Header: i18nui.TelemetryColStatus.Text(ctx), Phone: ui.PhoneMeta},
		{Key: "took", Header: i18nui.TelemetryColDuration.Text(ctx), Align: "end", Phone: ui.PhoneDetail},
		{Key: "time", Header: i18nui.TelemetryColTime.Text(ctx), Phone: ui.PhoneSubtitle},
	}
	rows := s.requestRows(ctx, traces, func(traceID string) string {
		return f.link("before", cursorParam(cur.before), "after", cursorParam(cur.after), "trace", traceID) + atTop
	})
	var newest, oldest time.Time
	if len(traces) > 0 {
		newest, oldest = traces[0].Time, traces[len(traces)-1].Time
	}
	newerAt, olderAt := neighbours(len(traces), hasNewer, hasOlder, newest, oldest)
	nav := pagerNav(ctx, cur, len(traces), newerAt, olderAt, func(before, after string) string {
		return f.link("before", before, "after", after) + atTop
	})
	table = ui.DataTableRows(ui.DataTableConfig{
		Ctx: ctx, Caption: i18nui.TelemetryRequests.Text(ctx), CaptionHidden: true,
		Responsive:  ui.ResponsiveRows,
		Summary:     pagerSummary(ctx, cur, len(traces), newerAt, olderAt, newest, oldest),
		FooterTools: nav,
		Empty: ui.EmptyStateConfig{
			Title: i18nui.TelemetryRequestsEmpty.Text(ctx), HeadingLevel: 2, Description: emptySub.Text(ctx),
		},
	}, cols, rows)
	if cur.set() && len(traces) > 0 && nav != "" {
		topPager = ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd}, nav)
	}
	return topPager, table
}

const maxFilterDurMS = int64(24 * time.Hour / time.Millisecond)

func parseDurRange(q url.Values) (minDur, maxDur time.Duration) {
	if v, err := strconv.ParseInt(param(q, "min_ms"), 10, 64); err == nil && v > 0 {
		minDur = time.Duration(min(v, maxFilterDurMS)) * time.Millisecond
	}
	if v, err := strconv.ParseInt(param(q, "max_ms"), 10, 64); err == nil && v > 0 {
		maxDur = time.Duration(min(v, maxFilterDurMS)) * time.Millisecond
	}
	return minDur, maxDur
}

func gridHasPositive(grid [][]float64) bool {
	for _, row := range grid {
		for _, v := range row {
			if v > 0 {
				return true
			}
		}
	}
	return false
}

func (s *Screens) requestHeatmap(ctx context.Context, store *itel.Store, q itel.TraceQuery, from, to time.Time, cellHref func(itel.LatencyBand, time.Time, time.Time) string) render.HTML {
	const cols = 12
	grid, step, err := store.TraceHeatmap(q, from, to, cols, time.Second)
	if err != nil || !gridHasPositive(grid) {
		return ""
	}
	rowLabels := make([]string, len(itel.HeatmapBands))
	for i, b := range itel.HeatmapBands {
		rowLabels[i] = b.Label
	}
	colLabels := make([]string, cols)
	for i := range cols {
		colLabels[i] = barTime(ctx, from.Add(time.Duration(i)*step), to)
	}
	hm := ui.Heatmap(ui.HeatmapConfig{
		Ctx:        ctx,
		Rows:       rowLabels,
		Cols:       colLabels,
		Values:     grid,
		Color:      "info",
		Width:      640,
		FullWidth:  true,
		ShowLegend: true,
		LabelledBy: "telemetry-heatmap-title",
		Format:     func(v float64) string { return i18n.Number(ctx, int(v)) },
		CellHref: func(r, c int) string {
			if r < 0 || r >= len(itel.HeatmapBands) || c < 0 || c >= cols {
				return ""
			}
			colFrom := from.Add(time.Duration(c) * step)
			colTo := minTime(colFrom.Add(step), to)
			return cellHref(itel.HeatmapBands[r], colFrom, colTo)
		},
	})
	return ui.Card(ui.CardConfig{
		ID:           "telemetry-heatmap",
		Heading:      i18nui.TelemetryHeatmapTitle.Text(ctx),
		Description:  i18nui.TelemetryHeatmapSub.Text(ctx),
		HeadingLevel: 2,
	}, hm)
}

func minTime(a, b time.Time) time.Time {
	if a.After(b) {
		return b
	}
	return a
}

func (s *Screens) narrowByShow(tq *itel.TraceQuery, show string) string {
	switch show {
	case "failed":
		tq.Failed = true
	case "slow":
		if s.tel.SlowThreshold() > tq.MinDur {
			tq.MinDur = s.tel.SlowThreshold()
		}
	case "4xx", "5xx":
		tq.StatusClass = show
	default:
		return ""
	}
	return show
}

func requestFilterChips(ctx context.Context, route, issue, search string, minDur, maxDur time.Duration, clearRoute, clearIssue, clearSearch, clearDur string) render.HTML {
	var chips render.HTML
	if route != "" {
		chips = ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Tag(ui.TagConfig{Ctx: ctx, Label: i18nui.TelemetryRouteFilter.Text(ctx, map[string]any{"route": route})}),
			ui.Link(ui.LinkConfig{Href: clearRoute, Text: i18nui.TelemetryRouteClear.Text(ctx), Variant: ui.LinkMuted}))
	}
	if issue != "" {
		chips = page(chips, ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Tag(ui.TagConfig{Ctx: ctx, Label: i18nui.TelemetryIssueFilter.Text(ctx), Variant: ui.StatusInfo}),
			ui.Link(ui.LinkConfig{Href: clearIssue, Text: i18nui.TelemetryIssueClear.Text(ctx)})))
	}
	if search != "" {
		chips = page(chips, ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Tag(ui.TagConfig{Ctx: ctx, Label: i18nui.TelemetrySearchFilter.Text(ctx, map[string]any{"text": search})}),
			ui.Link(ui.LinkConfig{Href: clearSearch, Text: i18nui.TelemetryFilterClear.Text(ctx), Variant: ui.LinkMuted})))
	}
	if minDur > 0 || maxDur > 0 {
		band := ui.DurationText(ctx, minDur) + "–" + ui.DurationText(ctx, maxDur)
		if maxDur == 0 {
			band = "> " + ui.DurationText(ctx, minDur)
		} else if minDur == 0 {
			band = "< " + ui.DurationText(ctx, maxDur)
		}
		chips = page(chips, ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.Tag(ui.TagConfig{Ctx: ctx, Label: i18nui.TelemetryDurFilter.Text(ctx, map[string]any{"band": band}), Variant: ui.StatusWarning}),
			ui.Link(ui.LinkConfig{Href: clearDur, Text: i18nui.TelemetryFilterClear.Text(ctx), Variant: ui.LinkMuted})))
	}
	return chips
}

func (s *Screens) requestRows(ctx context.Context, traces []itel.TraceSummary, open func(traceID string) string) []ui.Row {
	now := s.now()
	rows := make([]ui.Row, len(traces))
	for i, t := range traces {
		rows[i] = ui.Row{ID: t.TraceID, Cells: map[string]render.HTML{
			"route":  requestRouteCell(ctx, t, open(t.TraceID)),
			"status": statusBadge(ctx, t.Status, t.Error, t.FailedSteps),
			"took":   s.requestTookCell(ctx, t.Dur),
			"time":   timeCell(ctx, now, t.Time),
		}}
	}
	return rows
}

func requestRouteCell(ctx context.Context, t itel.TraceSummary, href string) render.HTML {
	name := t.Route
	if name == "" {
		name = i18nui.TelemetryRequest.Text(ctx)
	}
	cell := ui.Link(ui.LinkConfig{Href: href, Text: name,
		ExtraAttrs: html.Attrs{"aria-label": i18nui.TelemetryOpenTraceOf.Text(ctx, map[string]any{
			"route": name, "time": i18n.DateTime(ctx, browserzone.In(ctx, t.Time), i18n.DateMedium, i18n.TimeLong)})}})
	switch p := pathBeside(t.Route, t.Path); {
	case t.Error && t.Err != "":
		return ui.Stack(ui.StackConfig{Gap: ui.GapNone}, cell, ui.Muted(render.Text(t.Err)))
	case p != "":
		return ui.Stack(ui.StackConfig{Gap: ui.GapNone}, cell, ui.Muted(render.Text(p)))
	}
	return cell
}

func (s *Screens) requestTookCell(ctx context.Context, dur time.Duration) render.HTML {
	took := render.HTML(render.Text(ui.DurationText(ctx, dur)))
	if slow := s.tel.SlowThreshold(); slow > 0 && dur >= slow {
		took = ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter, Justify: ui.JustifyEnd, NoWrap: true},
			ui.StatusBadge(ui.StatusBadgeConfig{Label: i18nui.TelemetrySlow.Text(ctx), Variant: ui.StatusWarning}), took)
	}
	return took
}

func pathBeside(route, path string) string {
	if path == "" || route == path || strings.HasSuffix(route, " "+path) {
		return ""
	}
	return path
}

func statusBadge(ctx context.Context, status int, failed bool, failedSteps int) render.HTML {
	label, variant := strconv.Itoa(status), ui.StatusSuccess
	switch {
	case status == 0 && failed:
		label, variant = i18nui.TelemetryFailed.Text(ctx), ui.StatusDanger
	case status == 0:
		label, variant = i18nui.TelemetryNoStatus.Text(ctx), ui.StatusSuccess
	case status >= 500 || failed:
		variant = ui.StatusDanger
	case status >= 400:
		variant = ui.StatusWarning
	}
	badge := ui.StatusBadge(ui.StatusBadgeConfig{Label: label, Variant: variant})
	if failedSteps > 0 && !failed {
		return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			badge, ui.StatusBadge(ui.StatusBadgeConfig{Label: i18nui.TelemetryStepFailed.Text(ctx), Variant: ui.StatusWarning}))
	}
	return badge
}

func isHexLen(s string, want int) bool {
	if len(s) != want {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func (s *Screens) traceSearch(ctx context.Context, value string, carried ...ui.HiddenField) render.HTML {
	carried = slices.DeleteFunc(carried, func(h ui.HiddenField) bool { return h.Value == "" })
	return ui.FilterToolbar(ui.FilterToolbarConfig{
		Hidden: carried,
		Action: s.RequestsPath(), ClientNavigation: true, Compact: true, Ctx: ctx,
		Label:      i18nui.TelemetryFilters.Text(ctx),
		ApplyLabel: i18nui.TelemetryFind.Text(ctx),
		Search:     &ui.FilterSearch{Name: "trace", Value: value, Label: i18nui.TelemetryFindTrace.Text(ctx), Placeholder: i18nui.TelemetryTraceIDHint.Text(ctx)},
		HideReset:  true,
	})
}

func (s *Screens) request(ctx context.Context, id string, q url.Values) render.HTML {
	back, spanHref := s.requestBackAndSpanLinks(ctx, q)
	tr, failPage := s.loadTraceOrMissing(ctx, id, back)
	if failPage != "" {
		return failPage
	}
	return s.renderTracePage(ctx, tr, q, back, spanHref)
}

func (s *Screens) requestBackAndSpanLinks(ctx context.Context, q url.Values) (render.HTML, func(traceID, spanID string) string) {
	wkey := carriedWindow(q)
	show := choice(q, "show")
	if show != "failed" && show != "slow" && show != "4xx" && show != "5xx" {
		show = ""
	}
	cur := readCursor(q)
	since, until := parseLogBounds(q)
	sinceP, untilP := cursorParam(since), cursorParam(until)
	search, minMS, maxMS := param(q, "q"), param(q, "min_ms"), param(q, "max_ms")
	if isHexLen(strings.TrimSpace(search), 32) {
		search = ""
	}
	list := link(s.RequestsPath(), "show", show, "route", param(q, "route"), "issue", param(q, "issue"),
		"q", search, "min_ms", minMS, "max_ms", maxMS, "since", sinceP, "until", untilP, "window", wkey,
		"before", cursorParam(cur.before), "after", cursorParam(cur.after))
	backLabel := i18nui.TelemetryBack
	if list != s.RequestsPath() {
		backLabel = i18nui.TelemetryBackToList
	}
	back := ui.LinkButton(ui.LinkButtonConfig{Label: backLabel.Text(ctx), Href: list, Variant: ui.ButtonSecondary})
	spanHref := func(traceID, spanID string) string {
		return link(s.RequestsPath(), "show", show, "route", param(q, "route"), "issue", param(q, "issue"),
			"q", search, "min_ms", minMS, "max_ms", maxMS, "since", sinceP, "until", untilP, "window", wkey,
			"before", cursorParam(cur.before), "after", cursorParam(cur.after), "trace", traceID, "span", spanID)
	}
	return back, spanHref
}

func (s *Screens) loadTraceOrMissing(ctx context.Context, id string, back render.HTML) (itel.Trace, render.HTML) {
	missing := func(title string, body i18n.Phrase) render.HTML {
		return page(s.tabNav(ctx, tabRequests),
			ui.PageHeader(ui.PageHeaderConfig{Eyebrow: i18nui.TelemetryRequests.Text(ctx), Title: title, Actions: back}),
			ui.Callout(ui.CalloutConfig{Variant: ui.StatusWarning}, render.Text(body.Text(ctx))),
			s.traceSearch(ctx, id))
	}
	store := s.tel.Reader()
	if store == nil {
		return itel.Trace{}, missing(i18nui.TelemetryRequest.Text(ctx), i18nui.TelemetryNotReady)
	}
	line, ok, err := store.TraceByID(id)
	switch {
	case errors.Is(err, itel.ErrBadTraceID):
		return itel.Trace{}, missing(i18nui.TelemetryTraceMissing.Text(ctx), i18nui.TelemetryTraceBadID)
	case err != nil:
		slog.ErrorContext(ctx, "telemetry: read request", "err", err)
		return itel.Trace{}, missing(i18nui.TelemetryRequest.Text(ctx), i18nui.TelemetryLoadFailed)
	case !ok:
		return itel.Trace{}, missing(i18nui.TelemetryTraceMissing.Text(ctx), i18nui.TelemetryTraceMissingSub)
	}
	tr, err := itel.ParseTrace(line)
	if err != nil {
		slog.ErrorContext(ctx, "telemetry: parse request", "err", err)
		return itel.Trace{}, missing(i18nui.TelemetryRequest.Text(ctx), i18nui.TelemetryLoadFailed)
	}
	return tr, ""
}

func (s *Screens) renderTracePage(ctx context.Context, tr itel.Trace, q url.Values, back render.HTML, spanHref func(traceID, spanID string) string) render.HTML {
	title := tr.Route
	if title == "" {
		title = i18nui.TelemetryRequest.Text(ctx)
	}
	header := s.traceHeader(ctx, tr, title, back)
	summary := ui.MetricBand(ui.MetricBandConfig{
		Label: i18nui.TelemetrySummary.Text(ctx),
		Items: []ui.MetricBandItem{
			{Label: i18nui.TelemetryColDuration.Text(ctx), Value: ui.DurationText(ctx, tr.Dur)},
			{Label: i18nui.TelemetryEnded.Text(ctx), Value: i18n.Time(ctx, browserzone.In(ctx, tr.Time), i18n.TimeLong),
				Hint: i18n.Date(ctx, browserzone.In(ctx, tr.Time), i18n.DateMedium)},
			{Label: i18nui.TelemetryStepsCount.Text(ctx), Value: i18n.Number(ctx, len(tr.Spans))},
		},
	})
	wfSteps, inspected := waterfallStepsInteractive(tr, i18nui.TelemetryFailed.Text(ctx), param(q, "span"), func(spanID string) string {
		return spanHref(tr.TraceID, spanID)
	})
	wf := ui.Waterfall(ui.WaterfallConfig{
		Label: i18nui.TelemetryStepsOf.Text(ctx, map[string]any{"route": title}),
		Total: tr.Dur, Steps: wfSteps, Ctx: ctx,
	})
	var inspector render.HTML
	if inspected != nil {
		inspector = spanInspectorCard(ctx, tr, *inspected)
	}
	steps := ui.Section(ui.SectionConfig{Heading: i18nui.TelemetrySteps.Text(ctx), Compact: true, Ctx: ctx}, page(wf, inspector))
	return page(s.tabNav(ctx, tabRequests), header, traceErrorCallout(ctx, tr), detectNPlusOne(ctx, tr), summary, traceBreakdown(ctx, tr),
		ui.DetailList(ui.DetailListConfig{Items: []ui.DetailItem{
			{Label: i18nui.TelemetryTraceID.Text(ctx), Value: ui.ShortID(ui.ShortIDConfig{Value: tr.TraceID, Length: len(tr.TraceID), Ctx: ctx})},
		}}),
		traceStackSection(ctx, tr),
		steps,
		s.traceLogsSection(ctx, tr))
}

func (s *Screens) traceHeader(ctx context.Context, tr itel.Trace, title string, back render.HTML) render.HTML {
	badge := statusBadge(ctx, tr.Status, tr.Error, tr.FailedSteps)
	if slow := s.tel.SlowThreshold(); slow > 0 && tr.Dur >= slow {
		badge = ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			badge, ui.StatusBadge(ui.StatusBadgeConfig{Label: i18nui.TelemetrySlow.Text(ctx), Variant: ui.StatusWarning}))
	}
	actions := back
	if tr.Route != "" {
		actions = ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			ui.LinkButton(ui.LinkButtonConfig{Label: i18nui.TelemetryRouteAll.Text(ctx), Href: link(s.RequestsPath(), "route", tr.Route), Variant: ui.ButtonSecondary}),
			back)
	}
	return ui.PageHeader(ui.PageHeaderConfig{
		Eyebrow: i18nui.TelemetryRequests.Text(ctx), Title: title, Subtitle: pathBeside(tr.Route, tr.Path),
		Badge: badge, Actions: actions,
	})
}

func traceErrorCallout(ctx context.Context, tr itel.Trace) render.HTML {
	if tr.Err == "" || (!tr.Error && tr.FailedSteps == 0) {
		return ""
	}
	variant := ui.StatusWarning
	if tr.Error {
		variant = ui.StatusDanger
	}
	return ui.Callout(ui.CalloutConfig{Variant: variant, Title: i18nui.TelemetryWentWrong.Text(ctx), Standing: true}, render.Text(tr.Err))
}

func traceStackSection(ctx context.Context, tr itel.Trace) render.HTML {
	if tr.Stack == "" {
		return ""
	}
	return ui.Section(ui.SectionConfig{Heading: i18nui.TelemetryStack.Text(ctx), Compact: true, Ctx: ctx},
		ui.CodeBlock(ui.CodeBlockConfig{Code: tr.Stack, Scroll: true, ShowCopy: true, HighlightLines: []ui.LineRange{{From: 1, To: 2}},
			Label: i18nui.TelemetryStackLabel.Text(ctx), Ctx: ctx}))
}

func (s *Screens) traceLogsSection(ctx context.Context, tr itel.Trace) render.HTML {
	from, to := tr.LogWindow()
	lines, err := s.tel.Reader().LogsForTrace(tr.TraceID, from, to)
	var logs render.HTML
	switch {
	case err != nil:
		slog.ErrorContext(ctx, "telemetry: read request logs", "err", err)
		logs = problem(ctx, i18nui.TelemetryLoadFailed)
	case len(lines) == 0:
		logs = ui.Muted(render.Text(i18nui.TelemetryRequestLogsEmpty.Text(ctx)))
	default:
		logs = s.logTable(ctx, lines, false, i18nui.TelemetryRequestLogsEmpty, i18n.Phrase{})
	}
	return ui.Section(ui.SectionConfig{Heading: i18nui.TelemetryRequestLogs.Text(ctx), Compact: true, Ctx: ctx}, logs)
}

func spanKind(sp itel.Span) string {
	for _, a := range sp.Attrs {
		switch {
		case strings.HasPrefix(a.Key, "db."):
			return "db"
		case strings.HasPrefix(a.Key, "messaging.") || strings.HasPrefix(a.Key, "gofastr.queue."):
			return "queue"
		case a.Key == "http.url" || a.Key == "url.full" || a.Key == "server.address":
			return "external"
		}
	}
	return "app"
}

type spanInterval struct {
	start time.Duration
	end   time.Duration
}

// childCoverage returns the merged elapsed time covered by direct children of
// parentID within [pStart, pEnd] so parallel children are never double-counted.
func childCoverage(spans []itel.Span, parentID string, pStart, pEnd time.Duration) time.Duration {
	if parentID == "" || pEnd <= pStart {
		return 0
	}
	var ivs []spanInterval
	for _, c := range spans {
		if c.ParentID != parentID || c.Dur <= 0 {
			continue
		}
		cs := max(c.Offset, pStart)
		ce := min(c.Offset+c.Dur, pEnd)
		if ce > cs {
			ivs = append(ivs, spanInterval{start: cs, end: ce})
		}
	}
	return mergedDuration(ivs)
}

func mergedDuration(ivs []spanInterval) time.Duration {
	if len(ivs) == 0 {
		return 0
	}
	sort.Slice(ivs, func(i, j int) bool {
		return (func(a, b spanInterval) int {
			if a.start != b.start {
				return cmp.Compare(a.start, b.start)
			}
			return cmp.Compare(a.end, b.end)
		})(ivs[i], ivs[j]) < 0
	})
	var total time.Duration
	cur := ivs[0]
	for _, iv := range ivs[1:] {
		if iv.start <= cur.end {
			cur.end = max(cur.end, iv.end)
			continue
		}
		total += cur.end - cur.start
		cur = iv
	}
	return total + (cur.end - cur.start)
}

func spanSelfDuration(spans []itel.Span, sp itel.Span) time.Duration {
	if sp.Dur <= 0 {
		return 0
	}
	cov := childCoverage(spans, sp.SpanID, sp.Offset, sp.Offset+sp.Dur)
	return max(sp.Dur-cov, 0)
}

func traceBreakdown(ctx context.Context, tr itel.Trace) render.HTML {
	if len(tr.Spans) <= 1 || tr.Dur <= 0 {
		return ""
	}
	var dbIvs, extIvs, qIvs []spanInterval
	for _, sp := range tr.Spans {
		if sp.ParentID == "" || sp.Dur <= 0 {
			continue
		}
		cs := max(sp.Offset, 0)
		ce := min(sp.Offset+sp.Dur, tr.Dur)
		if ce <= cs {
			continue
		}
		iv := spanInterval{start: cs, end: ce}
		switch spanKind(sp) {
		case "db":
			dbIvs = append(dbIvs, iv)
		case "external":
			extIvs = append(extIvs, iv)
		case "queue":
			qIvs = append(qIvs, iv)
		}
	}
	dbDur, extDur, qDur := mergedDuration(dbIvs), mergedDuration(extIvs), mergedDuration(qIvs)
	if dbDur == 0 && extDur == 0 && qDur == 0 {
		return ""
	}
	nonApp := mergedDuration(append(append(slices.Clone(dbIvs), extIvs...), qIvs...))
	appDur := max(tr.Dur-nonApp, 0)
	totalUS := tr.Dur.Microseconds()
	bar := func(label string, d time.Duration) render.HTML {
		pct := min(100, float64(d.Microseconds())*100/float64(totalUS))
		return ui.Progress(ui.ProgressConfig{
			Label:       label,
			ShowLabel:   true,
			Value:       pct,
			Max:         100,
			Description: ui.DurationText(ctx, d) + " (" + share(ctx, d.Microseconds(), totalUS) + ")",
		})
	}
	bars := []render.HTML{bar(i18nui.TelemetryKindApp.Text(ctx), appDur)}
	if dbDur > 0 {
		bars = append(bars, bar(i18nui.TelemetryKindDB.Text(ctx), dbDur))
	}
	if extDur > 0 {
		bars = append(bars, bar(i18nui.TelemetryKindExternal.Text(ctx), extDur))
	}
	if qDur > 0 {
		bars = append(bars, bar(i18nui.TelemetryKindQueue.Text(ctx), qDur))
	}
	return ui.Card(ui.CardConfig{Heading: i18nui.TelemetryBreakdown.Text(ctx), HeadingLevel: 2},
		ui.Grid(ui.GridConfig{Min: "11rem", Gap: ui.GapMD}, bars...))
}

func spanDBQuery(sp itel.Span) string {
	for _, a := range sp.Attrs {
		if a.Key == "db.query.text" || a.Key == "db.statement" {
			return a.Value
		}
	}
	return ""
}

func detectNPlusOne(ctx context.Context, tr itel.Trace) render.HTML {
	type hit struct {
		count int
		total time.Duration
	}
	queries := map[string]*hit{}
	var worstQ string
	var worst hit
	for _, sp := range tr.Spans {
		q := spanDBQuery(sp)
		if q == "" {
			continue
		}
		h := queries[q]
		if h == nil {
			h = &hit{}
			queries[q] = h
		}
		h.count++
		h.total += sp.Dur
		if h.count >= 5 && h.count > worst.count {
			worstQ, worst = q, *h
		}
	}
	if worst.count < 5 {
		return ""
	}
	if runes := []rune(worstQ); len(runes) > 96 {
		worstQ = string(runes[:95]) + "…"
	}
	return ui.Callout(ui.CalloutConfig{Variant: ui.StatusWarning}, render.Text(i18nui.TelemetryNPlusOne.Text(ctx, map[string]any{
		"query":    worstQ,
		"n":        i18n.Number(ctx, worst.count),
		"duration": ui.DurationText(ctx, worst.total),
	})))
}

// waterfallSteps draws itel.Steps as the waterfall's bars.
func waterfallSteps(tr itel.Trace, failedNote string) []ui.WaterfallStep {
	steps, _ := waterfallStepsInteractive(tr, failedNote, "", nil)
	return steps
}

func countRootSteps(sts []itel.Step) int {
	roots := 0
	for _, s := range sts {
		if s.Depth == 0 {
			roots++
		}
	}
	return roots
}

func buildWaterfallStep(tr itel.Trace, s itel.Step, singleRoot bool, failedNote, selectedID string, href func(string) string) (ui.WaterfallStep, bool) {
	step := ui.WaterfallStep{Label: s.Name, Detail: s.Detail, Start: s.Offset, Dur: s.Dur, Depth: s.Depth}
	if s.Depth == 0 && singleRoot && tr.Route != "" {
		step.Label = tr.Route
	}
	if step.Label == "" {
		step.Label = s.SpanID
	}
	if step.Label == "" {
		step.Label = "?"
	}
	step.Tone = waterfallToneForSpan(s.Span)
	if s.Error {
		step.Tone, step.Note = ui.WaterfallDanger, failedNote
	}
	if href != nil && s.SpanID != "" {
		step.Href = href(s.SpanID)
	}
	selected := selectedID != "" && s.SpanID == selectedID
	step.Selected = selected
	return step, selected
}

func waterfallToneForSpan(sp itel.Span) ui.WaterfallTone {
	switch spanKind(sp) {
	case "db":
		return ui.WaterfallInfo
	case "queue":
		return ui.WaterfallSuccess
	case "external":
		return ui.WaterfallWarning
	default:
		return ""
	}
}

func waterfallStepsInteractive(tr itel.Trace, failedNote, selectedID string, href func(spanID string) string) ([]ui.WaterfallStep, *itel.Step) {
	sts := itel.Steps(tr)
	singleRoot := countRootSteps(sts) == 1
	steps := make([]ui.WaterfallStep, 0, len(sts))
	var chosen *itel.Step
	for i := range sts {
		step, isSel := buildWaterfallStep(tr, sts[i], singleRoot, failedNote, selectedID, href)
		if isSel {
			cp := sts[i]
			chosen = &cp
		}
		steps = append(steps, step)
	}
	return steps, chosen
}

func spanInspectorCard(ctx context.Context, tr itel.Trace, sp itel.Step) render.HTML {
	selfDur := spanSelfDuration(tr.Spans, sp.Span)
	band := ui.MetricBand(ui.MetricBandConfig{
		Label: i18nui.TelemetrySpanInspector.Text(ctx),
		Items: []ui.MetricBandItem{
			{Label: i18nui.TelemetrySpanStart.Text(ctx), Value: ui.DurationText(ctx, sp.Offset)},
			{Label: i18nui.TelemetryColDuration.Text(ctx), Value: ui.DurationText(ctx, sp.Dur)},
			{Label: i18nui.TelemetrySpanSelf.Text(ctx), Value: ui.DurationText(ctx, selfDur)},
		},
	})
	var sqlBlock render.HTML
	attrMap := map[string]any{}
	for _, a := range sp.Attrs {
		attrMap[a.Key] = a.Value
		if (a.Key == "db.query.text" || a.Key == "db.statement") && sqlBlock == "" {
			sqlBlock = ui.CodeBlock(ui.CodeBlockConfig{Code: a.Value, ShowCopy: true, Label: a.Key, Ctx: ctx})
		}
	}
	var attrs render.HTML
	if len(attrMap) == 0 {
		attrs = ui.Muted(render.Text(i18nui.TelemetrySpanNoAttrs.Text(ctx)))
	} else {
		attrs = ui.JSONViewer(ui.JSONViewerConfig{Ctx: ctx, Value: attrMap, OpenDepth: 1, EllipsizeStrings: true})
	}
	heading := sp.Name
	if heading == "" {
		heading = sp.SpanID
	}
	return ui.Card(ui.CardConfig{
		Heading:      i18nui.TelemetrySpanInspector.Text(ctx) + ": " + heading,
		HeadingLevel: 3,
	}, ui.Stack(ui.StackConfig{Gap: ui.GapMD}, band, sqlBlock, attrs))
}

const issuesShown = 100

// Issues draws the failed requests of a time range grouped by what went
// wrong as an Option A triage inbox: ranked issues with affected-user counts
// and an inline detail panel for the selected issue.
func (s *Screens) Issues(ctx context.Context) render.HTML {
	header := ui.PageHeader(ui.PageHeaderConfig{Title: i18nui.TelemetryIssues.Text(ctx)})
	store := s.tel.Reader()
	if store == nil {
		return page(s.tabNav(ctx, tabIssues), header, problem(ctx, i18nui.TelemetryNotReady))
	}
	q := query(ctx)
	win, from := s.pickWindow(q)
	now := s.now()
	stateFilter, search := choice(q, "state"), strings.TrimSpace(param(q, "q"))
	allIssues, leftOut, err := store.Issues(from, time.Time{}, itel.MaxIssues)
	if err != nil {
		slog.ErrorContext(ctx, "telemetry: list issues", "err", err)
		return page(s.tabNav(ctx, tabIssues), header, problem(ctx, i18nui.TelemetryLoadFailed))
	}
	issues := filterIssues(allIssues, s.tel.Triage(), stateFilter, search, now)
	if len(issues) > issuesShown {
		for _, is := range issues[issuesShown:] {
			leftOut += is.Count
		}
		issues = issues[:issuesShown]
	}
	wkey := windowParam(win.key)
	filters := s.issuesFilterToolbar(ctx, stateFilter, search, win.key)
	var note render.HTML
	if leftOut > 0 {
		note = ui.Callout(ui.CalloutConfig{Variant: ui.StatusWarning, Standing: true}, render.Text(i18nui.TelemetryIssuesLeftOut.Text(ctx, map[string]any{"n": i18n.Number(ctx, leftOut)})))
	}
	selID := param(q, "sel")
	if len(issues) == 0 {
		if card := s.issueNotInViewCard(ctx, selID, findIssue(allIssues, selID), stateFilter, search, wkey, now); card != "" {
			return page(s.tabNav(ctx, tabIssues), header, s.firing(ctx), filters, note, card)
		}
		empty := ui.EmptyState(ui.EmptyStateConfig{
			Title: i18nui.TelemetryIssuesEmpty.Text(ctx), HeadingLevel: 2, Description: i18nui.TelemetryIssuesEmptySub.Text(ctx),
		})
		return page(s.tabNav(ctx, tabIssues), header, s.firing(ctx), filters, note, empty)
	}
	inbox := s.buildIssuesInbox(ctx, store, allIssues, issues, selID, stateFilter, search, wkey, from, now)
	return page(s.tabNav(ctx, tabIssues), header, s.firing(ctx), filters, note, inbox)
}

func matchesIssueState(st itel.IssueStatus, filter string) bool {
	switch filter {
	case "", "all":
		return true
	case "open":
		return st == itel.IssueOpen || st == itel.IssueRegressed
	case "resolved":
		return st == itel.IssueResolved
	case "muted":
		return st == itel.IssueMuted
	default:
		return true
	}
}

func filterIssues(issues []itel.Issue, triage *itel.TriageStore, stateFilter, search string, now time.Time) []itel.Issue {
	if stateFilter == "" && search == "" {
		return issues
	}
	lowSearch := strings.ToLower(search)
	out := make([]itel.Issue, 0, len(issues))
	for _, is := range issues {
		if stateFilter != "" && !matchesIssueState(triage.EffectiveStatus(is.ID, is.Last, now), stateFilter) {
			continue
		}
		if lowSearch != "" && !strings.Contains(strings.ToLower(is.Err), lowSearch) && !strings.Contains(strings.ToLower(is.Route), lowSearch) {
			continue
		}
		out = append(out, is)
	}
	return out
}

func (s *Screens) issuesFilterToolbar(ctx context.Context, stateFilter, search, winKey string) render.HTML {
	return ui.FilterToolbar(ui.FilterToolbarConfig{
		Action: s.IssuesPath(), ClientNavigation: true, Dropdown: true, Compact: true, Ctx: ctx,
		Label: i18nui.TelemetryFilters.Text(ctx),
		Search: &ui.FilterSearch{
			Name: "q", Value: search, Label: i18nui.TelemetrySearchIssues.Text(ctx), Placeholder: i18nui.TelemetrySearchIssuesHint.Text(ctx),
		},
		Facets: []ui.Facet{
			{
				Name: "state", Label: i18nui.TelemetryIssueStatus.Text(ctx), Value: stateFilter,
				Options: []ui.FacetOption{
					{Label: i18nui.TelemetryShowAll.Text(ctx), Value: ""},
					{Label: i18nui.TelemetryIssueOpen.Text(ctx), Value: "open"},
					{Label: i18nui.TelemetryIssueResolved.Text(ctx), Value: "resolved"},
					{Label: i18nui.TelemetryIssueMuted.Text(ctx), Value: "muted"},
				},
			},
			windowFacet(ctx, winKey),
		},
	})
}

func issueIDs(issues []itel.Issue) []string {
	ids := make([]string, len(issues))
	for i, is := range issues {
		ids[i] = is.ID
	}
	return ids
}

func findIssue(all []itel.Issue, id string) *itel.Issue {
	if id == "" {
		return nil
	}
	for i := range all {
		if all[i].ID == id {
			cp := all[i]
			return &cp
		}
	}
	return nil
}

func (s *Screens) issueNotInViewCard(ctx context.Context, selID string, found *itel.Issue, stateFilter, search, wkey string, now time.Time) render.HTML {
	if !isHexLen(selID, 16) {
		return ""
	}
	var last time.Time
	var httpStatus int
	title, eyebrow := i18nui.TelemetryIssueDetail.Text(ctx), ""
	if found != nil {
		last, httpStatus, eyebrow = found.Last, found.Status, found.Route
		title = found.Err
		if title == "" {
			title = i18nui.TelemetryIssueNoError.Text(ctx)
		}
	}
	st := s.tel.Triage().EffectiveStatus(selID, last, now)
	if found == nil && st == itel.IssueOpen {
		return ""
	}
	var actions render.HTML
	if s.TriageURL != "" && (st == itel.IssueResolved || st == itel.IssueMuted) {
		ret := link(s.IssuesPath(), "sel", selID, "state", stateFilter, "q", search, "window", wkey)
		actions = s.triageFormButton(ctx, selID, "reopen", ret, i18nui.TelemetryIssueReopen.Text(ctx), ui.ButtonSecondary)
	}
	return ui.RecordSummary(ui.RecordSummaryConfig{
		Tone: issueTone(st, httpStatus), Eyebrow: eyebrow, Title: title, HeadingLevel: 2,
		Description: i18nui.TelemetryIssueNotInView.Text(ctx),
		Status:      issueStatusBadge(ctx, st),
		Actions:     actions,
		Footer: ui.LinkButton(ui.LinkButtonConfig{
			Label:   i18nui.TelemetryViewAllIssues.Text(ctx),
			Href:    link(s.IssuesPath(), "sel", selID, "q", search, "window", wkey),
			Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall,
		}),
	})
}

func (s *Screens) buildIssuesInbox(ctx context.Context, store *itel.Store, allIssues, issues []itel.Issue, selID, stateFilter, search, wkey string, from, now time.Time) render.HTML {
	affected, err := store.IssuesAffected(from, now, issueIDs(issues), s.tel.Visitors())
	if err != nil {
		slog.WarnContext(ctx, "telemetry: read affected users for issues", "err", err)
	}
	selected := findIssue(issues, selID)
	activeID := ""
	if selected != nil {
		activeID = selected.ID
	} else if selID == "" {
		activeID = issues[0].ID
	}
	rowCards := make([]render.HTML, len(issues))
	for i, is := range issues {
		rowCards[i] = s.issueRowCard(ctx, is, affected[is.ID], is.ID == activeID, stateFilter, search, wkey, now)
	}
	var detail render.HTML
	switch {
	case selected != nil:
		detail = s.issueDetailCard(ctx, store, *selected, affected[selected.ID], now, stateFilter, search, wkey)
	case selID != "":
		detail = s.resolveUnlistedIssueDetail(ctx, store, allIssues, selID, stateFilter, search, wkey, from, now)
	default:
		detail = ui.ListDetailPlaceholder(s.issueDetailCard(ctx, store, issues[0], affected[issues[0].ID], now, stateFilter, search, wkey))
	}
	return ui.ListDetail(ui.ListDetailConfig{
		Ctx: ctx, List: ui.Stack(ui.StackConfig{Gap: ui.GapXS}, rowCards...),
		ListLabel: i18nui.TelemetryIssues.Text(ctx), Detail: detail,
		MobileSinglePane: true,
		BackHref:         link(s.IssuesPath(), "state", stateFilter, "q", search, "window", wkey),
		BackLabel:        i18nui.TelemetryIssues.Text(ctx),
	})
}

func (s *Screens) resolveUnlistedIssueDetail(ctx context.Context, store *itel.Store, allIssues []itel.Issue, selID, stateFilter, search, wkey string, from, now time.Time) render.HTML {
	found := findIssue(allIssues, selID)
	if found != nil && matchesIssueState(s.tel.Triage().EffectiveStatus(found.ID, found.Last, now), stateFilter) &&
		(search == "" || strings.Contains(strings.ToLower(found.Err), strings.ToLower(search)) || strings.Contains(strings.ToLower(found.Route), strings.ToLower(search))) {
		aff, err := store.IssueAffected(from, now, found.ID, s.tel.Visitors())
		if err != nil {
			slog.WarnContext(ctx, "telemetry: read affected users for issue", "err", err)
		}
		return s.issueDetailCard(ctx, store, *found, aff, now, stateFilter, search, wkey)
	}
	if card := s.issueNotInViewCard(ctx, selID, found, stateFilter, search, wkey, now); card != "" {
		return card
	}
	return ui.EmptyState(ui.EmptyStateConfig{
		Title: i18nui.TelemetryIssueDetail.Text(ctx), HeadingLevel: 2,
		Description: i18nui.TelemetryIssueNotInView.Text(ctx),
	})
}

func (s *Screens) issueRowCard(ctx context.Context, is itel.Issue, aff int64, active bool, stateFilter, search, wkey string, now time.Time) render.HTML {
	what := is.Err
	if what == "" {
		what = i18nui.TelemetryIssueNoError.Text(ctx)
	}
	badges := []render.HTML{statusBadge(ctx, is.Status, true, 0)}
	if st := s.tel.Triage().EffectiveStatus(is.ID, is.Last, now); st != itel.IssueOpen {
		badges = append(badges, issueStatusBadge(ctx, st))
	}
	if aff > 0 {
		badges = append(badges, ui.StatusBadge(ui.StatusBadgeConfig{
			Label: i18nui.TelemetryUsersAffected.Text(ctx, map[string]any{"n": i18n.Number(ctx, aff)}), Variant: ui.StatusDanger,
		}))
	}
	eyebrow := i18n.Number(ctx, is.Count) + "× · " + ui.Ago(ctx, now, is.Last)
	if is.Route != "" {
		eyebrow = is.Route + " · " + eyebrow
	}
	rowAttrs := html.Attrs{}
	if active {
		rowAttrs["aria-current"] = "page"
	}
	rowFooter := ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
		ui.Link(ui.LinkConfig{
			Href: link(s.RequestsPath(), "show", "failed", "issue", is.ID, "window", wkey), Text: i18nui.TelemetryIssueRequests.Text(ctx), Variant: ui.LinkMuted,
			ExtraAttrs: html.Attrs{"aria-label": i18nui.TelemetryIssueRequestsOf.Text(ctx, map[string]any{"count": i18n.Number(ctx, is.Count), "error": what})},
		}),
		ui.Link(ui.LinkConfig{
			Href: link(s.RequestsPath(), "show", "failed", "issue", is.ID, "window", wkey, "trace", is.LastTraceID) + atTop, Text: i18nui.TelemetryIssueLatest.Text(ctx), Variant: ui.LinkAction,
			ExtraAttrs: html.Attrs{"aria-label": i18nui.TelemetryIssueLatestOf.Text(ctx, map[string]any{"error": what})},
		}),
	)
	return ui.Card(ui.CardConfig{
		ID: "issue-" + is.ID, Variant: ui.CardRow, Heading: eyebrow,
		HeadingHref:  link(s.IssuesPath(), "sel", is.ID, "state", stateFilter, "q", search, "window", wkey) + atTop,
		HeadingLevel: 2, Description: what, Footer: rowFooter, ExtraAttrs: rowAttrs,
	}, ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS, Align: ui.AlignCenter, NoWrap: true}, badges...))
}

const maxTriageFormBytes = 4 << 10

// HandleTriage handles POST mutations (resolve, mute, reopen) for issue triage
// and redirects back to the issues list with a 303 See Other.
func (s *Screens) HandleTriage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		i18n.HTTPError(w, r, http.StatusMethodNotAllowed, i18n.StatusPhrase(http.StatusMethodNotAllowed))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxTriageFormBytes)
	if err := r.ParseForm(); err != nil {
		status := http.StatusBadRequest
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			status = http.StatusRequestEntityTooLarge
		}
		i18n.HTTPError(w, r, status, i18n.StatusPhrase(status))
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.FormValue("issue")))
	action := asciicase.Lower(strings.TrimSpace(r.FormValue("action")))
	if !isHexLen(id, 16) {
		i18n.HTTPError(w, r, http.StatusBadRequest, i18n.StatusPhrase(http.StatusBadRequest))
		return
	}
	if ok, err := s.applyTriageAction(id, action); !ok {
		i18n.HTTPError(w, r, http.StatusBadRequest, i18n.StatusPhrase(http.StatusBadRequest))
		return
	} else if err != nil {
		slog.ErrorContext(r.Context(), "telemetry: update issue triage", "err", err)
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	ret := textsafe.SanitizeControlBytes(strings.TrimSpace(r.FormValue("return")))
	if !strings.HasPrefix(ret, s.IssuesPath()) || strings.HasPrefix(ret, "//") {
		ret = s.IssuesPath()
	}
	http.Redirect(w, r, ret, http.StatusSeeOther)
}

func (s *Screens) applyTriageAction(id, action string) (bool, error) {
	triage := s.tel.Triage()
	switch action {
	case "resolve":
		return true, triage.Set(id, itel.IssueResolved, s.tel.Release(), 0, s.now())
	case "mute":
		return true, triage.Set(id, itel.IssueMuted, "", time.Hour, s.now())
	case "reopen":
		return true, triage.Set(id, itel.IssueOpen, "", 0, s.now())
	default:
		return false, nil
	}
}

func issueStatusBadge(ctx context.Context, st itel.IssueStatus) render.HTML {
	switch st {
	case itel.IssueRegressed:
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: i18nui.TelemetryIssueRegressed.Text(ctx), Variant: ui.StatusDanger})
	case itel.IssueResolved:
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: i18nui.TelemetryIssueResolved.Text(ctx), Variant: ui.StatusSuccess})
	case itel.IssueMuted:
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: i18nui.TelemetryIssueMuted.Text(ctx), Variant: ui.StatusNeutral})
	default:
		return ui.StatusBadge(ui.StatusBadgeConfig{Label: i18nui.TelemetryIssueOpen.Text(ctx), Variant: ui.StatusWarning})
	}
}

func (s *Screens) triageFormButton(ctx context.Context, issueID, action, returnURL, label string, variant ui.ButtonVariant) render.HTML {
	return ui.Form(ui.FormConfig{Ctx: ctx, Method: http.MethodPost, Action: s.TriageURL, NativeSubmit: true, HideSubmit: true},
		html.Input(html.InputConfig{Type: "hidden", Name: "issue", Value: issueID}),
		html.Input(html.InputConfig{Type: "hidden", Name: "action", Value: action}),
		html.Input(html.InputConfig{Type: "hidden", Name: "return", Value: returnURL}),
		ui.Button(ui.ButtonConfig{Ctx: ctx, Type: "submit", Label: label, Variant: variant, Size: ui.ButtonSizeSmall}),
	)
}

func issueTone(st itel.IssueStatus, httpStatus int) ui.RecordSummaryTone {
	switch {
	case st == itel.IssueResolved:
		return ui.RecordSummaryToneSuccess
	case st == itel.IssueMuted:
		return ui.RecordSummaryToneNeutral
	case httpStatus >= 500 || st == itel.IssueRegressed:
		return ui.RecordSummaryToneDanger
	default:
		return ui.RecordSummaryToneWarning
	}
}

func (s *Screens) issueTriageActions(ctx context.Context, is itel.Issue, st itel.IssueStatus, stateFilter, search, wkey string) render.HTML {
	if s.TriageURL == "" {
		return ""
	}
	ret := link(s.IssuesPath(), "sel", is.ID, "state", stateFilter, "q", search, "window", wkey)
	if st == itel.IssueOpen || st == itel.IssueRegressed {
		return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
			s.triageFormButton(ctx, is.ID, "resolve", ret, i18nui.TelemetryIssueResolve.Text(ctx), ui.ButtonPrimary),
			s.triageFormButton(ctx, is.ID, "mute", ret, i18nui.TelemetryIssueMute.Text(ctx), ui.ButtonSecondary))
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
		s.triageFormButton(ctx, is.ID, "reopen", ret, i18nui.TelemetryIssueReopen.Text(ctx), ui.ButtonSecondary))
}

func issueSampleTraceBlocks(ctx context.Context, store *itel.Store, is itel.Issue) []render.HTML {
	line, ok, err := store.TraceByID(is.LastTraceID)
	if err != nil || !ok {
		return nil
	}
	tr, err := itel.ParseTrace(line)
	if err != nil {
		return nil
	}
	var out []render.HTML
	if tr.Stack != "" {
		out = append(out, ui.CodeBlock(ui.CodeBlockConfig{
			Code: tr.Stack, Scroll: true, ShowCopy: true, HighlightLines: []ui.LineRange{{From: 1, To: 2}},
			Label: i18nui.TelemetryStackLabel.Text(ctx), Ctx: ctx,
		}))
	}
	if len(tr.Spans) > 0 {
		out = append(out, ui.Card(ui.CardConfig{
			Heading: i18nui.TelemetrySteps.Text(ctx), HeadingLevel: 3,
		}, ui.Waterfall(ui.WaterfallConfig{
			Label: i18nui.TelemetryStepsOf.Text(ctx, map[string]any{"route": is.Route}),
			Total: tr.Dur, Steps: waterfallSteps(tr, i18nui.TelemetryFailed.Text(ctx)), Ctx: ctx,
		})))
	}
	return out
}

func (s *Screens) issueDetailCard(ctx context.Context, store *itel.Store, is itel.Issue, aff int64, now time.Time, stateFilter, search, wkey string) render.HTML {
	what := is.Err
	if what == "" {
		what = i18nui.TelemetryIssueNoError.Text(ctx)
	}
	st := s.tel.Triage().EffectiveStatus(is.ID, is.Last, now)
	items := []ui.MetricBandItem{
		{Label: i18nui.TelemetryColCount.Text(ctx), Value: i18n.Number(ctx, is.Count)},
		{Label: i18nui.TelemetryColLastSeen.Text(ctx), Value: ui.Ago(ctx, now, is.Last)},
		{Label: i18nui.TelemetryColFirstSeen.Text(ctx), Value: ui.Ago(ctx, now, is.First)},
	}
	if aff > 0 {
		items = append([]ui.MetricBandItem{{Label: i18nui.TelemetryColUsers.Text(ctx), Value: i18n.Number(ctx, aff)}}, items...)
	}
	summary := ui.RecordSummary(ui.RecordSummaryConfig{
		Tone: issueTone(st, is.Status), Eyebrow: is.Route, Title: what, HeadingLevel: 2,
		Status:  ui.Cluster(ui.ClusterConfig{Gap: ui.GapXS, Align: ui.AlignCenter}, issueStatusBadge(ctx, st), statusBadge(ctx, is.Status, true, 0)),
		Actions: s.issueTriageActions(ctx, is, st, stateFilter, search, wkey),
		Metrics: ui.MetricBand(ui.MetricBandConfig{Label: i18nui.TelemetryIssueDetail.Text(ctx), Items: items}),
		Footer: ui.LinkButton(ui.LinkButtonConfig{
			Label: i18nui.TelemetryIssueLatest.Text(ctx), Href: link(s.RequestsPath(), "trace", is.LastTraceID) + atTop,
			Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall,
		}),
	})
	parts := append([]render.HTML{summary}, issueSampleTraceBlocks(ctx, store, is)...)
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, parts...)
}

type level struct {
	key   string
	label i18n.Phrase
	min   slog.Level
}

var levels = []level{
	{"", i18nui.TelemetryLevelAll, slog.LevelDebug - 100},
	{"info", i18nui.TelemetryLevelInfo, slog.LevelInfo},
	{"warn", i18nui.TelemetryLevelWarn, slog.LevelWarn},
	{"error", i18nui.TelemetryLevelError, slog.LevelError},
}

// Logs draws the log, newest first, narrowed by level, text and time.
func (s *Screens) Logs(ctx context.Context) render.HTML { return s.logs(ctx, false) }

// LogsRows draws the log's table and pager alone, for the same query:
// what the newest page re-fetches.
func (s *Screens) LogsRows(ctx context.Context) render.HTML { return s.logs(ctx, true) }

func pickLevel(q url.Values) level {
	want := choice(q, "level")
	for _, l := range levels {
		if l.key == want {
			return l
		}
	}
	return levels[0]
}

func (s *Screens) logs(ctx context.Context, rowsOnly bool) render.HTML {
	header := ui.PageHeader(ui.PageHeaderConfig{Title: i18nui.TelemetryLogs.Text(ctx)})
	store := s.tel.Reader()
	if store == nil {
		return page(s.tabNav(ctx, tabLogs), header, problem(ctx, i18nui.TelemetryNotReady))
	}
	q := query(ctx)
	text, lv := strings.TrimSpace(param(q, "q")), pickLevel(q)
	win, from := s.pickWindow(q)
	cur := readCursor(q)
	since, until := parseLogBounds(q)
	lo, hi, oldestFirst := applyLogBounds(cur, from, since, until)
	all := ""
	if param(q, "all") == "1" {
		all = "1"
	}
	lq := itel.LogQuery{Text: text, MinLevel: lv.min, From: lo, To: hi, OldestFirst: oldestFirst}
	if all == "" {
		lq.SkipPaths = s.tel.QuietPaths()
	}
	lines, stopped, err := store.LogsWithin(lq, logsPerPage+1, s.searchBudget)
	if err != nil {
		slog.ErrorContext(ctx, "telemetry: list logs", "err", err)
		return page(s.tabNav(ctx, tabLogs), header, problem(ctx, i18nui.TelemetryLoadFailed))
	}
	lines, hasNewer, hasOlder := trim(cur, lines, logsPerPage)
	return s.renderLogsPage(ctx, store, lq, lines, stopped, cur, win, lv, from, since, until, text, all, hasNewer, hasOlder, oldestFirst, rowsOnly)
}

func parseLogBounds(q url.Values) (since, until time.Time) {
	if t, err := time.Parse(time.RFC3339Nano, param(q, "since")); err == nil {
		since = t
	}
	if t, err := time.Parse(time.RFC3339Nano, param(q, "until")); err == nil {
		until = t
	}
	return since, until
}

func applyLogBounds(cur cursor, from, since, until time.Time) (lo, hi time.Time, oldestFirst bool) {
	if !since.IsZero() && (from.IsZero() || since.After(from)) {
		from = since
	}
	lo, hi, oldestFirst = cur.bounds(from)
	if !until.IsZero() && (hi.IsZero() || until.Before(hi)) {
		hi = until
	}
	return lo, hi, oldestFirst
}

func (s *Screens) renderLogsPage(ctx context.Context, store *itel.Store, lq itel.LogQuery, lines []itel.LogEntry, stopped time.Time, cur cursor, win window, lv level, from, since, until time.Time, text, all string, hasNewer, hasOlder, oldestFirst, rowsOnly bool) render.HTML {
	path, wkey := s.LogsPath(), windowParam(win.key)
	var hist render.HTML
	if !cur.set() && since.IsZero() && until.IsZero() && win.span > 0 && len(lines) > 0 {
		hist = s.logHistogram(ctx, store, lq, from, s.now())
	}
	var newest, oldest time.Time
	if len(lines) > 0 {
		newest, oldest = lines[0].Time, lines[len(lines)-1].Time
	}
	newerAt, olderAt := neighbours(len(lines), hasNewer, hasOlder, newest, oldest)
	var stoppedNote render.HTML
	if !stopped.IsZero() {
		if oldestFirst {
			newerAt = stopped
		} else {
			olderAt = stopped
		}
		stoppedNote = ui.Callout(ui.CalloutConfig{Variant: ui.StatusInfo}, render.Text(i18nui.TelemetrySearchStopped.Text(ctx, map[string]any{
			"time": i18n.DateTime(ctx, browserzone.In(ctx, stopped), i18n.DateMedium, i18n.TimeLong)})))
	}
	sinceP, untilP := cursorParam(since), cursorParam(until)
	nav := pagerNav(ctx, cur, len(lines), newerAt, olderAt, func(before, after string) string {
		return link(path, "level", lv.key, "q", text, "window", wkey, "all", all, "since", sinceP, "until", untilP, "before", before, "after", after) + atTop
	})
	table := s.logTableWithFooter(ctx, lines, true, i18nui.TelemetryLogsEmpty, i18nui.TelemetryLogsEmptySub,
		pagerSummary(ctx, cur, len(lines), newerAt, olderAt, newest, oldest), nav)
	var topPager render.HTML
	if cur.set() && len(lines) > 0 && nav != "" {
		topPager = ui.Cluster(ui.ClusterConfig{Justify: ui.JustifyEnd}, nav)
	}
	if rowsOnly {
		return page(hist, stoppedNote, topPager, table)
	}
	filters := s.logsFilterToolbar(ctx, path, lv.key, text, wkey, all, sinceP, untilP, win.key)
	live := s.keepsCurrent(cur, win, text != "" || !since.IsZero() || !until.IsZero())
	var src string
	if live {
		src = link(s.Live("logs"), "level", lv.key, "q", text, "window", wkey, "all", all)
	}
	header := ui.PageHeader(ui.PageHeaderConfig{Title: i18nui.TelemetryLogs.Text(ctx), Actions: s.liveBadge(ctx, live)})
	return page(s.tabNav(ctx, tabLogs), header, filters, s.rows(live, src, hist, stoppedNote, topPager, table))
}

func (s *Screens) logsFilterToolbar(ctx context.Context, path, levelKey, text, wkey, all, sinceP, untilP, winKey string) render.HTML {
	quietNote, quietLink, quietHref := i18nui.TelemetryQuietHidden, i18nui.TelemetryQuietShow, link(path, "level", levelKey, "q", text, "window", wkey, "all", "1", "since", sinceP, "until", untilP)
	if all != "" {
		quietNote, quietLink, quietHref = i18nui.TelemetryQuietShown, i18nui.TelemetryQuietHide, link(path, "level", levelKey, "q", text, "window", wkey, "since", sinceP, "until", untilP)
	}
	meta := []render.HTML{
		ui.Muted(render.Text(quietNote.Text(ctx))),
		ui.Link(ui.LinkConfig{Href: quietHref, Text: quietLink.Text(ctx)}),
	}
	if sinceP != "" || untilP != "" {
		meta = append(meta, ui.Link(ui.LinkConfig{
			Href:    link(path, "level", levelKey, "q", text, "window", wkey, "all", all),
			Text:    i18nui.TelemetryShowAll.Text(ctx),
			Variant: ui.LinkMuted,
		}))
	}
	levelOpts := make([]ui.FacetOption, len(levels))
	for i, l := range levels {
		levelOpts[i] = ui.FacetOption{Label: l.label.Text(ctx), Value: l.key}
	}
	hidden := slices.DeleteFunc([]ui.HiddenField{
		{Name: "all", Value: all},
		{Name: "since", Value: sinceP},
		{Name: "until", Value: untilP},
	}, func(h ui.HiddenField) bool { return h.Value == "" })
	toolbar := ui.FilterToolbar(ui.FilterToolbarConfig{
		Action: path, ClientNavigation: true, Dropdown: true, Compact: true, Ctx: ctx,
		Label: i18nui.TelemetryFilters.Text(ctx), ApplyLabel: i18nui.TelemetrySearch.Text(ctx),
		Search: &ui.FilterSearch{Name: "q", Value: text, Label: i18nui.TelemetrySearchLogs.Text(ctx), Placeholder: i18nui.TelemetrySearchHint.Text(ctx)},
		Facets: []ui.Facet{
			{Name: "level", Label: i18nui.TelemetryLevel.Text(ctx), Options: levelOpts, Value: levelKey},
			windowFacet(ctx, winKey),
		},
		Hidden: hidden,
	})
	return ui.Stack(ui.StackConfig{Gap: ui.GapXS}, toolbar,
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter}, meta...))
}

func (s *Screens) logHistogram(ctx context.Context, store *itel.Store, lq itel.LogQuery, from, to time.Time) render.HTML {
	buckets, err := store.LogHistogram(lq, from, to, 24, time.Second)
	if err != nil || len(buckets) == 0 {
		return ""
	}
	total := 0
	bars := make([]ui.BarChartBar, len(buckets))
	for i, b := range buckets {
		total += b.Total
		color := "primary"
		if b.Errors > 0 && b.Errors*5 >= b.Total {
			color = "danger"
		} else if (b.Errors > 0 && b.Errors*20 >= b.Total) || (b.Warns > 0 && b.Warns*5 >= b.Total) {
			color = "warning"
		}
		bars[i] = ui.BarChartBar{Label: barTime(ctx, b.Time, to), Value: float64(b.Total), Color: color}
	}
	if total == 0 {
		return ""
	}
	return ui.Card(ui.CardConfig{ID: "telemetry-log-volume", Heading: i18nui.TelemetryLogVolume.Text(ctx), HeadingLevel: 2},
		ui.BarChart(ui.BarChartConfig{
			Ctx: ctx, Bars: bars, Width: 920, Height: 96, ShowAxis: true, HideValues: true, LabelledBy: "telemetry-log-volume-title",
		}))
}

func (s *Screens) logTable(ctx context.Context, lines []itel.LogEntry, linkRequests bool, empty, emptySub i18n.Phrase) render.HTML {
	return s.logTableWithFooter(ctx, lines, linkRequests, empty, emptySub, "", "")
}

func (s *Screens) logTableWithFooter(ctx context.Context, lines []itel.LogEntry, linkRequests bool, empty, emptySub i18n.Phrase, summary string, footerTools render.HTML) render.HTML {
	now := s.now()
	cols := []ui.Column{
		{Key: "time", Header: i18nui.TelemetryColTime.Text(ctx), Phone: ui.PhoneDetail},
		{Key: "level", Header: i18nui.TelemetryColLevel.Text(ctx), Phone: ui.PhoneMeta},
		{Key: "msg", Header: i18nui.TelemetryColMessage.Text(ctx), Phone: ui.PhoneTitle, Wrap: true},
		{Key: "details", Header: i18nui.TelemetryColDetails.Text(ctx), Wrap: true, Phone: ui.PhoneSubtitle},
	}
	if linkRequests {
		cols = append(cols, ui.Column{Key: "request", Header: i18nui.TelemetryColRequest.Text(ctx), Align: "end", Fit: true, Phone: ui.PhoneEnd})
	}
	rows := make([]ui.Row, len(lines))
	for i, e := range lines {
		f := readLine(e.Line)
		details := ui.EmptyValue()
		if f.details != "" {
			if len(f.raw) > 0 {
				details = ui.Stack(ui.StackConfig{Gap: ui.GapXS},
					ui.InlineCode(f.details),
					ui.Collapsible(ui.CollapsibleConfig{
						Summary: i18nui.TelemetryLogInspect.Text(ctx),
					}, ui.JSONViewer(ui.JSONViewerConfig{Ctx: ctx, Value: f.raw, OpenDepth: 0, EllipsizeStrings: true})))
			} else {
				details = ui.InlineCode(f.details)
			}
		}
		cells := map[string]render.HTML{
			"time":    timeCell(ctx, now, e.Time),
			"level":   levelBadge(e.Level),
			"msg":     render.Text(f.msg),
			"details": details,
		}
		if linkRequests {
			var acts []render.HTML
			if f.traceID != "" {
				acts = append(acts, ui.Link(ui.LinkConfig{Href: link(s.RequestsPath(), "trace", f.traceID) + atTop, Text: i18nui.TelemetryOpenTrace.Text(ctx), Variant: ui.LinkAction,
					ExtraAttrs: html.Attrs{"aria-label": i18nui.TelemetryOpenLoggedBy.Text(ctx, map[string]any{
						"message": f.msg, "time": i18n.DateTime(ctx, browserzone.In(ctx, e.Time), i18n.DateMedium, i18n.TimeLong)})}}))
			}
			acts = append(acts, ui.Link(ui.LinkConfig{
				Href:    link(s.LogsPath(), "since", stampParam(e.Time.Add(-30*time.Second)), "until", stampParam(e.Time.Add(30*time.Second)), "window", "all") + atTop,
				Text:    i18nui.TelemetryLogContext.Text(ctx),
				Variant: ui.LinkMuted,
			}))
			cells["request"] = ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter, Justify: ui.JustifyEnd, NoWrap: true}, acts...)
		}
		rows[i] = ui.Row{ID: "l" + strconv.Itoa(i), Cells: cells}
	}
	es := ui.EmptyStateConfig{Title: empty.Text(ctx), HeadingLevel: 3}
	if linkRequests {
		es.HeadingLevel = 2
	}
	if emptySub != (i18n.Phrase{}) {
		es.Description = emptySub.Text(ctx)
	}
	return ui.DataTableRows(ui.DataTableConfig{
		Ctx:     ctx,
		Caption: i18nui.TelemetryLogsCaption.Text(ctx), CaptionHidden: true,
		Responsive: ui.ResponsiveRows, Empty: es,
		Summary:     summary,
		FooterTools: footerTools,
	}, cols, rows)
}

func levelBadge(l slog.Level) render.HTML {
	variant := ui.StatusNeutral
	switch {
	case l >= slog.LevelError:
		variant = ui.StatusDanger
	case l >= slog.LevelWarn:
		variant = ui.StatusWarning
	case l >= slog.LevelInfo:
		variant = ui.StatusInfo
	}
	return ui.StatusBadge(ui.StatusBadgeConfig{Label: l.String(), Variant: variant})
}

type lineFields struct {
	msg, traceID, details string
	raw                   map[string]any
}

const maxDetails = 400

var firstDetails = []string{"err", "error", "panic", "status", "dur_ms", "method", "path", "route"}

func readLine(line []byte) lineFields {
	var m map[string]any
	if err := jsonexact.Unmarshal(line, &m); err != nil {
		return lineFields{msg: string(line[:min(len(line), maxDetails)])}
	}
	f := lineFields{}
	f.msg, _ = m["msg"].(string)
	f.traceID, _ = m["trace_id"].(string)
	if len(f.traceID) != 32 {
		f.traceID = ""
	}
	skip := map[string]bool{"time": true, "level": true, "msg": true, "trace_id": true, "span_id": true}
	f.msg = formatAccessMsg(f.msg, m, skip)
	keys := orderedDetailKeys(m, skip)
	f.details, f.raw = formatDetailPairs(m, keys)
	return f
}

func formatAccessMsg(msg string, m map[string]any, skip map[string]bool) string {
	if msg != "http.access" {
		return msg
	}
	method, _ := m["method"].(string)
	path, _ := m["path"].(string)
	if method == "" || path == "" {
		return msg
	}
	skip["method"], skip["path"] = true, true
	out := method + " " + path
	if status := scalar(m["status"]); status != "" {
		out += " → " + status
		skip["status"] = true
	}
	return out
}

func orderedDetailKeys(m map[string]any, skip map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for _, k := range firstDetails {
		if _, ok := m[k]; ok && !skip[k] {
			keys = append(keys, k)
			skip[k] = true
		}
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !skip[k] {
			keys = append(keys, k)
		}
	}
	return keys
}

func formatDetailPairs(m map[string]any, keys []string) (string, map[string]any) {
	extra := make(map[string]any, len(keys))
	var sb strings.Builder
	for _, k := range keys {
		val := scalar(m[k])
		if val == "" {
			continue
		}
		extra[k] = m[k]
		if sb.Len() > maxDetails {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteByte(' ')
		}
		sb.WriteString(k)
		sb.WriteByte('=')
		sb.WriteString(val)
	}
	details := sb.String()
	if len(details) > maxDetails {
		details = strings.ToValidUTF8(details[:maxDetails], "") + "…"
	}
	if len(extra) == 0 {
		return details, nil
	}
	return details, extra
}

func scalar(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case map[string]any, []any:
		b, err := json.Marshal(v)
		if err != nil {
			return "?"
		}
		return string(b)
	default:
		return fmt.Sprint(v)
	}
}
