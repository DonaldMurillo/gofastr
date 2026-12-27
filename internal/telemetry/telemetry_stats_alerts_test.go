package telemetry

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func bucketEdges(d time.Duration) (lo, hi time.Duration) {
	edges := []time.Duration{0, time.Millisecond, 2 * time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond,
		20 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond,
		500 * time.Millisecond, time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second}
	for i := 1; i < len(edges); i++ {
		if d <= edges[i] {
			return edges[i-1], edges[i]
		}
	}
	return 10 * time.Second, 10 * time.Second
}

type obs struct {
	at           time.Time
	route        string
	dur          time.Duration
	failed, slow bool
}

func refCount(t *testing.T, got StatsCount, in []obs, what string) {
	t.Helper()
	var n, failed, slow int64
	var sum time.Duration
	durs := make([]time.Duration, 0, len(in))
	for _, o := range in {
		n++
		if o.failed {
			failed++
		}
		if o.slow {
			slow++
		}
		sum += o.dur
		durs = append(durs, o.dur)
	}
	assert(t, got.N == n && got.Failed == failed && got.Slow == slow, "%s: n=%d failed=%d slow=%d want %d %d %d", what, got.N, got.Failed, got.Slow, n, failed, slow)
	if n == 0 {
		assert(t, got.P50 == 0 && got.P95 == 0 && got.Mean == 0, "%s: non-zero empty %+v", what, got)
		return
	}
	d := got.Mean - sum/time.Duration(n)
	assert(t, d >= -time.Microsecond && d <= time.Microsecond, "%s: mean %v want %v", what, got.Mean, sum/time.Duration(n))
	slices.Sort(durs)
	for _, p := range []struct {
		pct int64
		got time.Duration
	}{{50, got.P50}, {95, got.P95}} {
		lo, hi := bucketEdges(durs[(n*p.pct+99)/100-1])
		assert(t, p.got >= lo && p.got <= hi, "%s: p%d=%v outside [%v, %v]", what, p.pct, p.got, lo, hi)
	}
}

func filterObs(in []obs, keep func(obs) bool) []obs {
	var out []obs
	for _, o := range in {
		if keep(o) {
			out = append(out, o)
		}
	}
	return out
}

func verifyStatsAgainstHandCount(t *testing.T, dir string, all []obs, routes []string) {
	t.Helper()
	s, from, to, step := mustOpen(t, dir), day0.Add(30*time.Minute), day0.Add(150*time.Minute), 15*time.Minute
	got := must(s.Stats(StatsQuery{From: from, To: to, Step: step}))(t)
	window := filterObs(all, func(o obs) bool { return !o.at.Before(from) && o.at.Before(to) })
	refCount(t, got.Total, window, "window")
	assert(t, len(got.Points) == 8 && len(got.Routes) == len(routes), "points=%d routes=%d", len(got.Points), len(got.Routes))
	for i, p := range got.Points {
		start := from.Add(time.Duration(i) * step)
		assert(t, p.Time.Equal(start), "point %d at %v want %v", i, p.Time, start)
		refCount(t, p.StatsCount, filterObs(window, func(o obs) bool { return !o.at.Before(start) && o.at.Before(start.Add(step)) }), fmt.Sprintf("point %d", i))
	}
	for i, rs := range got.Routes {
		assert(t, i == 0 || rs.N <= got.Routes[i-1].N, "routes not busiest first")
		refCount(t, rs.StatsCount, filterObs(window, func(o obs) bool { return o.route == rs.Route }), rs.Route)
	}
	one := must(s.Stats(StatsQuery{From: from, To: to, Step: step, Route: "POST /checkout"}))(t)
	assert(t, len(one.Routes) == 1 && one.Routes[0].Route == "POST /checkout", "one route: %+v", one.Routes)
	refCount(t, one.Total, filterObs(window, func(o obs) bool { return o.route == "POST /checkout" }), "one route")
}

func TestStatsMatchCountingByHand(t *testing.T) {
	dir, rng, r := t.TempDir(), rand.New(rand.NewPCG(7, 11)), NewRollup()
	routes := []string{"GET /orders/{id}", "POST /checkout", `GET /quote"d\path`, "GET /"}
	var all []obs
	var file []byte
	for minute := range 180 {
		for range rng.IntN(40) {
			dur := time.Duration(rng.ExpFloat64() * float64(40*time.Millisecond))
			if rng.IntN(50) == 0 {
				dur = 12 * time.Second
			}
			o := obs{at: day0.Add(time.Duration(minute)*time.Minute + time.Duration(rng.IntN(60))*time.Second),
				route: routes[rng.IntN(len(routes))], dur: dur, failed: rng.IntN(20) == 0, slow: dur >= 500*time.Millisecond}
			all = append(all, o)
			r.Observe(o.at, o.route, o.dur, o.failed, o.slow)
		}
		file = append(file, r.Take(day0.Add(time.Duration(minute)*time.Minute+15*time.Second), false)...)
	}
	mustWriteFile(t, filepath.Join(dir, FileName(KindStats, day0)), append(file, r.Take(day0.Add(180*time.Minute), true)...))
	t.Run("plain", func(t *testing.T) { verifyStatsAgainstHandCount(t, dir, all, routes) })
	mustSeal(t, dir, KindStats, day0)
	_, err := os.Stat(filepath.Join(dir, FileName(KindStats, day0)))
	assert(t, os.IsNotExist(err), "plain stats remained after seal: %v", err)
	t.Run("sealed", func(t *testing.T) { verifyStatsAgainstHandCount(t, dir, all, routes) })
}

func TestTakeLeavesTheMinuteInProgress(t *testing.T) {
	r := NewRollup()
	r.Observe(day0.Add(5*time.Minute+10*time.Second), "GET /a", time.Millisecond, false, false)
	r.Observe(day0.Add(6*time.Minute+1*time.Second), "GET /a", time.Millisecond, false, false)
	lines := string(r.Take(day0.Add(6*time.Minute+2*time.Second), false))
	assert(t, strings.Count(lines, "\n") == 1 && strings.Contains(lines, `"time":"2026-11-10T00:05:00Z"`), "flush = %q", lines)
	assert(t, len(r.Take(day0.Add(6*time.Minute+30*time.Second), false)) == 0, "in-progress minute written")
	rest := string(r.Take(day0.Add(6*time.Minute+40*time.Second), true))
	assert(t, strings.Count(rest, "\n") == 1 && strings.Contains(rest, `"time":"2026-11-10T00:06:00Z"`), "stopping = %q", rest)
	assert(t, len(r.Take(day0.Add(time.Hour), true)) == 0, "taken minute written twice")
}

