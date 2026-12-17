package live_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/DonaldMurillo/gofastr/core-ui/live"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
)

// fakeLive is a test server that speaks the live-data wire format
// (docs/proposals live-data contracts, section 3.4) the way
// framework/live will: one SSE stream per page whose first frame names
// the connection, stale frames that carry only subscription numbers, a
// sync that registers then reads, and a mutation endpoint that answers
// 200, 409 or 4xx. Records are issues with a priority and a status;
// versions are "v<n>". A write conflicts only when its field changed
// after the version it was based on.
type fakeLive struct {
	t   *testing.T
	srv *httptest.Server

	mu      sync.Mutex
	recs    map[string]*fakeRec
	order   []string
	conns   map[string]*fakeConn
	nconn   int
	syncs   []syncReq
	muts    []mutReq
	modules []string
	body    func(f *fakeLive) string
	// mutHook decides the i-th mutation's fate before it is applied:
	// a gate the handler waits on (nil: none) and a status to answer
	// with instead of applying it (0: apply).
	mutHook func(i int, m mutReq) (gate chan struct{}, status int)
	// syncHook runs after a sync computed its answer and before it is
	// written: a gate the handler waits on (nil: none).
	syncHook func(i int) chan struct{}
	// bodyHook runs after a sync wrote its status and headers and
	// before its body: a gate the handler waits on (nil: none).
	bodyHook func(i int) chan struct{}
	// mutAfter runs after a mutation is applied and before it answers,
	// under the lock: another session's write lands in between.
	mutAfter func(i int)
	// maxSubs answers 413 to a sync naming more regions (0: no bound).
	maxSubs int
	// refuse answers 413 to a sync it returns true for.
	refuse func(req syncReq) bool
	// status, when it returns non-zero, answers a sync with that status.
	status func(req syncReq) int
	// over counts the sync bodies past framework/live's 64 KiB.
	over int
	// arrived and answered time each sync, by index.
	arrived, answered map[int]time.Time
	// hash makes versions unordered, the way a row without updated_at
	// gets them: each later version sorts lower as a string.
	hash bool
	// prefix starts each ordered version: "v" (updated_at) when empty,
	// or "w" (a version column).
	prefix string
	// ackHook runs after a mutation is applied and its stale frames
	// sent, before it answers: a gate the handler waits on (nil: none).
	ackHook func(i int) chan struct{}
	// bare answers a committed write without cur, as framework/live
	// does when its read after the commit fails.
	bare bool
	// noOwn answers a committed write with cur but an empty v, as
	// framework/live does when the version read inside the commit fails.
	noOwn bool
	// keep applies a write without moving the record's version, as a
	// write that leaves updated_at alone does.
	keep bool
	// aborted holds the bodies of writes answered with a dropped
	// connection; a browser retry of one, the same body, is dropped too.
	aborted map[string]bool
	// quit releases every held handler when the test ends, so a test
	// that fails while a request is held never hangs the server's Close.
	quit chan struct{}
}

// ver is the version string of revision n.
func (f *fakeLive) ver(n int) string {
	if f.hash {
		return fmt.Sprintf("h%04x", 0xffff-n)
	}
	return f.pre() + strconv.Itoa(n)
}

func (f *fakeLive) pre() string {
	if f.prefix == "" {
		return "v"
	}
	return f.prefix
}

// num is the revision a version string names, 0 when it names none.
func (f *fakeLive) num(v string) int {
	if f.hash {
		n, err := strconv.ParseInt(strings.TrimPrefix(v, "h"), 16, 32)
		if err != nil || !strings.HasPrefix(v, "h") {
			return 0
		}
		return 0xffff - int(n)
	}
	n, _ := strconv.Atoi(strings.TrimPrefix(v, f.pre()))
	return n
}

type fakeRec struct {
	id      string
	v       int
	f       map[string]string
	changed map[string]int
}

type fakeConn struct {
	id     string
	frames chan string
	next   int
	subs   map[int]string
	done   chan struct{}
}

type syncReq struct {
	C    string `json:"c"`
	G    uint64 `json:"g"`
	Subs []struct {
		I   int    `json:"i"`
		D   string `json:"d"`
		Tag string `json:"tag"`
	} `json:"subs"`
	Recs   map[string]map[string]string `json:"recs"`
	Fields map[string][]string          `json:"fields"`
	Drop   []int                        `json:"drop"`
}

