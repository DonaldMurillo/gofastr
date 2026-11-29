package telemetry

import (
	"bytes"
	"cmp"
	"errors"
	"maps"
	"math"
	"slices"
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
	N, Failed, Slow int64
	// P50 and P95 are read from duration buckets, right to within their
	// bucket; Mean is exact.
	P50, P95 time.Duration
	Mean     time.Duration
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
	n, failed, slow int64
	sum             int64
	h               [statBuckets]int64
}

func (a *statSum) add(n, failed, slow, sum int64, h *[statBuckets]int64) {
	a.n += n
	a.failed += failed
	a.slow += slow
	a.sum += sum
	for i, v := range h {
		a.h[i] += v
	}
}

func (a *statSum) count() StatsCount {
	c := StatsCount{N: a.n, Failed: a.failed, Slow: a.slow}
	if a.n > 0 {
		c.Mean = micros(a.sum / a.n)
		c.P50, c.P95 = quantile(&a.h, 50), quantile(&a.h, 95)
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

func parseStat(line []byte) (route string, job bool, n, failed, slow, sum int64, h [statBuckets]int64, ok bool) {
	route, ok = stringField(line, `"route":`)
	if !ok {
		return
	}
	rest := line[bytes.Index(line, []byte(`"route":`)):]
	job = bytes.Contains(rest, []byte(`,"job":true`))
	n, ok = intField(rest, `"n":`)
	failed, _ = intField(rest, `"failed":`)
	slow, _ = intField(rest, `"slow":`)
	sum, _ = intField(rest, `"sum_us":`)
	if !ok || n <= 0 || failed < 0 || slow < 0 || sum < 0 {
		return route, job, 0, 0, 0, 0, h, false
	}
	i := bytes.Index(rest, []byte(`"h":[`))
	if i < 0 {
		return route, job, n, failed, slow, sum, h, true
	}
	var v int64
	slot, digits := 0, false
	for _, c := range rest[i+len(`"h":[`):] {
		switch {
		case c >= '0' && c <= '9':
			if v < 1<<50 {
				v = v*10 + int64(c-'0')
			}
			digits = true
		case c == ',' || c == ']':
			if digits && slot < statBuckets {
				h[slot] = v
			}
			slot++
			v, digits = 0, false
			if c == ']' {
				return route, job, n, failed, slow, sum, h, true
			}
		default:
			return route, job, n, failed, slow, sum, h, true
		}
	}
	return route, job, n, failed, slow, sum, h, true
}

// Stats counts the requests of a window from the per-minute lines.
func (s *Store) Stats(q StatsQuery) (Stats, error) {
	if q.From.IsZero() || q.To.IsZero() || !q.To.After(q.From) {
		return Stats{}, errors.New("telemetry: stats need a From before a To")
	}
	if q.Step < time.Minute || q.Step%time.Minute != 0 {
		return Stats{}, errors.New("telemetry: stats step must be whole minutes")
	}
	from := q.From.UTC().Truncate(q.Step)
	steps := q.To.Sub(from) / q.Step
	if q.To.Sub(from)%q.Step != 0 {
		steps++
	}
	if steps > maxStatsPoints {
		return Stats{}, errors.New("telemetry: stats window has too many steps")
	}
	points := make([]statSum, steps)
	routes, jobs := map[string]*statSum{}, map[string]*statSum{}
	var total, jobsTotal statSum
	err := s.scan(KindStats, from, q.To, false, false, func(line []byte) bool {
		at, ok := lineTime(line)
		if !ok || at.Before(from) || !at.Before(q.To) {
			return true
		}
		route, job, n, failed, slow, sum, h, ok := parseStat(line)
		if !ok || (q.Route != "" && route != q.Route) {
			return true
		}
		into := routes
		if job {
			into = jobs
			jobsTotal.add(n, failed, slow, sum, &h)
		} else {
			points[at.Sub(from)/q.Step].add(n, failed, slow, sum, &h)
			total.add(n, failed, slow, sum, &h)
		}
		r := into[route]
		if r == nil {
			if len(into) >= maxStatsRoutes {
				route = OtherRoute
				r = into[route]
			}
			if r == nil {
				r = &statSum{}
				into[route] = r
			}
		}
		r.add(n, failed, slow, sum, &h)
		return true
	})
	if err != nil {
		return Stats{}, err
	}
	out := Stats{Total: total.count(), Points: make([]StatsPoint, steps)}
	for i := range points {
		out.Points[i] = StatsPoint{Time: from.Add(time.Duration(i) * q.Step), StatsCount: points[i].count()}
	}
	list := func(m map[string]*statSum) []RouteStats {
		l := make([]RouteStats, 0, len(m))
		for _, route := range slices.Sorted(maps.Keys(m)) {
			l = append(l, RouteStats{Route: route, StatsCount: m[route].count()})
		}
		slices.SortStableFunc(l, func(a, b RouteStats) int { return cmp.Compare(b.N, a.N) })
		return l
	}
	out.Routes, out.Jobs, out.JobsTotal = list(routes), list(jobs), jobsTotal.count()
	return out, nil
}
