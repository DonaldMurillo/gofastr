package telemetry

import (
	"bytes"
	"cmp"
	"errors"
	"maps"
	"math"
	"slices"
	"sort"
	"time"
)

// StatsQuery asks for request counts over [From, To), both required.
type StatsQuery struct {
	From, To time.Time
	// Step is the width of one point of the series, a whole number of
	// minutes.
	Step time.Duration
	// Route, when set, counts that route only.
	Route string
}

// StatsCount is the requests counted at a point, for a route, or for the
// whole window.
type StatsCount struct {
	N, Failed, Slow        int64
	S2xx, S3xx, S4xx, S5xx int64
	// P50, P95 and P99 are read from duration buckets, right to within their
	// bucket; Mean and TotalDur are exact.
	P50, P95, P99 time.Duration
	Mean          time.Duration
	TotalDur      time.Duration
}

// ReleaseMarker notes the first time a distinct release appeared in a stats window.
type ReleaseMarker struct {
	Time    time.Time
	Release string
}

// StatsPoint is one step of the series.
type StatsPoint struct {
	Time time.Time
	StatsCount
}

// RouteStats is one route's counts over the window, or one kind of
// background work's.
type RouteStats struct {
	Route string
	StatsCount
}

// Stats is the answer to a StatsQuery.
type Stats struct {
	Total StatsCount
	// Points covers the window with no gaps.
	Points []StatsPoint
	// Routes is every route seen, busiest first.
	Routes []RouteStats
	// Jobs is the background work of the window by name, busiest first,
	// and JobsTotal all of it; neither is in Total, Points or Routes.
	Jobs      []RouteStats
	JobsTotal StatsCount
	// Releases lists distinct release transitions seen in the window, in time order.
	Releases []ReleaseMarker
}

// StatsCeiling is the longest duration a percentile reads as.
const StatsCeiling = 10 * time.Second

// RoundDuration rounds d to two significant digits.
func RoundDuration(d time.Duration) time.Duration {
	unit := time.Duration(1)
	for d/unit >= 100 {
		unit *= 10
	}
	return (d + unit/2) / unit * unit
}

const maxStatsPoints = 2000

const maxStatsRoutes = 2000

type statSum struct {
	n, failed, slow        int64
	s2xx, s3xx, s4xx, s5xx int64
	sum                    int64
	h                      [statBuckets]int64
}

func (a *statSum) add(n, failed, slow, s2, s3, s4, s5, sum int64, h *[statBuckets]int64) {
	a.n += n
	a.failed += failed
	a.slow += slow
	a.s2xx += s2
	a.s3xx += s3
	a.s4xx += s4
	a.s5xx += s5
	a.sum += sum
	for i, v := range h {
		a.h[i] += v
	}
}

func (a *statSum) count() StatsCount {
	c := StatsCount{
		N: a.n, Failed: a.failed, Slow: a.slow,
		S2xx: a.s2xx, S3xx: a.s3xx, S4xx: a.s4xx, S5xx: a.s5xx,
		TotalDur: micros(a.sum),
	}
	if a.n > 0 {
		c.Mean = micros(a.sum / a.n)
		c.P50, c.P95, c.P99 = quantile(&a.h, 50), quantile(&a.h, 95), quantile(&a.h, 99)
	}
	return c
}

func quantile(h *[statBuckets]int64, pct int64) time.Duration {
	var total int64
	for _, v := range h {
		total += v
	}
	if total <= 0 || total > math.MaxInt64/200 {
		return 0
	}
	rank := (total*pct + 99) / 100
	var before int64
	for i, v := range h {
		if v <= 0 || before+v < rank {
			before += max(v, 0)
			continue
		}
		if i == len(statBounds) {
			return statBounds[len(statBounds)-1]
		}
		var lower time.Duration
		if i > 0 {
			lower = statBounds[i-1]
		}
		share := float64(2*(rank-before)-1) / float64(2*v)
		return lower + time.Duration(float64(statBounds[i]-lower)*share)
	}
	return statBounds[len(statBounds)-1]
}