func TestTakeKeepsALineInsideItsDay(t *testing.T) {
	r := NewRollup()
	r.Observe(day0.Add(-10*time.Second), "GET /a", time.Millisecond, false, false)
	assert(t, strings.Contains(string(r.Take(day0.Add(5*time.Second), false)), `"time":"2026-11-10T00:00:00Z"`), "wrong day stamp")
}

func TestRollupBoundsRoutesInAMinute(t *testing.T) {
	r := NewRollup()
	const extra = 37
	for i := range maxStatRoutes + extra {
		r.Observe(day0, fmt.Sprintf("GET /r%04d", i), time.Millisecond, false, false)
	}
	r.Observe(day0, "GET /r0000", time.Millisecond, false, false)
	lines := string(r.Take(day0.Add(time.Hour), false))
	assert(t, strings.Count(lines, "\n") == maxStatRoutes+1 && strings.Contains(lines, fmt.Sprintf(`"route":"(other)","n":%d,`, extra)) &&
		strings.Contains(lines, `"route":"GET /r0000","n":2,`), "bounded lines wrong")
	r.Observe(day0.Add(time.Minute), "GET /fresh", time.Millisecond, false, false)
	assert(t, strings.Contains(string(r.Take(day0.Add(time.Hour), false)), `"route":"GET /fresh"`), "next minute missing")
}

func TestCollectorCountsWhatItDoesNotKeep(t *testing.T) {
	c, r := mustCollector(t, Config{KeepNoOrdinary: true, SlowThreshold: 100 * time.Millisecond}, nil), NewRollup()
	c.WatchStats(r)
	end := func(id string, e SpanEnd) {
		e.TraceID, e.Root, e.Start, e.Span.SpanID = fmt.Sprintf("%032s", id), true, day0, "01"
		c.SpanEnded(e)
	}
	end("1", SpanEnd{Route: "GET /a", Span: Span{Dur: 5 * time.Millisecond}})
	end("2", SpanEnd{Route: "GET /a", Span: Span{Dur: 300 * time.Millisecond}})
	end("3", SpanEnd{Route: "GET /a", Error: true, Span: Span{Dur: 5 * time.Millisecond}})
	end("4", SpanEnd{Route: "GET /core-ui/x.js", Quiet: true, Span: Span{Dur: 5 * time.Millisecond}})
	end("5", SpanEnd{Route: "SELECT", Stray: true, Span: Span{Dur: 900 * time.Millisecond}})
	assert(t, c.Stats().SampledOut == 2, "SampledOut=%d want 2", c.Stats().SampledOut)
	lines := string(r.Take(day0.Add(time.Hour), true))
	want := `"route":"GET /a","n":3,"failed":1,"slow":1,"sum_us":310000,"h":[0,0,2,0,0,0,0,0,1]}` + "\n"
	assert(t, strings.HasSuffix(lines, want) && strings.Count(lines, "\n") == 1, "counted %q", lines)
}

func TestStatsPassOverLinesTheyCannotRead(t *testing.T) {
	dir, at := t.TempDir(), day0.Add(time.Minute).Format(time.RFC3339)
	writeKindDay(t, dir, KindStats, day0, [][]byte{
		[]byte(`{"time":"` + at + `","route":"GET /ok","n":4,"failed":1,"slow":0,"sum_us":4000,"h":[4]}`),
		[]byte(`{"time":"` + at + `","route":"GET /neg","n":-3,"failed":0,"slow":0,"sum_us":1,"h":[1]}`),
		[]byte(`{"time":"` + at + `","n":9}`),
		[]byte(`{"time":"` + at + `","route":"GET /nocount"}`),
		[]byte(`{"time":"` + at + `","route":"GET /badh","n":1,"failed":0,"slow":0,"sum_us":1,"h":[x`),
		[]byte(`not json at all`),
		[]byte(`{"time":"` + at + `","route":"GET /long","n":2,"failed":0,"slow":0,"sum_us":2,"h":[0,0,0,0,0,0,0,0,0,0,0,0,0,2,7,7,7]}`),
	})
	got := must(mustOpen(t, dir).Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour}))(t)
	var gotNames []string
	for _, r := range got.Routes {
		gotNames = append(gotNames, fmt.Sprintf("%s=%d", r.Route, r.N))
		assert(t, r.Route != "GET /long" || r.P95 == 10*time.Second, "GET /long p95=%v", r.P95)
	}
	slices.Sort(gotNames)
	assert(t, strings.Join(gotNames, " ") == "GET /badh=1 GET /long=2 GET /ok=4" && got.Total.N == 7 && got.Total.Failed == 1, "routes=%v total=%+v", gotNames, got.Total)
}

func TestStatsRefuseAWindowTheyCannotAnswer(t *testing.T) {
	s := mustOpen(t, t.TempDir())
	for name, q := range map[string]StatsQuery{
		"no from": {To: day0, Step: time.Minute}, "no to": {From: day0, Step: time.Minute},
		"to before from": {From: day0, To: day0.Add(-time.Minute), Step: time.Minute},
		"empty":          {From: day0, To: day0, Step: time.Minute}, "no step": {From: day0, To: day0.Add(time.Hour)},
		"step of seconds": {From: day0, To: day0.Add(time.Hour), Step: 90 * time.Second},
		"too many steps":  {From: day0, To: day0.Add((maxStatsPoints + 1) * time.Minute), Step: time.Minute},
	} {
		_, err := s.Stats(q)
		expect(t, err != nil, "%s: accepted", name)
	}
	assert(t, len(must(s.Stats(StatsQuery{From: day0, To: day0.Add(maxStatsPoints * time.Minute), Step: time.Minute}))(t).Points) == maxStatsPoints, "max points")
	got := must(s.Stats(StatsQuery{From: day0.Add(7 * time.Minute), To: day0.Add(22 * time.Minute), Step: 5 * time.Minute}))(t)
	assert(t, len(got.Points) == 4 && got.Points[0].Time.Equal(day0.Add(5*time.Minute)), "unaligned: %v", got.Points)
}

