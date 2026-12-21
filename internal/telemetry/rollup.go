package telemetry

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

var statBounds = [...]time.Duration{
	time.Millisecond, 2 * time.Millisecond, 5 * time.Millisecond,
	10 * time.Millisecond, 20 * time.Millisecond, 50 * time.Millisecond,
	100 * time.Millisecond, 200 * time.Millisecond, 500 * time.Millisecond,
	time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second,
}

const statBuckets = len(statBounds) + 1

const maxStatRoutes = 200

// OtherRoute is the route requests are counted under past the routes a
// minute holds.
const OtherRoute = "(other)"

type statKey struct {
	minute int64
	route  string
	job    bool
}

type statCell struct {
	n, failed, slow        int64
	s2xx, s3xx, s4xx, s5xx int64
	sum                    time.Duration
	h                      [statBuckets]int64
	release                string
}

// Rollup counts every finished request by minute and route.
type Rollup struct {
	mu      sync.Mutex
	flushMu sync.RWMutex
	cells   map[statKey]*statCell
	routes  map[int64]int
	release string
}

// RLockFlush blocks concurrent flushes from moving minutes out of the live map
// to disk while a reader scans disk and snapshots live rows.
func (r *Rollup) RLockFlush() {
	if r != nil {
		r.flushMu.RLock()
	}
}

// RUnlockFlush releases the read lock acquired by RLockFlush.
func (r *Rollup) RUnlockFlush() {
	if r != nil {
		r.flushMu.RUnlock()
	}
}

// Flush takes finished minutes (or all when all=true) and passes them to write
// while holding flushMu so concurrent readers never see a gap between removal
// from live memory and persistence to disk.
func (r *Rollup) Flush(now time.Time, all bool, write func([]byte) error) error {
	r.flushMu.Lock()
	defer r.flushMu.Unlock()
	lines := r.Take(now, all)
	if len(lines) == 0 {
		return nil
	}
	return write(lines)
}

// SetRelease stamps newly observed stats cells with the current release ID
// so charts can plot deployment markers.
func (r *Rollup) SetRelease(rel string) {
	r.mu.Lock()
	r.release = rel
	r.mu.Unlock()
}

// NewRollup returns an empty Rollup.
func NewRollup() *Rollup {
	return &Rollup{cells: map[statKey]*statCell{}, routes: map[int64]int{}}
}

func statBucket(d time.Duration) int {
	for i, b := range statBounds {
		if d <= b {
			return i
		}
	}
	return len(statBounds)
}

// Observe counts one finished request.
func (r *Rollup) Observe(at time.Time, route string, dur time.Duration, failed, slow bool) {
	r.observe(statKey{minute: at.Unix() / 60, route: route}, 0, dur, failed, slow)
}

// ObserveStatus counts one finished request along with its HTTP status code.
func (r *Rollup) ObserveStatus(at time.Time, route string, status int, dur time.Duration, failed, slow bool) {
	r.observe(statKey{minute: at.Unix() / 60, route: route}, status, dur, failed, slow)
}

// ObserveJob counts one finished piece of background work by its name.
func (r *Rollup) ObserveJob(at time.Time, name string, dur time.Duration, failed bool) {
	r.observe(statKey{minute: at.Unix() / 60, route: name, job: true}, 0, dur, failed, false)
}

func (r *Rollup) observe(k statKey, status int, dur time.Duration, failed, slow bool) {
	if dur < 0 {
		dur = 0
	}
	minute := k.minute
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.cells[k]
	if c == nil {
		if r.routes[minute] >= maxStatRoutes {
			k.route = OtherRoute
			c = r.cells[k]
		}
		if c == nil {
			c = &statCell{release: r.release}
			r.cells[k] = c
			if k.route != OtherRoute {
				r.routes[minute]++
			}
		}
	}
	c.n++
	if failed {
		c.failed++
	}
	if slow {
		c.slow++
	}
	switch {
	case status >= 200 && status < 300:
		c.s2xx++
	case status >= 300 && status < 400:
		c.s3xx++
	case status >= 400 && status < 500:
		c.s4xx++
	case status >= 500:
		c.s5xx++
	}
	c.sum += dur
	c.h[statBucket(dur)]++
}