// mutReq is a mutation body as the server reads it: strictly, so a field
// the server does not take fails here as it would there.
type mutReq struct {
	Name   string   `json:"-"`
	E      string   `json:"e"`
	ID     string   `json:"id"`
	Field  string   `json:"field"`
	Value  string   `json:"value"`
	V      string   `json:"v"`
	Fs     []string `json:"fs"`
	Conn   string   `json:"-"`
	CSRF   string   `json:"-"`
	Status int      `json:"-"`
}

// same names a write by its body, which a browser retry repeats.
func (m mutReq) same() string {
	return strings.Join([]string{m.E, m.ID, m.Field, m.Value, m.V}, "|")
}

func newFake(t *testing.T, body func(f *fakeLive) string) *fakeLive {
	t.Helper()
	f := &fakeLive{t: t, recs: map[string]*fakeRec{}, conns: map[string]*fakeConn{}, body: body, quit: make(chan struct{})}
	for _, id := range []string{"42", "43"} {
		f.recs[id] = &fakeRec{id: id, v: 3, f: map[string]string{"priority": "high", "status": "open"}, changed: map[string]int{}}
		f.order = append(f.order, id)
	}
	js, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		f.mu.Lock()
		f.modules = append(f.modules, name)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/javascript")
		if src, ok := runtime.Module(name); ok {
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/s.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		w.Write([]byte(`#scroller{height:40px;overflow:auto}.tall{height:400px}`))
	})
	mux.HandleFunc("/__gofastr/sse", f.stream)
	mux.HandleFunc("/__gofastr/live", f.sync)
	mux.HandleFunc("/__gofastr/live/m/", f.mutate)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/other" {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		b := f.body(f)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><head><title>live</title>`+
			`<meta name="gofastr-sse" content="/__gofastr/sse">`+
			`<meta name="csrf-token" content="tok-1"><link rel="stylesheet" href="/s.css">`+
			`<script type="application/json" id="gofastr-behaviors">%s</script>`+
			`</head><body><main>%s<span id="ready">ready</span></main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`, runtime.BehaviorsJSON(), b)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		close(f.quit)
		f.mu.Lock()
		for _, c := range f.conns {
			select {
			case <-c.done:
			default:
				close(c.done)
			}
		}
		f.mu.Unlock()
		f.srv.Close()
	})
	return f
}

// field renders one record field the way Field.Render will.
func (f *fakeLive) field(id, col string) string {
	r := f.recs[id]
	return fmt.Sprintf(`<span class="fld" data-cui-live-field="issues.%s" data-cui-live-id="%s" data-cui-live-version="%s">%s</span>`,
		col, id, f.ver(r.v), html.EscapeString(r.f[col]))
}

// option renders a write trigger the way Field.Option will.
func (f *fakeLive) option(id, col, value string) string {
	r := f.recs[id]
	return fmt.Sprintf(`<button type="button" id="%s-%s-%s" data-cui-live-m="set-%s" data-cui-live-set="issues.%s" data-cui-live-id="%s" data-cui-live-value="%s" data-cui-live-html="%s" data-cui-live-version="%s">%s</button>`,
		col, id, value, col, col, id, value, html.EscapeString(value), f.ver(r.v), value)
}

// regionHTML renders a region's content by descriptor. "list" is every
// live record with its fields, priority options and a summary line.
func (f *fakeLive) regionHTML(d string) (string, bool) {
	switch {
	case d == "list":
		return f.listHTML(), true
	case d == "sum":
		// Content without versions, so a change back renders the same tag.
		return fmt.Sprintf(`<p id="sum">urgent: %d</p><input id="note" type="text" value="">`, f.urgent()), true
	case d == "sort":
		return f.sortHTML(), true
	case strings.HasPrefix(d, "count-"):
		return fmt.Sprintf(`<span class="count">%d</span>`, len(f.recs)), true
	}
	return "", false
}

