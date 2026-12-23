package live_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/DonaldMurillo/gofastr/core-ui/live"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
)

// fakeLive is a test server that speaks the live-data wire format
// (framework/docs/content/live-data.md) the way framework/live does:
// one SSE stream per page that joins the addresses its j parameter
// names and answers a ready frame, batch frames naming the addresses
// and record tags a commit bumped, a stateless sync that reads regions,
// records and channel values as the viewer, and a mutation endpoint that
// answers 200, 409 or 4xx with a receipt of its commit. Records are
// issues with a priority and a status, on the address "issues"; their
// tags are "t<id>"; versions are "v<n>". A write conflicts only when its
// field changed after the version it was based on.
type fakeLive struct {
	t   *testing.T
	srv *httptest.Server

	mu      sync.Mutex
	recs    map[string]*fakeRec
	order   []string
	conns   map[string]*fakeConn
	nconn   int
	ncommit int
	syncs   []syncReq
	muts    []mutReq
	modules []string
	body    func(f *fakeLive) string
	// deny refuses addr to the viewer: at join, in a sync and in a
	// receipt.
	deny func(viewer, addr string) bool
	// tabs is the tag the page's stream address carries, under which tabs
	// share one stream (empty: none). moved answers a stream that the
	// browser's viewer is not the one of the tag.
	tabs  string
	moved bool
	// busy answers this many streams 429 before they count.
	busy int
	// vals holds each value channel's revision and object.
	vals map[string]*fakeVal
	// admitHook holds a stream's admission, before its ready frame: a
	// gate the handler waits on (nil: none).
	admitHook func(i int) chan struct{}
	// moduleHook holds the runtime module it names: a gate the handler
	// waits on (nil: none).
	moduleHook func(name string) chan struct{}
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
	// ackHook runs after a mutation is applied and its frames sent,
	// before it answers: a gate the handler waits on (nil: none).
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
	// noReceipt answers writes without the receipt header, so the page
	// hears its own write only on its stream.
	noReceipt bool
	// quiet sends a write's bump on no stream, so the page hears it only
	// through its receipt.
	quiet bool
	// keepLost answers a held record the fake does not know as unchanged,
	// not lost, so its element stays on the page.
	keepLost bool
	// aborted holds the bodies of writes answered with a dropped
	// connection; a browser retry of one, the same body, is dropped too.
	aborted map[string]bool
	// quit releases every held handler when the test ends, so a test
	// that fails while a request is held never hangs the server's Close.
	quit chan struct{}
}

type fakeVal struct {
	rev uint64
	obj map[string]any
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
	joined []string
	done   chan struct{}
	ended  bool // its handler returned: the stream is closed
}

type syncRegion struct {
	I   int    `json:"i"`
	D   string `json:"d"`
	Tag string `json:"tag"`
}

type syncReq struct {
	Viewer  string                       `json:"-"`
	Regions []syncRegion                 `json:"regions"`
	Recs    map[string]map[string]string `json:"recs"`
	Fields  map[string][]string          `json:"fields"`
	Values  []string                     `json:"values"`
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
	Want   []string `json:"-"`
	CSRF   string   `json:"-"`
	Status int      `json:"-"`
}

// same names a write by its body, which a browser retry repeats.
func (m mutReq) same() string {
	return strings.Join([]string{m.E, m.ID, m.Field, m.Value, m.V}, "|")
}

func newFake(t *testing.T, body func(f *fakeLive) string) *fakeLive {
	t.Helper()
	f := &fakeLive{t: t, recs: map[string]*fakeRec{}, conns: map[string]*fakeConn{}, vals: map[string]*fakeVal{}, body: body, quit: make(chan struct{})}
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
	mux.HandleFunc("/__gofastr/runtime/", f.module)
	mux.HandleFunc("/s.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		w.Write([]byte(`#scroller{height:40px;overflow:auto}.tall{height:400px}`))
	})
	mux.HandleFunc("/__gofastr/sse", f.stream)
	mux.HandleFunc("/__gofastr/live", f.sync)
	mux.HandleFunc("/__gofastr/live/m/", f.mutate)
	// /echo answers a write with the receipt its h parameter holds.
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gofastr-Live-Changes", r.URL.Query().Get("h"))
		w.Write([]byte("{}"))
	})
	mux.HandleFunc("/", f.page)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.shutdown)
	return f
}

