package load

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Live fields and writes: the headless copy of what core-ui/live keeps per
// record (live.js) and how live-write posts one (livewrite.js), for the
// issue screen of the optimistic-contention workload. A record holds the
// newest version known and each field's confirmed HTML and version. A
// field moves only to a newer version, or, for a write's own answer, to
// the same one, so a late answer never undoes a newer one.

// liveRecordVersion is one record in a sync's or a write's answer.
type liveRecordVersion struct {
	V string            `json:"v"`
	F map[string]string `json:"f"`
}

type liveSlot struct{ html, v string }

// liveRec is one record the page shows. n counts versions that arrived
// from elsewhere; u marks one that arrived while a write was in flight,
// with p the version the page showed before it. rt is its record tag; hit
// puts it in the next sync.
type liveRec struct {
	e, id string
	rt    string
	hit   bool
	v     string
	n     int
	fly   bool
	u     bool
	p     string
	f     map[string]*liveSlot
}

// liveOption is a write trigger: Field.Option's attributes.
type liveOption struct{ m, set, id, value, version, html string }

const liveMaxRecs = 1024 // ALL in live.js and the server's bound

var (
	liveFieldRe  = regexp.MustCompile(`<span [^>]*data-cui-live-field="[^"]*"[^>]*>([^<]*)</span>`)
	liveOptionRe = regexp.MustCompile(`<button [^>]*data-cui-live-m="[^"]*"[^>]*>`)
	tagAttrRe    = regexp.MustCompile(`([a-z][a-z-]*)="([^"]*)"`)
	ordVersion   = regexp.MustCompile(`^[vw]\d+$`)
)

func tagAttrs(tag string) map[string]string {
	out := map[string]string{}
	for _, m := range tagAttrRe.FindAllStringSubmatch(tag, -1) {
		out[m[1]] = html.UnescapeString(m[2])
	}
	return out
}

// newerVersion reports whether a is newer than b, as live.js decides:
// "v" or "w" and digits order as numbers against the same prefix; any
// other pair has no order, and a version that differs counts as newer.
func newerVersion(a, b string) bool {
	if b == "" {
		return a != ""
	}
	if a == "" || a == b {
		return false
	}
	if !ordVersion.MatchString(a) || !ordVersion.MatchString(b) || a[0] != b[0] {
		return true
	}
	return len(a) > len(b) || len(a) == len(b) && a > b
}

// versionNumber is the counter of a "w" version, 0 for any other.
func versionNumber(v string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(v, "w"))
	if !strings.HasPrefix(v, "w") {
		return 0
	}
	return n
}

func (l *liveState) rec(e, id string) (*liveRec, bool) {
	if l.recs == nil {
		l.recs = map[string]*liveRec{}
	}
	k := e + "#" + id
	r, ok := l.recs[k]
	if !ok {
		r = &liveRec{e: e, id: id, f: map[string]*liveSlot{}}
		l.recs[k] = r
	}
	return r, ok
}

func (r *liveRec) slot(col string) *liveSlot {
	s := r.f[col]
	if s == nil {
		s = &liveSlot{}
		r.f[col] = s
	}
	return s
}

// raise moves the record's version forward. A remote one that arrives
// during a write stays unseen behind the write's prediction.
func (r *liveRec) raise(v string, remote bool) {
	if !newerVersion(v, r.v) {
		return
	}
	if remote {
		if r.fly {
			if !r.u {
				r.u, r.p = true, r.v
			}
		} else {
			r.n++
		}
	}
	r.v = v
}

// learn takes {v, f} from a sync or a write's answer.
func (r *liveRec) learn(x liveRecordVersion, remote, eq bool) {
	if x.V == "" {
		return
	}
	for col, h := range x.F {
		s := r.slot(col)
		if s.v == "" && s.html == "" || newerVersion(x.V, s.v) || eq && !newerVersion(s.v, x.V) {
			s.html, s.v = h, x.V
		}
	}
	r.raise(x.V, remote)
}

// liveFields adopts the live fields and write triggers of a page. Called
// with c.mu held.
func (c *client) liveFields(page string) {
	l := &c.live
	for _, m := range liveFieldRe.FindAllStringSubmatch(page, -1) {
		a := tagAttrs(m[0])
		e, col, ok := strings.Cut(a["data-cui-live-field"], ".")
		id := a["data-cui-live-id"]
		if !ok || id == "" {
			continue
		}
		l.on = true
		r, known := l.rec(e, id)
		if rt := a["data-cui-live-rt"]; rt != "" {
			r.rt = rt
		}
		s, v := r.slot(col), a["data-cui-live-version"]
		if s.v == "" && s.html == "" || ordVersion.MatchString(v) && newerVersion(v, s.v) {
			s.html, s.v = html.UnescapeString(m[1]), v
			r.raise(v, known)
		}
	}
	l.options = l.options[:0]
	for _, tag := range liveOptionRe.FindAllString(page, -1) {
		a := tagAttrs(tag)
		l.options = append(l.options, liveOption{m: a["data-cui-live-m"], set: a["data-cui-live-set"], id: a["data-cui-live-id"],
			value: a["data-cui-live-value"], version: a["data-cui-live-version"], html: a["data-cui-live-html"]})
	}
}