func (f *fakeLive) listHTML() string {
	var b strings.Builder
	for _, id := range f.order {
		if _, ok := f.recs[id]; !ok {
			continue
		}
		fmt.Fprintf(&b, `<li id="row-%s">%s %s`, id, f.field(id, "priority"), f.field(id, "status"))
		for _, v := range []string{"low", "medium", "high", "urgent"} {
			b.WriteString(f.option(id, "priority", v))
		}
		b.WriteString(`</li>`)
	}
	return fmt.Sprintf(`<p id="sum">urgent: %d</p><ul>%s</ul>`+
		`<input id="note" type="text" value=""><button type="button" id="focusme">Focus</button>`+
		`<details id="more"><summary>More</summary>more</details>`+
		`<div id="scroller"><div class="tall">tall</div></div>`, f.urgent(), b.String())
}

// sortHTML is a sortable list the way ui.SortableList renders one with
// InteractiveItems (rows keyed, each with a grip button and no id) and
// a write trigger the way Field.Option renders one (no id either).
func (f *fakeLive) sortHTML() string {
	var b strings.Builder
	for _, id := range f.order {
		if r, ok := f.recs[id]; ok {
			fmt.Fprintf(&b, `<li data-hui-sort-key="%s"><button type="button" data-hui-sortable-grip aria-label="Move %s">::</button> %s</li>`, id, id, html.EscapeString(r.f["priority"]))
		}
	}
	opt := strings.Replace(f.option("42", "priority", "urgent"), ` id="priority-42-urgent"`, "", 1)
	return `<ul>` + b.String() + `</ul>` + opt
}

// urgent counts the records whose priority is urgent.
func (f *fakeLive) urgent() int {
	n := 0
	for _, r := range f.recs {
		if r.f["priority"] == "urgent" {
			n++
		}
	}
	return n
}

func tagOf(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:4])
}

// region renders a region wrapper with its descriptor and tag.
func (f *fakeLive) region(id, d string) string {
	h, _ := f.regionHTML(d)
	return fmt.Sprintf(`<section id="%s" data-cui-live="%s" data-cui-live-tag="%s">%s</section>`, id, d, tagOf(h), h)
}

func (f *fakeLive) stream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no flush", 500)
		return
	}
	f.mu.Lock()
	f.nconn++
	c := &fakeConn{id: "k" + strconv.Itoa(f.nconn), frames: make(chan string, 1024), subs: map[int]string{}, done: make(chan struct{})}
	f.conns[c.id] = c
	f.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	c.next = 1
	fmt.Fprintf(w, "id: 1\nevent: live\ndata: {\"c\":%q}\n\n", c.id)
	fl.Flush()
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		select {
		case fr := <-c.frames:
			fmt.Fprint(w, fr)
			fl.Flush()
		case <-tick.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case <-c.done:
			return
		case <-r.Context().Done():
			return
		}
	}
}

// send queues one frame on c; skip ids first when skip > 0. Callers
// hold f.mu.
func (c *fakeConn) send(event, data string, skip int) {
	c.next += 1 + skip
	c.frames <- fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", c.next, event, data)
}

// notify sends a stale frame to every connection: every subscription
// it holds, and 0 for its held records. Origin, the connection that
// wrote, gets its regions only: its write's answer carries the record,
// as framework/live does.
func (f *fakeLive) notify(origin string) {
	for id, c := range f.conns {
		nums := []int{}
		for n := range c.subs {
			nums = append(nums, n)
		}
		sort.Ints(nums)
		if id != origin {
			nums = append([]int{0}, nums...)
		}
		if len(nums) == 0 {
			continue
		}
		b, _ := json.Marshal(map[string]any{"s": nums})
		c.send("live", string(b), 0)
	}
}

func (f *fakeLive) sync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", 405)
		return
	}
	var req syncReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			f.mu.Lock()
			f.over++
			f.mu.Unlock()
			http.Error(w, `{"error":"too large"}`, http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, err.Error(), 400)
		return
	}
	f.mu.Lock()
	i := len(f.syncs)
	f.syncs = append(f.syncs, req)
	f.stamp(&f.arrived, i)
	defer func() {
		f.mu.Lock()
		f.stamp(&f.answered, i)
		f.mu.Unlock()
	}()
	out, code := f.syncAnswer(req)
	hook, body := f.syncHook, f.bodyHook
	f.mu.Unlock()
	if gate := callGate(hook, i); gate != nil {
		f.hold(gate)
	}
	if code != 0 {
		http.Error(w, out["error"].(string), code)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if gate := callGate(body, i); gate != nil {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		f.hold(gate)
	}
	json.NewEncoder(w).Encode(out)
}