func TestWriterFlushesStatsIntoTheDayFile(t *testing.T) {
	dir, now := t.TempDir(), day0.Add(10*time.Minute)
	w, r := mustWriter(t, Config{Dir: dir, Retention: 48 * time.Hour}, func() time.Time { return now }, false), NewRollup()
	r.Observe(day0.Add(9*time.Minute), "GET /a", time.Millisecond, false, false)
	r.Observe(day0.Add(10*time.Minute), "GET /a", time.Millisecond, true, false)
	noErr(t, w.FlushStats(r, false))
	s, q := mustOpen(t, dir), StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour}
	assert(t, must(s.Stats(q))(t).Total.N == 1, "after minute-10 flush")
	noErr(t, w.FlushStats(r, true))
	tot := must(s.Stats(q))(t).Total
	assert(t, tot.N == 2 && tot.Failed == 1, "after stopping: %+v", tot)
	now = day0.Add(72 * time.Hour)
	noErr(t, w.prune())
	_, err := os.Stat(filepath.Join(dir, FileName(KindStats, day0)))
	assert(t, os.IsNotExist(err), "stats file outlived day: %v", err)
}

func TestQuantileIsTheRequestAtThatPlace(t *testing.T) {
	var h [statBuckets]int64
	assert(t, quantile(&h, 95) == 0, "empty quantile")
	h[0], h[3], h[8] = 1, 1, 1
	assert(t, quantile(&h, 50) == 7500*time.Microsecond && quantile(&h, 95) == 350*time.Millisecond, "3-request quantiles")
	h = [statBuckets]int64{6: 100}
	assert(t, quantile(&h, 50) == 74750*time.Microsecond && StatsCeiling == statBounds[len(statBounds)-1], "mid-bucket/ceiling")
	h = [statBuckets]int64{statBuckets - 1: 5}
	assert(t, quantile(&h, 50) == 10*time.Second, "past last edge")
}

func BenchmarkRollupObserve(b *testing.B) {
	r, routes := NewRollup(), []string{"GET /orders/{id}", "POST /checkout", "GET /", "GET /search"}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		r.Observe(day0.Add(time.Duration(i%60)*time.Second), routes[i%len(routes)], time.Duration(i%900)*time.Millisecond, i%50 == 0, false)
	}
}

func TestJobsAreCountedApartFromRequests(t *testing.T) {
	dir, r, at, sneaky := t.TempDir(), NewRollup(), day0.Add(time.Minute), `GET /x","job":true,"n":999`
	for i := range 10 {
		r.Observe(at, "GET /orders/{id}", 5*time.Millisecond, i == 0, false)
	}
	r.Observe(at, sneaky, time.Millisecond, false, false)
	for i := range 6 {
		r.ObserveJob(at, "process welcome-email", 40*time.Millisecond, i < 2)
	}
	r.ObserveJob(at, "cron nightly", 3*time.Second, false)
	r.ObserveJob(at, "GET /orders/{id}", time.Millisecond, true)
	lines := string(r.Take(day0.Add(time.Hour), false))
	assert(t, strings.Count(lines, "\n") == 5 && strings.Count(lines, `","job":true,"n":`) == 3 &&
		strings.Contains(lines, `"route":"cron nightly","job":true,"n":1,"failed":0,"slow":0,`), "lines:\n%s", lines)
	mustWriteFile(t, filepath.Join(dir, FileName(KindStats, day0)), []byte(lines))
	verifyJobsQueryAndCollector(t, dir, sneaky)
}

func verifyJobsQueryAndCollector(t *testing.T, dir, sneaky string) {
	t.Helper()
	s := mustOpen(t, dir)
	got := must(s.Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour}))(t)
	assert(t, got.Total.N == 11 && got.Total.Failed == 1 && got.Points[0].N == 11 && len(got.Routes) == 2 &&
		got.Routes[0].Route == "GET /orders/{id}" && got.Routes[0].N == 10 && got.Routes[1].Route == sneaky && got.Routes[1].N == 1, "requests=%+v routes=%+v", got.Total, got.Routes)
	assert(t, got.JobsTotal.N == 8 && got.JobsTotal.Failed == 3 && got.JobsTotal.Slow == 0 && len(got.Jobs) == 3 &&
		got.Jobs[0].Route == "process welcome-email" && got.Jobs[0].N == 6 && got.Jobs[0].Failed == 2, "jobs=%+v", got.Jobs)
	one := must(s.Stats(StatsQuery{From: day0, To: day0.Add(time.Hour), Step: time.Hour, Route: "GET /orders/{id}"}))(t)
	assert(t, one.Total.N == 10 && one.JobsTotal.N == 1 && len(one.Routes) == 1 && len(one.Jobs) == 1, "one=%+v", one)
	c, r := mustCollector(t, Config{KeepNoOrdinary: true, SlowThreshold: 100 * time.Millisecond}, nil), NewRollup()
	c.WatchStats(r)
	c.SpanEnded(SpanEnd{TraceID: fmt.Sprintf("%032x", 1), Root: true, Start: day0, Route: "GET /a", Span: Span{SpanID: "01", Dur: 300 * time.Millisecond}})
	c.SpanEnded(SpanEnd{TraceID: fmt.Sprintf("%032x", 2), Root: true, Start: day0, Route: "cron nightly", Job: true, Span: Span{SpanID: "01", Dur: 300 * time.Millisecond}})
	lines := string(r.Take(day0.Add(time.Hour), true))
	assert(t, strings.Contains(lines, `"route":"GET /a","n":1,"failed":0,"slow":1,`) && strings.Contains(lines, `"route":"cron nightly","job":true,"n":1,"failed":0,"slow":0,`), "collector:\n%s", lines)
}