func parseStat(line []byte) (route string, job bool, n, failed, slow, s2, s3, s4, s5, sum int64, h [statBuckets]int64, rel string, ok bool) {
	route, ok = stringField(line, `"route":`)
	if !ok {
		return
	}
	rest := line[bytes.Index(line, []byte(`"route":`)):]
	job = bytes.Contains(rest, []byte(`,"job":true`))
	n, ok = intField(rest, `"n":`)
	failed, _ = intField(rest, `"failed":`)
	slow, _ = intField(rest, `"slow":`)
	s2, _ = intField(rest, `"s2":`)
	s3, _ = intField(rest, `"s3":`)
	s4, _ = intField(rest, `"s4":`)
	s5, _ = intField(rest, `"s5":`)
	rel, _ = stringField(rest, `"rel":`)
	sum, _ = intField(rest, `"sum_us":`)
	if !ok || n <= 0 || failed < 0 || slow < 0 || sum < 0 {
		return route, job, 0, 0, 0, 0, 0, 0, 0, 0, h, "", false
	}
	s2, s3, s4, s5 = max(s2, 0), max(s3, 0), max(s4, 0), max(s5, 0)
	h = parseStatBuckets(rest)
	return route, job, n, failed, slow, s2, s3, s4, s5, sum, h, rel, true
}

func parseStatBuckets(rest []byte) (h [statBuckets]int64) {
	i := bytes.Index(rest, []byte(`"h":[`))
	if i < 0 {
		return h
	}
	b := rest[i+len(`"h":[`):]
	for slot := 0; len(b) > 0; slot++ {
		v, digits, sep, tail := nextBucketValue(b)
		if sep != ',' && sep != ']' {
			return h
		}
		if digits && slot < statBuckets {
			h[slot] = v
		}
		if sep == ']' {
			return h
		}
		b = tail
	}
	return h
}

func nextBucketValue(b []byte) (v int64, digits bool, sep byte, tail []byte) {
	for i, c := range b {
		if c >= '0' && c <= '9' {
			if v < 1<<50 {
				v = v*10 + int64(c-'0')
			}
			digits = true
			continue
		}
		return v, digits, c, b[i+1:]
	}
	return v, digits, 0, nil
}

// Stats counts the requests of a window from the per-minute lines.
func (s *Store) Stats(q StatsQuery) (Stats, error) {
	return s.StatsWithLive(q, nil)
}

type statSnapRow struct {
	key       statKey
	n, failed int64
	slow      int64
	s2, s3    int64
	s4, s5    int64
	sumUS     int64
	h         [statBuckets]int64
	rel       string
}

// StatsWithLive counts the requests of a window from disk plus any unflushed
// in-progress minutes held in live, without dropping or double-counting across
// a concurrent flush or same-minute restart.
func (s *Store) StatsWithLive(q StatsQuery, live *Rollup) (Stats, error) {
	from, steps, err := validateStatsQuery(q)
	if err != nil {
		return Stats{}, err
	}
	live.RLockFlush()
	defer live.RUnlockFlush()
	acc := &statsAcc{
		routeFilter: q.Route,
		from:        from,
		step:        q.Step,
		points:      make([]statSum, steps),
		routes:      map[string]*statSum{},
		jobs:        map[string]*statSum{},
	}
	err = s.scan(KindStats, from, q.To, false, false, func(line []byte) bool {
		at, ok := lineTime(line)
		if !ok || at.Before(from) || !at.Before(q.To) {
			return true
		}
		if route, job, n, failed, slow, s2, s3, s4, s5, sum, h, rel, ok := parseStat(line); ok {
			acc.fold(at, route, job, n, failed, slow, s2, s3, s4, s5, sum, &h, rel)
		}
		return true
	})
	if err != nil {
		return Stats{}, err
	}
	liveRows := snapshotLiveStats(live, from, q.To)
	sort.Slice(liveRows, func(i, j int) bool {
		return (func(a, b statSnapRow) int {
			if c := cmp.Compare(a.key.minute, b.key.minute); c != 0 {
				return c
			}
			return cmp.Compare(a.key.route, b.key.route)
		})(liveRows[i], liveRows[j]) < 0
	})
	for _, row := range liveRows {
		at := time.Unix(row.key.minute*60, 0).UTC()
		acc.fold(at, row.key.route, row.key.job, row.n, row.failed, row.slow, row.s2, row.s3, row.s4, row.s5, row.sumUS, &row.h, row.rel)
	}
	return acc.build(), nil
}

func snapshotLiveStats(live *Rollup, from, to time.Time) []statSnapRow {
	if live == nil {
		return nil
	}
	var rows []statSnapRow
	live.Snapshot(from, to, func(at time.Time, route string, job bool, n, failed, slow, s2, s3, s4, s5, sumUS int64, h *[statBuckets]int64, rel string) {
		rows = append(rows, statSnapRow{
			key:    statKey{minute: at.UTC().Unix() / 60, route: route, job: job},
			n:      n,
			failed: failed,
			slow:   slow,
			s2:     s2,
			s3:     s3,
			s4:     s4,
			s5:     s5,
			sumUS:  sumUS,
			h:      *h,
			rel:    rel,
		})
	})
	return rows
}