func callGate(hook func(int) chan struct{}, i int) chan struct{} {
	if hook == nil {
		return nil
	}
	return hook(i)
}

// syncAnswer applies req to its connection and builds the answer, or
// an error body and status. Callers hold f.mu.
func (f *fakeLive) syncAnswer(req syncReq) (map[string]any, int) {
	if f.status != nil {
		if code := f.status(req); code != 0 {
			return map[string]any{"error": `{"error":"failed"}`}, code
		}
	}
	// framework/live's bounds: 256 regions and 256 drops a sync.
	if len(req.Subs) > 256 || len(req.Drop) > 256 || f.maxSubs > 0 && len(req.Subs) > f.maxSubs || f.refuse != nil && f.refuse(req) {
		return map[string]any{"error": `{"error":"too many regions"}`}, http.StatusRequestEntityTooLarge
	}
	c := f.conns[req.C]
	if c == nil {
		return map[string]any{"error": `{"error":"unknown connection"}`}, 400
	}
	for _, n := range req.Drop {
		delete(c.subs, n)
	}
	out := map[string]any{"subs": f.readRegions(c, req)}
	recs, lost := f.readRecords(req)
	out["recs"] = recs
	if len(lost) > 0 {
		out["lost"] = lost
	}
	if gone := goneOf(c, req); len(gone) > 0 {
		out["gone"] = gone
	}
	return out, 0
}

// readRegions registers each region the sync names on c, then answers
// those whose tag moved. Unknown descriptors are left for goneOf.
func (f *fakeLive) readRegions(c *fakeConn, req syncReq) map[string]any {
	subs := map[string]any{}
	for _, s := range req.Subs {
		h, ok := f.regionHTML(s.D)
		if !ok {
			continue
		}
		c.subs[s.I] = s.D
		if t := tagOf(h); t != s.Tag {
			subs[strconv.Itoa(s.I)] = map[string]string{"tag": t, "html": h}
		}
	}
	return subs
}

// goneOf lists the regions whose descriptor the server will not render
// and forgets them on c.
func goneOf(c *fakeConn, req syncReq) []int {
	var gone []int
	for _, s := range req.Subs {
		if _, ok := c.subs[s.I]; !ok {
			gone = append(gone, s.I)
		}
	}
	return gone
}

// readRecords answers every held record whose version moved, with the
// fields the page shows, and lists the ones that no longer exist.
func (f *fakeLive) readRecords(req syncReq) (map[string]any, map[string][]string) {
	recs := map[string]any{}
	lost := map[string][]string{}
	for e, ids := range req.Recs {
		got := map[string]any{}
		for id, v := range ids {
			rec, ok := f.recs[id]
			if !ok || e != "issues" {
				lost[e] = append(lost[e], id)
			} else if v != f.ver(rec.v) {
				got[id] = map[string]any{"v": f.ver(rec.v), "f": f.fieldsOf(rec, req.Fields[e])}
			}
		}
		if len(got) > 0 {
			recs[e] = got
		}
	}
	return recs, lost
}

func (f *fakeLive) fieldsOf(rec *fakeRec, cols []string) map[string]string {
	fl := map[string]string{}
	for _, col := range cols {
		fl[col] = html.EscapeString(rec.f[col])
	}
	return fl
}