func seedBenchStatsDay(b *testing.B, dir string, day time.Time, routes int, seal bool) {
	b.Helper()
	r := NewRollup()
	var file []byte
	for m := range 24 * 60 {
		at := day.Add(time.Duration(m) * time.Minute)
		for rt := range routes {
			for k := range 1 + (m+rt)%3 {
				r.Observe(at, fmt.Sprintf("GET /api/resource%02d/{id}", rt), time.Duration(5+k*40+rt)*time.Millisecond, k == 2 && rt == 0, false)
			}
		}
		file = append(file, r.Take(at.Add(time.Minute), true)...)
	}
	mustWriteFile(b, filepath.Join(dir, FileName(KindStats, day)), file)
	if seal {
		mustSeal(b, dir, KindStats, day)
	}
}

func dirBytes(dir string) int64 {
	var size int64
	for _, e := range mustOrNilDir(dir) {
		if info, err := e.Info(); err == nil {
			size += info.Size()
		}
	}
	return size
}

func mustOrNilDir(dir string) []os.DirEntry {
	entries, _ := os.ReadDir(dir)
	return entries
}

func BenchmarkStatsSevenDays(b *testing.B) {
	dir := b.TempDir()
	const days, routes = 7, 30
	for d := range days {
		seedBenchStatsDay(b, dir, day0.Add(time.Duration(d)*24*time.Hour), routes, d < days-1)
	}
	s := mustOpen(b, dir)
	q := StatsQuery{From: day0, To: day0.Add(days * 24 * time.Hour), Step: 2 * time.Hour}
	b.ReportMetric(float64(dirBytes(dir))/1e6, "MB-on-disk")
	for b.Loop() {
		assert(b, len(must(s.Stats(q))(b).Routes) == routes, "routes count")
	}
}

func mustAlerts(t *testing.T, rules ...AlertRule) *Alerts {
	t.Helper()
	return must(NewAlerts(rules))(t)
}

func TestAlertFiresOnceAndResolvesWhenTheFailuresAgeOut(t *testing.T) {
	a, at := mustAlerts(t, AlertRule{Name: "failures", Kind: AlertFailed, AtLeast: 10, Within: 5 * time.Minute}), day0
	fail := func(n int) {
		for range n {
			a.Observe(at, "GET /x", true, false)
		}
	}
	fail(9)
	assert(t, len(a.Check(at)) == 0 && len(a.Firing()) == 0, "9 failures fired")
	at = at.Add(2 * time.Minute)
	fail(1)
	ev := a.Check(at)
	assert(t, len(ev) == 1 && ev[0].Firing && ev[0].Count == 10 && ev[0].Rule.Name == "failures" && ev[0].Since.Equal(at), "tenth: %+v", ev)
	fired := at
	at = at.Add(time.Minute)
	fail(3)
	assert(t, len(a.Check(at)) == 0, "spoke again")
	f := a.Firing()
	assert(t, len(f) == 1 && f[0].Count == 13 && f[0].Since.Equal(fired), "Firing: %+v", f)
	at = day0.Add(5*time.Minute + alertBucket)
	ev = a.Check(at)
	assert(t, len(ev) == 1 && !ev[0].Firing && ev[0].Count == 4 && ev[0].Since.Equal(fired) && len(a.Firing()) == 0, "age-out: %+v", ev)
	at = at.Add(3 * time.Hour)
	fail(10)
	ev = a.Check(at)
	assert(t, len(ev) == 1 && ev[0].Firing && ev[0].Count == 10, "burst: %+v", ev)
}

func TestAlertDoesNotFlapNearItsThreshold(t *testing.T) {
	a, at := mustAlerts(t, AlertRule{Name: "f", Kind: AlertFailed, AtLeast: 10, Within: time.Minute}), day0
	for range 10 {
		a.Observe(at, "", true, false)
	}
	assert(t, len(a.Check(at)) == 1, "did not fire")
	changes := 0
	for range 20 {
		at = at.Add(time.Minute)
		for range 7 {
			a.Observe(at, "", true, false)
		}
		changes += len(a.Check(at))
	}
	assert(t, changes == 0 && len(a.Firing()) == 1, "%d changes while hovering", changes)
}

func TestAlertRulesCountOnlyWhatTheyName(t *testing.T) {
	a := mustAlerts(t,
		AlertRule{Name: "failed", Kind: AlertFailed, AtLeast: 2},
		AlertRule{Name: "slow", Kind: AlertSlow, AtLeast: 2},
		AlertRule{Name: "checkout", Kind: AlertFailed, AtLeast: 2, Route: "POST /checkout"})
	at := day0
	a.Observe(at, "GET /a", false, false)
	a.Observe(at, "GET /a", true, false)
	a.Observe(at, "GET /a", false, true)
	a.Observe(at, "POST /checkout", true, true)
	got := map[string]int{}
	for _, e := range a.Check(at) {
		got[e.Rule.Name] = e.Count
	}
	assert(t, len(got) == 2 && got["failed"] == 2 && got["slow"] == 2, "fired = %v", got)
	a.Observe(at, "POST /checkout", true, false)
	ev := a.Check(at)
	assert(t, len(ev) == 1 && ev[0].Rule.Name == "checkout" && ev[0].Count == 2, "route rule: %+v", ev)
	b := mustAlerts(t, AlertRule{Name: "f", Kind: AlertFailed, AtLeast: 1, Within: time.Minute})
	b.Check(at)
	b.Observe(at.Add(-2*time.Minute), "", true, false)
	assert(t, len(b.Check(at)) == 0, "stale failure fired")
}

func TestAlertRulesAreChecked(t *testing.T) {
	ok := AlertRule{Name: "a", Kind: AlertFailed, AtLeast: 1}
	mustAlerts(t, ok)
	for name, rules := range map[string][]AlertRule{
		"no name": {{Kind: AlertFailed, AtLeast: 1}}, "name twice": {ok, ok},
		"unknown kind": {{Name: "a", Kind: "loud", AtLeast: 1}}, "zero threshold": {{Name: "a", Kind: AlertFailed}},
		"negative":  {{Name: "a", Kind: AlertFailed, AtLeast: 1, Within: -time.Minute}},
		"too short": {{Name: "a", Kind: AlertFailed, AtLeast: 1, Within: time.Second}},
		"too long":  {{Name: "a", Kind: AlertFailed, AtLeast: 1, Within: 2 * time.Hour}},
	} {
		_, err := NewAlerts(rules)
		expect(t, err != nil, "%s: accepted", name)
	}
}