// Snapshot visits every unflushed in-memory cell in [from, to) without removing
// it, allowing live dashboards to include the current in-progress minute.
func (r *Rollup) Snapshot(from, to time.Time, fn func(at time.Time, route string, job bool, n, failed, slow, s2, s3, s4, s5, sumUS int64, h *[statBuckets]int64, rel string)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, c := range r.cells {
		at := time.Unix(k.minute*60, 0).UTC()
		if at.Before(from) || !at.Before(to) {
			continue
		}
		h := c.h
		fn(at, k.route, k.job, c.n, c.failed, c.slow, c.s2xx, c.s3xx, c.s4xx, c.s5xx, c.sum.Microseconds(), &h, c.release)
	}
}

// Take removes the minutes that ended before now, or every minute when
// all is set, and returns them as lines in time order.
func (r *Rollup) Take(now time.Time, all bool) []byte {
	current := now.Unix() / 60
	midnight := now.UTC().Truncate(24*time.Hour).Unix() / 60
	r.mu.Lock()
	var keys []statKey
	for k := range r.cells {
		if all || k.minute < current {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b statKey) int {
		if a.minute != b.minute {
			return int(a.minute - b.minute)
		}
		if a.job != b.job {
			if b.job {
				return -1
			}
			return 1
		}
		return strings.Compare(a.route, b.route)
	})
	cells := make([]statCell, len(keys))
	for i, k := range keys {
		cells[i] = *r.cells[k]
		delete(r.cells, k)
		delete(r.routes, k.minute)
	}
	r.mu.Unlock()

	var out []byte
	for i, k := range keys {
		out = appendStat(out, time.Unix(max(k.minute, midnight)*60, 0), k.route, k.job, &cells[i])
	}
	return out
}

func appendStat(b []byte, minute time.Time, route string, job bool, c *statCell) []byte {
	b = append(b, `{"time":"`...)
	b = minute.UTC().AppendFormat(b, time.RFC3339)
	b = append(b, `","route":`...)
	b = appendJSONString(b, route)
	if job {
		b = append(b, `,"job":true`...)
	}
	b = append(b, `,"n":`...)
	b = strconv.AppendInt(b, c.n, 10)
	b = append(b, `,"failed":`...)
	b = strconv.AppendInt(b, c.failed, 10)
	b = append(b, `,"slow":`...)
	b = strconv.AppendInt(b, c.slow, 10)
	if c.s2xx > 0 {
		b = append(b, `,"s2":`...)
		b = strconv.AppendInt(b, c.s2xx, 10)
	}
	if c.s3xx > 0 {
		b = append(b, `,"s3":`...)
		b = strconv.AppendInt(b, c.s3xx, 10)
	}
	if c.s4xx > 0 {
		b = append(b, `,"s4":`...)
		b = strconv.AppendInt(b, c.s4xx, 10)
	}
	if c.s5xx > 0 {
		b = append(b, `,"s5":`...)
		b = strconv.AppendInt(b, c.s5xx, 10)
	}
	if c.release != "" {
		b = append(b, `,"rel":`...)
		b = appendJSONString(b, c.release)
	}
	b = append(b, `,"sum_us":`...)
	b = strconv.AppendInt(b, c.sum.Microseconds(), 10)
	b = append(b, `,"h":[`...)
	last := statBuckets - 1
	for last > 0 && c.h[last] == 0 {
		last--
	}
	for i := 0; i <= last; i++ {
		if i > 0 {
			b = append(b, ',')
		}
		b = strconv.AppendInt(b, c.h[i], 10)
	}
	return append(b, "]}\n"...)
}