// heldRecords takes the records a bump reached into the next sync, at
// the oldest version one of its fields shows, so a field left behind is
// refreshed. Past liveMaxRecs the rest wait for the sync after. Called
// with c.mu held.
func (c *client) heldRecords() (map[string]map[string]string, map[string][]string, []*liveRec) {
	held, fields := map[string]map[string]string{}, map[string][]string{}
	var took []*liveRec
	for _, r := range c.live.recs {
		if !r.hit {
			continue
		}
		if len(took) >= liveMaxRecs {
			c.live.need = true
			break
		}
		r.hit = false
		took = append(took, r)
		if held[r.e] == nil {
			held[r.e] = map[string]string{}
		}
		held[r.e][r.id] = r.oldest()
		for col := range r.f {
			if !contains(fields[r.e], col) {
				fields[r.e] = append(fields[r.e], col)
			}
		}
	}
	return held, fields, took
}

// oldest is the oldest version one of the record's fields shows, or the
// record's own when none lags.
func (r *liveRec) oldest() string {
	v := r.v
	for _, s := range r.f {
		if s.v != "" && s.v != r.v && newerVersion(v, s.v) {
			v = s.v
		}
	}
	return v
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// takeRecords applies a sync's records: newer versions move the fields, a
// lost record leaves the page. Called with c.mu held.
func (c *client) takeRecords(ans syncAnswer, _ time.Time) {
	l := &c.live
	for e, ids := range ans.Recs {
		for id, x := range ids {
			if r := l.recs[e+"#"+id]; r != nil {
				r.learn(x, true, false)
			}
		}
	}
	for e, ids := range ans.Lost {
		for _, id := range ids {
			delete(l.recs, e+"#"+id)
		}
	}
}

// liveWrite is one write's outcome.
type liveWrite struct {
	status  int
	version int // the version it committed, 0 unless it did
	err     error
}

// liveAnswer is a mutation's answer: v and cur on a 200, v and f on a 409.
type liveAnswer struct {
	V   string             `json:"v"`
	Cur *liveRecordVersion `json:"cur"`
	F   map[string]string  `json:"f"`
}

// write posts the trigger for column=value of record e#id with the
// version the page shows, and applies the answer as live-write does.
func (c *client) write(ctx context.Context, e, id, column, value string) liveWrite {
	c.mu.Lock()
	r, opt, base := c.startWrite(e, id, column, value)
	want, csrf := c.liveWant(), c.live.csrf
	c.mu.Unlock()
	if opt == nil {
		return liveWrite{err: errNoTrigger}
	}

	key := make([]byte, 12)
	_, _ = rand.Read(key)
	k := hex.EncodeToString(key)
	status, body, err := c.postMutation(ctx, opt.m, map[string]string{"e": e, "id": id, "field": column, "value": value, "v": base}, want, csrf, k)

	var d liveAnswer
	// An answer that does not parse is no answer: the write may have
	// committed, so the page syncs.
	if err == nil && (status == http.StatusOK || status == http.StatusConflict) {
		if perr := json.Unmarshal(body, &d); perr != nil {
			err = fmt.Errorf("mutation answer: %w", perr)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.endWrite(r, status, d, err)
}

// startWrite finds the trigger for column=value and marks the record in
// flight, returning the version the write is based on. Called with c.mu
// held.
func (c *client) startWrite(e, id, column, value string) (*liveRec, *liveOption, string) {
	l := &c.live
	var opt *liveOption
	for i := range l.options {
		o := &l.options[i]
		if o.set == e+"."+column && o.id == id && o.value == value {
			opt = o
		}
	}
	if opt == nil {
		return nil, nil, ""
	}
	r, _ := l.rec(e, id)
	// A trigger's version counts only for a record the page knows
	// nothing of; the base is the version the page shows.
	if r.v == "" {
		r.raise(opt.version, false)
	}
	base := r.v
	if r.u {
		base = r.p
	}
	r.fly = true
	return r, opt, base
}

// endWrite applies a write's answer to its record. Called with c.mu held.
func (c *client) endWrite(r *liveRec, status int, d liveAnswer, err error) liveWrite {
	r.fly = false
	ok := err == nil && status == http.StatusOK
	own := ""
	if ok {
		own = d.V
		r.raise(own, false)
	}
	if r.u && (own == "" || newerVersion(r.v, own)) {
		r.n++
	}
	r.u = false
	switch {
	case ok && d.Cur != nil:
		r.learn(*d.Cur, newerVersion(d.Cur.V, own), true)
	case status == http.StatusConflict:
		r.learn(liveRecordVersion{V: d.V, F: d.F}, true, true)
	}
	// No answer, a server failure, or an ack without the record or its
	// own version: the write may have committed unseen, so sync again.
	if err != nil || status >= 500 || ok && (d.Cur == nil || own == "") {
		c.live.all, c.live.need = true, true
		for _, x := range c.live.recs {
			x.hit = true
		}
		c.kickLocked()
	}
	out := liveWrite{status: status, err: err}
	if ok {
		out.version = versionNumber(own)
	}
	return out
}

func (c *client) postMutation(ctx context.Context, m string, body map[string]string, want, csrf, key string) (int, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.root+"/__gofastr/live/m/"+m, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	if want != "" {
		req.Header.Set(liveWantHeader, want)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	c.authorize(req)
	res, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	if want != "" {
		c.liveReceipt(res.Header.Get(liveChangesHeader))
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, raw, err
}