func TestDiskRuleFollowsTheDisk(t *testing.T) {
	a, now := mustAlerts(t, AlertRule{Name: "disk", Kind: AlertDisk, AtLeast: 90}), day0.Add(12*time.Hour)
	assert(t, len(a.Check(now)) == 0, "fired before any reading")
	for range 100 {
		a.Observe(now, "GET /a", true, true)
	}
	for _, tc := range []struct {
		what                  string
		pct                   int
		wantEvent, wantFiring bool
	}{
		{"unknown", -1, false, false}, {"under", 89, false, false}, {"at line", 90, true, true},
		{"still full", 97, false, true}, {"unreadable firing", -1, false, true}, {"point under", 89, false, true},
		{"just short", 86, false, true}, {"five under", 85, true, false}, {"unknown keeps last", -1, false, false},
		{"past full", 250, true, true},
	} {
		a.SetDisk(tc.pct)
		events := a.Check(now)
		now = now.Add(15 * time.Second)
		assert(t, (len(events) == 1) == tc.wantEvent && (len(a.Firing()) == 1) == tc.wantFiring &&
			(!tc.wantEvent || (events[0].Count == min(tc.pct, 100) && events[0].Firing == tc.wantFiring)), "%s (%d%%): %+v", tc.what, tc.pct, events)
	}
	assert(t, a.Firing()[0].Count == 100, "clamped disk = %d%%", a.Firing()[0].Count)
	for name, r := range map[string]AlertRule{
		"no line": {Name: "d", Kind: AlertDisk}, "over 100": {Name: "d", Kind: AlertDisk, AtLeast: 101},
		"window": {Name: "d", Kind: AlertDisk, AtLeast: 90, Within: time.Minute},
		"route":  {Name: "d", Kind: AlertDisk, AtLeast: 90, Route: "GET /a"},
	} {
		_, err := NewAlerts([]AlertRule{r})
		expect(t, err != nil, "%s: accepted", name)
	}
	mustAlerts(t, AlertRule{Name: "d", Kind: AlertDisk, AtLeast: 100}, AlertRule{Name: "e", Kind: AlertDisk, AtLeast: 1})
}

func TestStableErrSetsAsideWhatChanges(t *testing.T) {
	for _, p := range [][2]string{
		{"upstream timed out after 3012ms", "upstream timed out after 3899ms"},
		{"dial tcp 10.0.0.7:5432: connect: connection refused", "dial tcp 10.0.0.201:5432: connect: connection refused"},
		{"order 4f9a2c1e-77b0-4d1e-9c3a-0a1b2c3d4e5f not found", "order 00000000-0000-4000-8000-000000000001 not found"},
		{"session 9f86d081884c7d65 expired", "session 2c26b46b68ffc68f expired"},
		{"row 7 of 12 failed", "row 9431 of 2 failed"},
	} {
		expect(t, stableErr(p[0]) == stableErr(p[1]), "%q vs %q grouped apart", p[0], p[1])
	}
	for _, p := range [][2]string{
		{"pq: deadlock detected", "pq: duplicate key"}, {"decode failed", "facade failed"},
		{"bad feed", "bad deed"}, {"timeout", "timeout after 5s"},
	} {
		expect(t, stableErr(p[0]) != stableErr(p[1]), "%q and %q grouped together", p[0], p[1])
	}
	for in, want := range map[string]string{
		"": "", "plain words": "plain words", "deadbeef": "deadbeef", "a-b-c": "a-b-c",
		"id=deadbeef1 x": "id=ID x", "-12": "-N", "émoji 5 ok": "émoji N ok",
	} {
		expect(t, stableErr(in) == want, "stableErr(%q) = %q, want %q", in, stableErr(in), want)
	}
}

func TestIssueIDTellsIssuesApart(t *testing.T) {
	seen := map[string]string{IssueID(TraceSummary{Route: "GET /a", Status: 500, Err: "boom"}): "base"}
	for name, sum := range map[string]TraceSummary{
		"another route": {Route: "GET /b", Status: 500, Err: "boom"}, "another status": {Route: "GET /a", Status: 502, Err: "boom"},
		"another error": {Route: "GET /a", Status: 500, Err: "bang"}, "shifted parts": {Route: "GET /aboom", Status: 500},
		"shifted back": {Route: "GET /", Status: 500, Err: "aboom"},
	} {
		id := IssueID(sum)
		_, dup := seen[id]
		expect(t, !dup, "%s collides with %s", name, seen[id])
		seen[id] = name
	}
	expect(t, IssueID(TraceSummary{Route: "GET /a", Status: 500, Err: "boom 12"}) == IssueID(TraceSummary{Route: "GET /a", Status: 500, Err: "boom 99"}), "numbers changed IssueID")
}

func TestIssuesAreBounded(t *testing.T) {
	dir := t.TempDir()
	var traces []byte
	for i := range MaxIssues + 50 {
		traces = AppendTrace(traces, Trace{Time: day0.Add(time.Duration(i) * time.Second), TraceID: fmt.Sprintf("%032x", i+1),
			Route: fmt.Sprintf("GET /r/%c%c%c", 'a'+i%26, 'a'+i/26%26, 'a'+i/676%26), Status: 500, Error: true, Err: "boom"})
	}
	for j := range 3 {
		traces = AppendTrace(traces, Trace{Time: day0.Add(23*time.Hour + time.Duration(j)*time.Second), TraceID: fmt.Sprintf("%032x", 90000+j),
			Route: "GET /newest", Status: 500, Error: true, Err: "boom"})
	}
	mustWriteFile(t, filepath.Join(dir, FileName(KindTraces, day0)), traces)
	issues, leftOut, err := mustOpen(t, dir).Issues(time.Time{}, time.Time{}, 1<<30)
	assert(t, err == nil && len(issues) == MaxIssues && leftOut == 51 && issues[0].Route == "GET /newest" && issues[0].Count == 3, "issues=%d leftOut=%d err=%v", len(issues), leftOut, err)
}