func validateStatsQuery(q StatsQuery) (from time.Time, steps int, err error) {
	if q.From.IsZero() || q.To.IsZero() || !q.To.After(q.From) {
		return time.Time{}, 0, errors.New("telemetry: stats need a From before a To")
	}
	if q.Step < time.Minute || q.Step%time.Minute != 0 {
		return time.Time{}, 0, errors.New("telemetry: stats step must be whole minutes")
	}
	from = q.From.UTC().Truncate(q.Step)
	n := q.To.Sub(from) / q.Step
	if q.To.Sub(from)%q.Step != 0 {
		n++
	}
	if n > maxStatsPoints {
		return time.Time{}, 0, errors.New("telemetry: stats window has too many steps")
	}
	return from, int(n), nil
}

type statsAcc struct {
	routeFilter string
	from        time.Time
	step        time.Duration
	points      []statSum
	routes      map[string]*statSum
	jobs        map[string]*statSum
	total       statSum
	jobsTotal   statSum
	releases    []ReleaseMarker
	lastRel     string
}

func (a *statsAcc) fold(at time.Time, route string, job bool, n, failed, slow, s2, s3, s4, s5, sum int64, h *[statBuckets]int64, rel string) {
	if a.routeFilter != "" && route != a.routeFilter {
		return
	}
	a.recordRelease(at, rel)
	into := a.routes
	if job {
		into = a.jobs
		a.jobsTotal.add(n, failed, slow, s2, s3, s4, s5, sum, h)
	} else {
		a.addPoint(at, n, failed, slow, s2, s3, s4, s5, sum, h)
		a.total.add(n, failed, slow, s2, s3, s4, s5, sum, h)
	}
	routeSum(into, route).add(n, failed, slow, s2, s3, s4, s5, sum, h)
}

func (a *statsAcc) recordRelease(at time.Time, rel string) {
	if rel == "" {
		return
	}
	if rel == a.lastRel {
		if n := len(a.releases); n > 0 && at.Before(a.releases[n-1].Time) {
			a.releases[n-1].Time = at
		}
		return
	}
	a.releases = append(a.releases, ReleaseMarker{Time: at, Release: rel})
	a.lastRel = rel
}

func (a *statsAcc) addPoint(at time.Time, n, failed, slow, s2, s3, s4, s5, sum int64, h *[statBuckets]int64) {
	idx := at.Sub(a.from) / a.step
	if idx >= 0 && int(idx) < len(a.points) {
		a.points[idx].add(n, failed, slow, s2, s3, s4, s5, sum, h)
	}
}

func routeSum(into map[string]*statSum, route string) *statSum {
	if r := into[route]; r != nil {
		return r
	}
	if len(into) >= maxStatsRoutes {
		route = OtherRoute
		if r := into[route]; r != nil {
			return r
		}
	}
	r := &statSum{}
	into[route] = r
	return r
}

func (a *statsAcc) build() Stats {
	sort.SliceStable(a.releases, func(i, j int) bool {
		return (func(x, y ReleaseMarker) int { return x.Time.Compare(y.Time) })(a.releases[i], a.releases[j]) < 0
	})
	out := Stats{
		Total:     a.total.count(),
		Points:    make([]StatsPoint, len(a.points)),
		Routes:    sortedRouteStats(a.routes),
		Jobs:      sortedRouteStats(a.jobs),
		JobsTotal: a.jobsTotal.count(),
		Releases:  a.releases,
	}
	for i := range a.points {
		out.Points[i] = StatsPoint{Time: a.from.Add(time.Duration(i) * a.step), StatsCount: a.points[i].count()}
	}
	return out
}

func sortedRouteStats(m map[string]*statSum) []RouteStats {
	l := make([]RouteStats, 0, len(m))
	for _, route := range slices.Sorted(maps.Keys(m)) {
		l = append(l, RouteStats{Route: route, StatsCount: m[route].count()})
	}
	sort.SliceStable(l, func(i, j int) bool {
		return (func(a, b RouteStats) int { return cmp.Compare(b.N, a.N) })(l[i], l[j]) < 0
	})
	return l
}