// module serves a runtime module by name, first holding it on the gate
// moduleHook returns for it.
func (f *fakeLive) module(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
	f.mu.Lock()
	f.modules = append(f.modules, name)
	hook := f.moduleHook
	f.mu.Unlock()
	if hook != nil {
		if gate := hook(name); gate != nil {
			f.hold(gate)
		}
	}
	w.Header().Set("Content-Type", "application/javascript")
	if src, ok := runtime.Module(name); ok {
		w.Write([]byte(src))
		return
	}
	http.NotFound(w, r)
}

// snapshotBody renders the page body from the fake's state under its
// lock; the body funcs are the test's own and only format that state.
func (f *fakeLive) snapshotBody() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.body(f)
}

// page serves "/" and "/other": the body around the runtime and the
// stream's meta tag.
func (f *fakeLive) page(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/other" {
		http.NotFound(w, r)
		return
	}
	body := f.snapshotBody()
	f.mu.Lock()
	tab := f.tabs
	f.mu.Unlock()
	if tab != "" {
		tab = "&amp;tab=" + tab
	}
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprintf(w, `<!doctype html><html><head><title>live</title>`+
		`<meta name="gofastr-sse" content="/__gofastr/sse?session=s1%s">`+
		`<meta name="csrf-token" content="tok-1"><link rel="stylesheet" href="/s.css">`+
		`<script type="application/json" id="gofastr-behaviors">%s</script>`+
		`</head><body><main>%s<span id="ready">ready</span></main>`+
		`<script src="/__gofastr/runtime.js"></script></body></html>`, tab, runtime.BehaviorsJSON(), body)
}

// shutdown releases every held handler, ends every open stream and
// closes the server.
func (f *fakeLive) shutdown() {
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
}

// issues is the address every record write bumps.
const issues = "issues"

// tag is a record's tag.
func tag(id string) string { return "t" + id }

// field renders one record field the way Field.Render does.
func (f *fakeLive) field(id, col string) string {
	r := f.recs[id]
	return fmt.Sprintf(`<span class="fld" data-cui-live-field="issues.%s" data-cui-live-id="%s" data-cui-live-rt="%s" data-cui-live-version="%s">%s</span>`,
		col, id, tag(id), f.ver(r.v), html.EscapeString(r.f[col]))
}

// option renders a write trigger the way Field.Option does.
func (f *fakeLive) option(id, col, value string) string {
	r := f.recs[id]
	return fmt.Sprintf(`<button type="button" id="%s-%s-%s" data-cui-live-m="set-%s" data-cui-live-set="issues.%s" data-cui-live-id="%s" data-cui-live-value="%s" data-cui-live-html="%s" data-cui-live-version="%s">%s</button>`,
		col, id, value, col, col, id, value, html.EscapeString(value), f.ver(r.v), value)
}

// regionHTML renders a region's content by descriptor, its signature
// left out. "list" is every live record with its fields, priority
// options and a summary line.
func (f *fakeLive) regionHTML(d string) (string, bool) {
	d, _, _ = strings.Cut(d, ".")
	switch {
	case d == "list":
		return f.listHTML(), true
	case d == "sum":
		// Content without versions, so a change back renders the same tag.
		return fmt.Sprintf(`<p id="sum">urgent: %d</p><input id="note" type="text" value="">`, f.urgent()), true
	case d == "say":
		return f.sayHTML(), true
	case d == "sort":
		return f.sortHTML(), true
	case d == "feeds":
		// Empty until doc/1 holds a value, then that value's Feed of
		// its title into bench.title.
		if f.vals["doc/1"] == nil {
			return "", true
		}
		return f.feed("doc/1", "title", "bench.title"), true
	case d == "nest":
		return f.nestHTML(), true
	case strings.HasPrefix(d, "count-"):
		return fmt.Sprintf(`<span class="count">%d</span>`, len(f.recs)), true
	case strings.HasPrefix(d, "card-") || strings.HasPrefix(d, "board-"):
		_, id, _ := strings.Cut(d, "-")
		if r, ok := f.recs[id]; ok {
			return fmt.Sprintf(`<b class="card">%s</b>`, html.EscapeString(r.f["priority"])), true
		}
	}
	return "", false
}