func collectErrTrace(t *testing.T, rootErr, logged string, steps ...string) Trace {
	t.Helper()
	var got Trace
	c, id := mustCollector(t, Config{SampleRate: 1}, func(tr Trace) error { got = tr; return nil }), strings.Repeat("a", 32)
	if logged != "" {
		c.NoteError(id, logged, "")
		c.NoteError(id, "a second logged error", "")
	}
	for _, e := range steps {
		c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Error: e != "", Err: e, Span: Span{Name: "step"}})
	}
	c.NoteError(strings.Repeat("b", 32), "another request's error", "")
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Root: true, Error: rootErr != "", Err: rootErr, Span: Span{Name: "root"}})
	return got
}

func TestTraceErrComesFromWhoeverSaysItBest(t *testing.T) {
	for name, tc := range map[string]struct {
		got  Trace
		want string
	}{
		"only steps failed":            {collectErrTrace(t, "", "", "", "first step broke", "second step broke"), "first step broke"},
		"step and whole failed":        {collectErrTrace(t, "Internal Server Error", "logged", "first step broke"), "first step broke"},
		"whole failed and app logged":  {collectErrTrace(t, "Internal Server Error", "card declined", ""), "card declined"},
		"whole failed, no reason":      {collectErrTrace(t, "Internal Server Error", "", ""), "Internal Server Error"},
		"logged on non-failed request": {collectErrTrace(t, "", "a warning in error's clothes", ""), ""},
		"nothing failed":               {collectErrTrace(t, "", "", ""), ""},
	} {
		expect(t, tc.got.Err == tc.want, "%s: Err = %q, want %q", name, tc.got.Err, tc.want)
	}
	c := mustCollector(t, Config{MaxMemoryBytes: 32 << 10}, nil)
	for i := range 5000 {
		c.NoteError(fmt.Sprintf("%032x", i), "an error for a request that never ends", "")
		assert(t, c.Stats().BufferedBytes <= 32<<10, "buffer over 32 KiB")
	}
	assert(t, c.Stats().Dropped > 0 && c.Stats().OpenTraces <= 200, "stats = %+v", c.Stats())
	sum, ok := summary(AppendTrace(nil, Trace{Time: day0, TraceID: strings.Repeat("a", 32), Error: true, Err: strings.Repeat("x", 5000)}))
	assert(t, ok && len(sum.Err) == maxErrLen, "err len = %d", len(sum.Err))
}

func TestLoggedErrorReadsOnlyErrorsInsideATrace(t *testing.T) {
	id := strings.Repeat("a", 32)
	line := func(level, rest string) []byte {
		return []byte(`{"time":"2026-11-13T00:00:00Z","level":"` + level + `","msg":"payment failed","trace_id":"` + id + `"` + rest + `}`)
	}
	for name, tc := range map[string]struct {
		entry []byte
		text  string
	}{
		"error_code":         {line("ERROR", `,"error_code":"card_declined","err":"card 4411 declined"`), "card_declined"},
		"error.code":         {line("ERROR", `,"error.code":"gateway_timeout"`), "gateway_timeout"},
		"panic_type":         {line("ERROR", `,"panic_type":"runtime.boundsError","panic":"secret payload"`), "runtime.boundsError"},
		"error_type":         {line("ERROR", `,"error_type":"*url.Error","err":"secret dsn"`), "*url.Error"},
		"above ERROR":        {line("ERROR+4", `,"error_code":"fatal_code"`), "fatal_code"},
		"panic without type": {line("ERROR", `,"err":"wrapped","panic":"secret boom"`), "panic"},
		"arbitrary err":      {line("ERROR", `,"err":"postgres://secret"`), ""},
		"arbitrary error":    {line("ERROR", `,"error":"gateway down"`), ""},
		"message only":       {line("ERROR", ``), ""}, "empty error_code": {line("ERROR", `,"error_code":""`), ""},
		"debug": {line("DEBUG", `,"error_code":"x"`), ""}, "warn": {line("WARN", `,"error_code":"slow"`), ""},
		"info":     {line("INFO", `,"error_code":"x"`), ""},
		"no trace": {[]byte(`{"time":"2026-11-13T00:00:00Z","level":"ERROR","msg":"boot failed","error_code":"x"}`), ""},
		"short id": {[]byte(`{"time":"x","level":"ERROR","msg":"m","trace_id":"abc","error_code":"x"}`), ""},
		"not json": {[]byte(`ERROR something`), ""},
	} {
		gotID, text, _, ok := LoggedError(tc.entry)
		expect(t, text == tc.text && ok == (tc.text != "") && (!ok || gotID == id), "%s: %q %q %v", name, gotID, text, ok)
	}
}

func TestIssuesSeenTogetherListTheCommonOneFirst(t *testing.T) {
	for _, pair := range [][2]string{{"alpha failed", "omega failed"}, {"omega failed", "alpha failed"}} {
		common, rare, dir, id := pair[0], pair[1], t.TempDir(), 0
		var traces []byte
		add := func(at time.Time, e string) {
			id++
			traces = AppendTrace(traces, Trace{Time: at, TraceID: fmt.Sprintf("%032x", id), Route: "POST /pay", Status: 500, Error: true, Err: e})
		}
		for j := range 3 {
			add(day0.Add(time.Duration(j)*time.Second), common)
		}
		add(day0.Add(time.Minute), common)
		add(day0.Add(time.Minute), rare)
		mustWriteFile(t, filepath.Join(dir, FileName(KindTraces, day0)), traces)
		issues, _, err := mustOpen(t, dir).Issues(time.Time{}, time.Time{}, 10)
		assert(t, err == nil && len(issues) == 2 && issues[0].Err == common && issues[0].Count == 4, "common=%q: %+v %v", common, issues, err)
	}
}