func (f *fakeLive) mutate(w http.ResponseWriter, r *http.Request) {
	var m mutReq
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	m.Name = strings.TrimPrefix(r.URL.Path, "/__gofastr/live/m/")
	m.Conn = r.Header.Get("X-Gofastr-Live")
	m.CSRF = r.Header.Get("X-CSRF-Token")
	f.mu.Lock()
	i := len(f.muts)
	f.muts = append(f.muts, m)
	hook := f.mutHook
	f.mu.Unlock()
	status := 0
	if hook != nil {
		var gate chan struct{}
		gate, status = hook(i, m)
		if gate != nil {
			f.hold(gate)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	answer := func(code int, v any) {
		f.muts[i].Status = code
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	if code, body := f.refuseMut(i, m, status); code != 0 {
		answer(code, body)
		return
	}
	rec := f.recs[m.ID]
	own := f.commit(i, m, rec, status)
	// v is the version this write committed; cur the record as the
	// caller reads it now, which another session may have moved since.
	if f.bare {
		answer(200, map[string]any{"v": f.ver(own)})
		return
	}
	if f.noOwn {
		answer(200, map[string]any{"v": "", "cur": map[string]any{"v": f.ver(rec.v), "f": f.fieldsOf(rec, append([]string{m.Field}, m.Fs...))}})
		return
	}
	// cur renders the written field and every one the page holds.
	answer(200, map[string]any{"v": f.ver(own), "cur": map[string]any{"v": f.ver(rec.v), "f": f.fieldsOf(rec, append([]string{m.Field}, m.Fs...))}})
}

// refuseMut answers a write that commits nothing: a retry of one whose
// answer was dropped, a refusal from mutHook, a missing record or a
// stale base. Callers hold f.mu.
func (f *fakeLive) refuseMut(i int, m mutReq, status int) (int, any) {
	if f.aborted[m.same()] {
		f.muts[i].Status = statusAbort
		panic(http.ErrAbortHandler)
	}
	if status > 0 {
		return status, map[string]any{"success": false, "error": "refused", "code": "refused"}
	}
	rec, ok := f.recs[m.ID]
	if !ok {
		return 404, map[string]any{"success": false, "error": "not found", "code": "not_found"}
	}
	if rec.changed[m.Field] > f.num(m.V) {
		return 409, map[string]any{"v": f.ver(rec.v), "f": map[string]string{m.Field: html.EscapeString(rec.f[m.Field])}, "error": "Updated elsewhere"}
	}
	return 0, nil
}

// commit applies the write and tells the other connections, then runs
// the hooks that drop or hold its answer. It returns the version the
// write committed. Callers hold f.mu.
func (f *fakeLive) commit(i int, m mutReq, rec *fakeRec, status int) int {
	rec.f[m.Field] = m.Value
	if !f.keep {
		rec.v++
		rec.changed[m.Field] = rec.v
	}
	own := rec.v
	f.notify(m.Conn)
	if f.mutAfter != nil {
		f.mutAfter(i)
	}
	if status == statusAbort {
		// Committed, but the answer never arrives.
		f.muts[i].Status = statusAbort
		if f.aborted == nil {
			f.aborted = map[string]bool{}
		}
		f.aborted[m.same()] = true
		panic(http.ErrAbortHandler)
	}
	if gate := callGate(f.ackHook, i); gate != nil {
		f.mu.Unlock()
		f.hold(gate)
		f.mu.Lock()
	}
	return own
}

func (f *fakeLive) hold(gate chan struct{}) {
	select {
	case <-gate:
	case <-f.quit:
	}
}

// statusAbort, from mutHook, applies the write and then drops the
// connection without an answer.
const statusAbort = -1

// set changes a record as another session would, and tells every
// connection when notify is true.
func (f *fakeLive) set(id, col, value string, notify bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setLocked(id, col, value, notify)
}

// setLocked is set for a caller that holds f.mu.
func (f *fakeLive) setLocked(id, col, value string, notify bool) {
	rec := f.recs[id]
	rec.f[col] = value
	rec.v++
	rec.changed[col] = rec.v
	if notify {
		f.notify("")
	}
}

func (f *fakeLive) remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.recs, id)
	f.notify("")
}

func (f *fakeLive) syncCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.syncs)
}

// stamp records now as sync i's time in *m. Callers hold f.mu.
func (f *fakeLive) stamp(m *map[int]time.Time, i int) {
	if *m == nil {
		*m = map[int]time.Time{}
	}
	(*m)[i] = time.Now()
}

// times returns when sync i arrived and when sync j was answered.
func (f *fakeLive) times(i, j int) (time.Time, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.arrived[i], f.answered[j]
}

func (f *fakeLive) syncAt(i int) syncReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.syncs[i]
}

func (f *fakeLive) mutations() []mutReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]mutReq(nil), f.muts...)
}

func (f *fakeLive) loaded(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.modules {
		if m == name {
			return true
		}
	}
	return false
}

// eachConn runs fn on every open connection under the lock.
func (f *fakeLive) eachConn(fn func(c *fakeConn)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		fn(c)
	}
}

// waitFor polls cond for up to 15 seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