// nestHTML is a board region and a field per record, an input that can
// hold the swap, and doc/1's feed once it holds a value.
func (f *fakeLive) nestHTML() string {
	var b strings.Builder
	for _, id := range f.order {
		if _, ok := f.recs[id]; ok {
			b.WriteString(f.region("b"+id, "board-"+id) + f.field(id, "priority"))
		}
	}
	b.WriteString(`<input id="note" type="text" value="">`)
	if f.vals["doc/1"] != nil {
		b.WriteString(f.feed("doc/1", "title", "bench.title"))
	}
	return b.String()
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
		`<details class="add"><summary>Add</summary>one</details><details class="add"><summary>Add</summary>two</details>`+
		`<div id="scroller"><div class="tall">tall</div></div>`, f.urgent(), b.String())
}

// sayHTML is a region that says its count, tells a reader it waits, and
// grows at its top by a tall row per urgent record, above a long list.
func (f *fakeLive) sayHTML() string {
	var b strings.Builder
	fmt.Fprintf(&b, `<p id="sum" data-cui-live-say="%d urgent">urgent: %[1]d</p><p id="held" data-cui-live-held hidden>%[1]d urgent waits.</p>`, f.urgent())
	b.WriteString(`<form id="add" data-cui-rpc="/add" data-cui-rpc-reset><input id="note" name="note" value=""></form>`)
	b.WriteString(strings.Repeat(`<div class="tall">urgent</div>`, f.urgent()))
	for i := range 60 {
		fmt.Fprintf(&b, `<p>Line %d</p>`, i)
	}
	return b.String()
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

// regionAddr is the address region d follows: "card-<id>" follows the
// record's own address, "nest" one of its own, every other region
// "issues".
func regionAddr(d string) string {
	if d == "nest" {
		return d
	}
	if id, ok := strings.CutPrefix(d, "card-"); ok {
		return "card/" + id
	}
	return issues
}

// region renders a region wrapper with its descriptor, address and tag.
// A card or board region shows one record, so it carries the record's
// tag; a board region follows "issues", as a ForRecord card on a board
// does.
func (f *fakeLive) region(id, d string) string {
	h, _ := f.regionHTML(d)
	rt := ""
	if rid, ok := strings.CutPrefix(d, "card-"); ok {
		rt = ` data-cui-live-rt="` + tag(rid) + `"`
	}
	if rid, ok := strings.CutPrefix(d, "board-"); ok {
		rt = ` data-cui-live-rt="` + tag(rid) + `"`
	}
	return fmt.Sprintf(`<section id="%s" data-cui-live="%s" data-cui-live-ch="%s"%s data-cui-live-tag="%s">%s</section>`, id, d, regionAddr(d), rt, tagOf(h), h)
}

// feed renders a Feed of addr's value under key into slice, the way
// live.Feed does.
func (f *fakeLive) feed(addr, key, slice string) string {
	m := map[string]any{"a": addr, "k": key, "s": slice, "v": "0"}
	if v := f.vals[addr]; v != nil {
		m["v"], m["o"] = strconv.FormatUint(v.rev, 10), v.obj
	}
	raw, _ := json.Marshal(m)
	return fmt.Sprintf(`<template data-cui-live-feed="%s" data-cui-live-ch="%s"></template>`, html.EscapeString(string(raw)), addr)
}

// decodeAddrs reads a j parameter or a want header.
func decodeAddrs(s string) []string {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil {
		return nil
	}
	var out []string
	_ = json.Unmarshal(raw, &out)
	return out
}

const viewerHeader = "X-Test-Viewer"

func (f *fakeLive) denied(viewer, addr string) bool { return f.deny != nil && f.deny(viewer, addr) }

func (f *fakeLive) stream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no flush", 500)
		return
	}
	f.mu.Lock()
	if f.busy > 0 {
		f.busy--
		f.mu.Unlock()
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	f.nconn++
	i := f.nconn - 1
	c := &fakeConn{id: "k" + strconv.Itoa(f.nconn), frames: make(chan string, 1024), done: make(chan struct{})}
	hook := f.admitHook
	f.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fmt.Fprint(w, ": connected\n\n")
	fl.Flush()
	defer func() {
		f.mu.Lock()
		c.ended = true
		f.mu.Unlock()
	}()
	if gate := callGate(hook, i); gate != nil {
		f.hold(gate)
	}
	f.mu.Lock()
	denied := []string{}
	for _, a := range decodeAddrs(r.URL.Query().Get("j")) {
		if f.denied(r.Header.Get(viewerHeader), a) {
			denied = append(denied, a)
		} else {
			c.joined = append(c.joined, a)
		}
	}
	f.conns[c.id] = c
	c.next = 1
	ready, _ := json.Marshal(map[string]any{"ready": 1, "denied": denied, "skipped": []string{}, "moved": f.moved})
	fmt.Fprintf(w, "id: 1\nevent: live\ndata: %s\n\n", ready)
	f.mu.Unlock()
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

// live sends frame m to every stream; when addr is set, only to the
// streams that joined it. Callers hold f.mu.
func (f *fakeLive) live(addr string, m any) {
	b, _ := json.Marshal(m)
	for _, c := range f.conns {
		if addr == "" || slices.Contains(c.joined, addr) {
			c.send("live", string(b), 0)
		}
	}
}

// commit names the next commit. Callers hold f.mu.
func (f *fakeLive) commit() string {
	f.ncommit++
	return "x" + strconv.Itoa(f.ncommit)
}

// entry is one batch entry: addr bumped by commit x naming tags r (nil:
// unkeyed).
func entry(addr, x string, r []string) map[string]any {
	e := map[string]any{"k": addr, "x": x}
	if r != nil {
		e["r"] = r
	}
	return e
}

// notify bumps "issues", naming the records ids by their tags, and each
// record's card address, on every stream that joined them; no ids is an
// unkeyed bump. It returns the commit's entries. Callers hold f.mu.
func (f *fakeLive) notify(ids ...string) (string, []map[string]any) {
	x := f.commit()
	var r []string
	for _, id := range ids {
		r = append(r, tag(id))
	}
	entries := []map[string]any{entry(issues, x, r)}
	for _, id := range ids {
		entries = append(entries, entry("card/"+id, x, r))
	}
	if !f.quiet {
		for _, e := range entries {
			f.live(e["k"].(string), map[string]any{"b": []any{e}})
		}
	}
	return x, entries
}

// bump sends one plain bump of addr, by a new commit, to every stream
// that joined it.
func (f *fakeLive) bump(addr string, tags ...string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	x := f.commit()
	var r []string
	if len(tags) > 0 {
		r = tags
	}
	f.live(addr, map[string]any{"b": []any{entry(addr, x, r)}})
	return x
}

// setValue moves addr's value to rev and, when patch is set, sends the
// patch from prev; it returns the commit id.
func (f *fakeLive) setValue(addr string, prev, rev uint64, obj, patch map[string]any) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vals[addr] = &fakeVal{rev: rev, obj: obj}
	x := f.commit()
	if patch != nil {
		f.live(addr, map[string]any{"b": []any{map[string]any{"k": addr, "x": x, "r": []string{}, "pv": strconv.FormatUint(prev, 10), "v": strconv.FormatUint(rev, 10), "p": patch}}})
	}
	return x
}