func TestTraceCarriesWhereItFailed(t *testing.T) {
	var got Trace
	c, id := mustCollector(t, Config{SampleRate: 1}, func(tr Trace) error { got = tr; return nil }), fmt.Sprintf("%032x", 1)
	long := "app.handler(...)\n\t/app/h.go:12 +0x2\n" + strings.Repeat("x", 3*maxStackLen)
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Error: true, Err: "boom", Stack: long, Span: Span{SpanID: "02", ParentID: "01", Name: "step"}})
	assert(t, c.Stats().BufferedBytes >= maxStackLen, "held stack=%d", c.Stats().BufferedBytes)
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Error: true, Stack: "second", Span: Span{SpanID: "03", ParentID: "01", Name: "step"}})
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Root: true, Error: true, Err: "Internal Server Error", Route: "GET /a", Status: 500, Span: Span{SpanID: "01", Name: "root"}})
	assert(t, len(got.Stack) == maxStackLen && strings.HasPrefix(got.Stack, "app.handler(...)\n\t/app/h.go:12") && c.Stats().BufferedBytes == 0, "stack/buffer")
	line := AppendTrace(nil, got)
	back := must(ParseTrace(line))(t)
	assert(t, back.Stack == got.Stack && back.Err == "boom" && len(back.Spans) == 3, "read back mismatch")
	assert(t, strings.HasSuffix(string(line), "\"}\n") && !strings.Contains(string(head(line)), `"stack"`), "stack position")
	sum, ok := summary(line)
	assert(t, ok && sum.Err == "boom" && sum.TraceID == id, "summary %+v", sum)
	c.SpanEnded(SpanEnd{TraceID: fmt.Sprintf("%032x", 2), Start: day0, Root: true, Stack: "not a failure", Route: "GET /a", Status: 200, Span: Span{SpanID: "01", Name: "root"}})
	assert(t, got.Stack == "" && !strings.Contains(string(AppendTrace(nil, got)), `"stack"`), "non-failed stack leaked")
}

func assertLoggedPanicTrace(t *testing.T, name, id, text, gotStack string, failed bool) {
	t.Helper()
	var got Trace
	c := mustCollector(t, Config{SampleRate: 1}, func(tr Trace) error { got = tr; return nil })
	c.NoteError(id, text, gotStack)
	c.NoteError(id, "a later error", "a later stack")
	status, wantStack, wantErr := 200, "", ""
	if failed {
		status, wantStack, wantErr = 500, gotStack, text
	}
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Root: true, Error: failed, Err: "Internal Server Error", Route: "GET /a", Status: status, Span: Span{SpanID: "01", Name: "root"}})
	expect(t, got.Stack == wantStack && got.Err == wantErr, "%s: err=%q stack=%q", name, got.Err, got.Stack)
}

func TestLoggedPanicNamesTheFailureAndBringsItsStack(t *testing.T) {
	id := strings.Repeat("a", 32)
	stack := `goroutine 9 [running]:\nruntime/debug.Stack()\n\t/go/debug/stack.go:26 +0x5e\nlog.recoveryMiddleware.func1()\n\t/log/middleware.go:106 +0x1\npanic({0x1, 0x2})\n\t/go/runtime/panic.go:860 +0x13a\napp.lookUp(...)\n\t/app/orders.go:41 +0x2\n`
	gotID, text, gotStack, ok := LoggedError([]byte(`{"time":"2026-11-10T00:00:00Z","level":"ERROR","msg":"http.panic","trace_id":"` + id + `","panic":"runtime error: index out of range [3] with length 0","method":"GET","stack":"` + stack + `"}`))
	assert(t, ok && gotID == id && text == "panic" && gotStack == "app.lookUp(...)\n\t/app/orders.go:41 +0x2\n", "read %q %q %q %v", gotID, text, gotStack, ok)
	_, cText, cSt, cOk := LoggedError([]byte(`{"time":"x","level":"ERROR","msg":"payment failed","trace_id":"` + id + `","error_code":"card_declined","err":"card 4411 declined"}`))
	assert(t, cOk && cText == "card_declined" && cSt == "", "error_code: %q %q %v", cText, cSt, cOk)
	_, eText, eSt, eOk := LoggedError([]byte(`{"time":"x","level":"ERROR","msg":"payment failed","trace_id":"` + id + `","err":"card 4411 declined"}`))
	assert(t, !eOk && eText == "" && eSt == "", "arbitrary err leaked")
	assertLoggedPanicTrace(t, "request fails", id, text, gotStack, true)
	assertLoggedPanicTrace(t, "request succeeds", id, text, gotStack, false)
}

func TestLoggedStackIsBoundedAndCounted(t *testing.T) {
	var got Trace
	c, id := mustCollector(t, Config{SampleRate: 1}, func(tr Trace) error { got = tr; return nil }), strings.Repeat("c", 32)
	c.NoteError(id, "boom", "app.f()\n"+strings.Repeat("z", 5*maxStackLen))
	held := c.Stats().BufferedBytes
	assert(t, held >= maxStackLen && held <= 2*maxStackLen, "held = %d", held)
	c.SpanEnded(SpanEnd{TraceID: id, Start: day0, Root: true, Error: true, Route: "GET /a", Status: 500, Span: Span{SpanID: "01", Name: "root"}})
	assert(t, len(got.Stack) == maxStackLen && strings.HasPrefix(got.Stack, "app.f()\n") && c.Stats().BufferedBytes == 0, "stack/buffer")
}

func TestStackOnlyLoggedErrorsRespectBufferCap(t *testing.T) {
	c := mustCollector(t, Config{MaxMemoryBytes: 32 << 10}, nil)
	for i := range 5000 {
		c.NoteError(fmt.Sprintf("%032x", i), "", "x")
		assert(t, c.Stats().BufferedBytes <= 32<<10, "buffer over 32 KiB")
	}
	assert(t, c.Stats().Dropped > 0 && c.Stats().OpenTraces <= 250, "stats = %+v", c.Stats())
}

func fakeSampler(cpu func() (uint64, uint64, bool)) *HostSampler {
	return &HostSampler{dir: ".", cpu: cpu,
		mem: func() (int64, int64) { return 600 << 20, 1 << 30 }, disk: func(string) (int64, int64) { return 20 << 30, 25 << 30 },
		rss: func() int64 { return 80 << 20 }, goroutines: func() int { return 42 }, heap: func() int64 { return 30 << 20 }}
}

func TestSamplerMeasuresCPUBetweenReadings(t *testing.T) {
	steps := []struct {
		busy, total uint64
		ok          bool
		want        float64
	}{
		{1000, 10000, true, -1}, {1250, 11000, true, 0.25}, {1250, 12000, true, 0}, {2250, 13000, true, 1},
		{2250, 13000, true, -1}, {100, 500, true, -1}, {400, 1500, true, 0.3}, {0, 0, false, -1},
		{900, 2500, true, 0.5}, {5000, 2600, true, -1}, {5100, 2700, true, 1}, {4000, 2800, true, -1},
	}
	i := 0
	h := fakeSampler(func() (uint64, uint64, bool) { return steps[i].busy, steps[i].total, steps[i].ok })
	for i = range steps {
		d := h.Read(day0).CPU - steps[i].want
		assert(t, d >= -1e-9 && d <= 1e-9, "reading %d: diff %v", i, d)
	}
	r := h.Read(day0)
	assert(t, r.MemPercent() == 58 && r.DiskPercent() == 80 && r.Goroutines == 42 && r.RSSBytes == 80<<20 && r.HeapBytes == 30<<20, "reading: %+v", r)
	assert(t, (HostReading{}).DiskPercent() == -1 && (HostReading{MemUsed: 5}).MemPercent() == -1 && (HostReading{DiskUsed: 9, DiskTotal: 3}).DiskPercent() == 100, "pct")
}

func TestDiskFromBlocks(t *testing.T) {
	used, total := diskFromBlocks(1000, 250, 4096)
	assert(t, used == 750*4096 && total == 1000*4096, "used %d of %d", used, total)
	for name, c := range map[string][3]uint64{
		"no blocks": {0, 0, 4096}, "no block size": {10, 1, 0}, "more free": {10, 11, 4096},
		"huge block size": {10, 1, 1 << 40}, "too big": {1 << 60, 1, 4096},
	} {
		u, tot := diskFromBlocks(c[0], c[1], c[2])
		expect(t, u == 0 && tot == 0, "%s: %d of %d", name, u, tot)
	}
}

func checkHostSeries(t *testing.T, dir string) {
	t.Helper()
	gb := int64(1 << 30)
	got := must(mustOpen(t, dir).Host(day0, day0.Add(30*time.Minute), 10*time.Minute))(t)
	assert(t, len(got.Points) == 3, "%d points", len(got.Points))
	p0, p1, p2 := got.Points[0], got.Points[1], got.Points[2]
	assert(t, p0.Samples == 3 && p0.CPU >= 0.399 && p0.CPU <= 0.401 && p0.CPUMax == 0.6 && p0.MemUsed == 3*gb && p0.MemTotal == 4*gb && p0.DiskUsed == 12*gb, "step 0: %+v", p0)
	assert(t, p1.Samples == 1 && p1.CPU == 0.9 && p1.DiskUsed == 13*gb, "step 1: %+v", p1)
	assert(t, p2.Samples == 0 && p2.CPU == -1 && p2.CPUMax == -1 && p2.MemUsed == 0 && p2.Time.Equal(day0.Add(20*time.Minute)), "step 2: %+v", p2)
	assert(t, got.Latest.Time.Equal(day0.Add(12*time.Minute)) && got.Latest.DiskUsed == 13*gb, "latest: %+v", got.Latest)
}

func TestHostReadingsRoundTripAndSeries(t *testing.T) {
	gb := int64(1 << 30)
	full := HostReading{Time: day0.Add(90 * time.Second), CPU: 0.3712, MemUsed: 600 << 20, MemTotal: gb, DiskUsed: 20 * gb, DiskTotal: 25 * gb, Goroutines: 42, HeapBytes: 30 << 20, RSSBytes: 80 << 20}
	line := appendHost(nil, full)
	got, ok := parseHost(line[:len(line)-1])
	assert(t, ok && got == full, "round-trip %+v", got)
	assert(t, string(appendHost(nil, HostReading{Time: day0, CPU: -1, Goroutines: 7, HeapBytes: 1 << 20})) == `{"time":"2026-11-10T00:00:00Z","goroutines":7,"heap":1048576}`+"\n", "bare")
	bad, ok := parseHost([]byte(`{"time":"2026-11-10T00:00:00Z","cpu":7.5,"mem_used":-4,"goroutines":3}`))
	assert(t, ok && bad.CPU == -1 && bad.MemUsed == 0 && bad.Goroutines == 3, "invalid: %+v", bad)
	_, ok = parseHost([]byte(`not a line`))
	assert(t, !ok, "parsed invalid line")
	dir := t.TempDir()
	w := mustWriter(t, Config{Dir: dir}, func() time.Time { return day0.Add(time.Hour) }, false)
	for _, r := range []HostReading{
		{Time: day0.Add(1 * time.Minute), CPU: -1, MemUsed: 1 * gb, MemTotal: 4 * gb, DiskUsed: 10 * gb, DiskTotal: 25 * gb},
		{Time: day0.Add(2 * time.Minute), CPU: 0.6, MemUsed: 3 * gb, MemTotal: 4 * gb, DiskUsed: 11 * gb, DiskTotal: 25 * gb},
		{Time: day0.Add(3 * time.Minute), CPU: 0.2, MemUsed: 2 * gb, MemTotal: 4 * gb, DiskUsed: 12 * gb, DiskTotal: 25 * gb},
		{Time: day0.Add(12 * time.Minute), CPU: 0.9, MemUsed: 1 * gb, MemTotal: 4 * gb, DiskUsed: 13 * gb, DiskTotal: 25 * gb},
		{Time: day0.Add(40 * time.Minute), CPU: 0.1, MemUsed: 1 * gb, MemTotal: 4 * gb, DiskUsed: 14 * gb, DiskTotal: 25 * gb},
	} {
		noErr(t, w.WriteHost(r))
	}
	noErr(t, w.Close())
	t.Run("plain", func(t *testing.T) { checkHostSeries(t, dir) })
	mustSeal(t, dir, KindHost, day0)
	_, err := os.Stat(filepath.Join(dir, FileName(KindHost, day0)))
	assert(t, os.IsNotExist(err), "plain host file remained")
	t.Run("sealed", func(t *testing.T) { checkHostSeries(t, dir) })
	s := mustOpen(t, dir)
	for name, c := range map[string][3]any{
		"no from": {time.Time{}, day0, time.Minute}, "backwards": {day0, day0.Add(-time.Hour), time.Minute},
		"seconds": {day0, day0.Add(time.Hour), 90 * time.Second}, "too many": {day0, day0.Add((maxStatsPoints + 1) * time.Minute), time.Minute},
	} {
		_, err := s.Host(c[0].(time.Time), c[1].(time.Time), c[2].(time.Duration))
		expect(t, err != nil, "%s: accepted", name)
	}
}