// clearAddr revokes addr: every stream that joined it gets a clear, and
// later joins and reads are denied.
func (f *fakeLive) clearAddr(addr string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prev := f.deny
	f.deny = func(viewer, a string) bool { return a == addr || prev != nil && prev(viewer, a) }
	for _, c := range f.conns {
		if i := slices.Index(c.joined, addr); i >= 0 {
			c.joined = slices.Delete(c.joined, i, i+1)
			b, _ := json.Marshal(map[string]any{"clear": []string{addr}})
			c.send("live", string(b), 0)
		}
	}
}

func (f *fakeLive) sync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", 405)
		return
	}
	var req syncReq
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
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
	req.Viewer = r.Header.Get(viewerHeader)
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

// syncAnswer builds a sync's answer, or an error body and status.
// Callers hold f.mu.
func (f *fakeLive) syncAnswer(req syncReq) (map[string]any, int) {
	if f.status != nil {
		if code := f.status(req); code != 0 {
			return map[string]any{"error": `{"error":"failed"}`}, code
		}
	}
	// framework/live refuses a sync naming one region and params twice.
	seen := map[string]bool{}
	for _, s := range req.Regions {
		k, _, _ := strings.Cut(s.D, ".")
		if seen[k] {
			return map[string]any{"error": `{"error":"a region listed twice"}`}, http.StatusBadRequest
		}
		seen[k] = true
	}
	// framework/live's bounds: 256 regions and 64 values a sync.
	if len(req.Regions) > 256 || len(req.Values) > 64 || f.maxSubs > 0 && len(req.Regions) > f.maxSubs || f.refuse != nil && f.refuse(req) {
		return map[string]any{"error": `{"error":"too many regions"}`}, http.StatusRequestEntityTooLarge
	}
	regions, gone := f.readRegions(req)
	recs, lost := f.readRecords(req)
	values, denied := f.readValues(req)
	return map[string]any{"regions": regions, "gone": gone, "recs": recs, "lost": lost, "values": values, "denied": denied}, 0
}

// readRegions answers each region whose tag moved, and lists as gone
// those whose descriptor the server will not render, whose signature
// is "stale" (one that no longer verifies for the viewer) or whose
// address the viewer may not join.
func (f *fakeLive) readRegions(req syncReq) (map[string]any, []int) {
	out := map[string]any{}
	gone := []int{}
	for _, s := range req.Regions {
		h, ok := f.regionHTML(s.D)
		if _, sig, _ := strings.Cut(s.D, "."); !ok || sig == "stale" || f.denied(req.Viewer, regionAddr(s.D)) {
			gone = append(gone, s.I)
			continue
		}
		if t := tagOf(h); t != s.Tag {
			out[strconv.Itoa(s.I)] = map[string]string{"tag": t, "html": h}
		}
	}
	return out, gone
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
			if (!ok || e != "issues") && f.keepLost {
				continue
			}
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

// readValues answers each listed value the viewer may read.
func (f *fakeLive) readValues(req syncReq) (map[string]any, []string) {
	out := map[string]any{}
	denied := []string{}
	for _, a := range req.Values {
		v, ok := f.vals[a]
		if !ok || f.denied(req.Viewer, a) {
			denied = append(denied, a)
			continue
		}
		out[a] = map[string]any{"v": strconv.FormatUint(v.rev, 10), "o": v.obj}
	}
	return out, denied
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
	m.Want = decodeAddrs(r.Header.Get("X-Gofastr-Live-Want"))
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
	var receipt []map[string]any
	answer := func(code int, v any) {
		f.muts[i].Status = code
		if len(receipt) > 0 && !f.noReceipt {
			b, _ := json.Marshal(map[string]any{"b": receipt})
			w.Header().Set("X-Gofastr-Live-Changes", string(b))
		}
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	if code, body := f.refuseMut(i, m, status); code != 0 {
		answer(code, body)
		return
	}
	rec := f.recs[m.ID]
	own, entries := f.apply(i, m, rec, status)
	for _, e := range entries {
		if a := e["k"].(string); slices.Contains(m.Want, a) && !f.denied(r.Header.Get(viewerHeader), a) {
			receipt = append(receipt, e)
		}
	}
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

// apply commits the write and bumps every stream, then runs the hooks
// that drop or hold its answer. It returns the version the write
// committed and its batch entries. Callers hold f.mu.
func (f *fakeLive) apply(i int, m mutReq, rec *fakeRec, status int) (int, []map[string]any) {
	rec.f[m.Field] = m.Value
	if !f.keep {
		rec.v++
		rec.changed[m.Field] = rec.v
	}
	own := rec.v
	_, entries := f.notify(m.ID)
	if f.mutAfter != nil {
		f.mutAfter(i)
	}
	if status == statusAbort {
		// Committed, but the answer never arrives: after ackHook's gate,
		// so a test can let the page hear of the commit first.
		if gate := callGate(f.ackHook, i); gate != nil {
			f.mu.Unlock()
			f.hold(gate)
			f.mu.Lock()
		}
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
	return own, entries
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

// set changes a record as another session would, and bumps every
// stream when notify is true.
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
		f.notify(id)
	}
}

func (f *fakeLive) remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.recs, id)
	f.notify(id)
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

// openStreams counts the streams whose handler still runs.
func (f *fakeLive) openStreams() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.conns {
		if !c.ended {
			n++
		}
	}
	return n
}

// eachConn runs fn on every open stream under the lock.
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
