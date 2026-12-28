package live_test

import (
	"context"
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

	"github.com/DonaldMurillo/gofastr/core-ui/live"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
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

func regions(f *fakeLive, base, n int) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(f.region(fmt.Sprintf("r%d", base+i), fmt.Sprintf("count-%d", base+i)))
	}
	return b.String()
}

func longID(i int) string { return fmt.Sprintf("%0200d", i) }

func recordBytes(t *testing.T, s syncReq) int {
	t.Helper()
	b, err := json.Marshal(map[string]any{"recs": s.Recs, "fields": s.Fields})
	if err != nil {
		t.Fatal(err)
	}
	return len(b)
}

func recCount(s syncReq) int {
	n := 0
	for _, ids := range s.Recs {
		n += len(ids)
	}
	return n
}

func sideFieldPage(f *fakeLive) string {
	return f.region("sum", "sum") + `<div id="side">` + f.field("42", "priority") + `</div>`
}

const field42 = `document.querySelector('[data-cui-live-field="issues.priority"][data-cui-live-id="42"]')`

func liveFrame(js string) string {
	return `window.__gofastr._live(new MessageEvent('live', {data: JSON.stringify({b: [` + js + `]})}))`
}

func nested(n int) string { return strings.Repeat("[", n) + strings.Repeat("]", n) }

func openGatedBounds(t *testing.T, f *fakeLive) {
	t.Helper()
	gate := make(chan struct{})
	f.admitHook = func(int) chan struct{} { return gate }
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	until(t, ctx, `['live-region', 'live-field'].every(m => window.__gofastr?.loadedModules?.[m])`)
	close(gate)
	waitFor(t, "a sync the server read", func() bool { return f.syncCount() > 0 })
}

func TestLiveRecordBytesStayUnderTheBodyBound(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		var b strings.Builder
		b.WriteString(f.region("ra", "count-a") + f.region("rb", "count-b"))
		for i := range 1024 {
			fmt.Fprintf(&b, `<span data-cui-live-field="e%d.priority" data-cui-live-id="%s" data-cui-live-version="v3">high</span>`, i/256, fmt.Sprintf("%0150d", i))
		}
		return b.String()
	})
	openGatedBounds(t, f)
	s := f.syncAt(0)
	if len(s.Regions) != 2 {
		t.Fatalf("first sync sent %d regions, want 2", len(s.Regions))
	}
	held := 0
	for e, ids := range s.Recs {
		if len(ids) == 0 {
			t.Errorf("entity %q sent with no records", e)
		}
		held += len(ids)
	}
	if held == 0 || held >= 1024 {
		t.Errorf("first sync held %d records", held)
	}
	if n := recordBytes(t, s); n > 30<<10 {
		t.Errorf("first sync spent %d bytes on records, want <= 30 KiB", n)
	}
	f.mu.Lock()
	over := f.over
	f.mu.Unlock()
	if over != 0 {
		t.Fatalf("%d sync bodies went past 64 KiB", over)
	}
}

func TestLiveRecordsTakeUpTo30KiB(t *testing.T) {
	t.Parallel()
	for width, together := range map[int]bool{111: true, 113: false} {
		all := syncReq{Recs: map[string]map[string]string{"e": {}}, Fields: map[string][]string{"e": {"priority"}}}
		f := newFake(t, func(f *fakeLive) string {
			var b strings.Builder
			b.WriteString(f.region("ra", "count-a"))
			for i := range 256 {
				id := fmt.Sprintf("%0*d", width, i)
				all.Recs["e"][id] = "v3"
				fmt.Fprintf(&b, `<span data-cui-live-field="e.priority" data-cui-live-id="%s" data-cui-live-version="v3">high</span>`, id)
			}
			return b.String()
		})
		openGatedBounds(t, f)
		size := recordBytes(t, all)
		if (size <= 30<<10) != together || size < 30<<10-512 || size > 30<<10+512 {
			t.Fatalf("256 records of %d-byte ids are %d bytes", width, size)
		}
		if held := len(f.syncAt(0).Recs["e"]); (held == 256) != together {
			t.Errorf("sync sent %d of 256 records (%d bytes)", held, size)
		}
	}
}

func TestLiveReconnectSyncsWithoutTheOldBackoff(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	f.status = func(syncReq) int {
		if f.nconn < 2 {
			return 503
		}
		return 0
	}
	f.mu.Unlock()
	n := f.syncCount()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "six failed syncs", func() bool { return f.syncCount() >= n+6 })
	m := f.syncCount()
	f.eachConn(func(c *fakeConn) { close(c.done) })
	waitFor(t, "the new stream", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.conns["k2"] != nil
	})
	at := time.Now()
	waitFor(t, "the new stream's sync", func() bool { return f.syncCount() > m })
	if d := time.Since(at); d > 1500*time.Millisecond {
		t.Fatalf("new connection synced after %v, want at once", d)
	}
	until(t, a, texts("42", "priority")+` === 'urgent,urgent'`)
}

func TestLivePushOnlyStreamCarriesNoLiveData(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return `<div id="push" data-cui-push data-island="x"></div><div id="spot"></div>`
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	until(t, ctx, `!!window.__gofastr?.sseStatus?.connected`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('push').remove()`))
	until(t, ctx, `window.__gofastr?.sseStatus?.connected === false`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('spot').innerHTML = `+js(f.option("42", "priority", "urgent"))+`; window.__gofastr.loadModule('live-write')`))
	until(t, ctx, `!!window.__gofastr.loadedModules?.['live-write']`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the write", func() bool { return len(f.mutations()) == 1 })
	if m := f.mutations()[0]; len(m.Want) != 0 {
		t.Errorf("write named addresses %v", m.Want)
	}
	if n := f.syncCount(); n != 0 {
		t.Errorf("%d syncs on page following nothing", n)
	}
}

func TestLiveSyncGapAfterASlowSyncIsCapped(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	n := len(f.syncs)
	f.syncHook = func(i int) chan struct{} {
		if i != n {
			return nil
		}
		g := make(chan struct{})
		time.AfterFunc(600*time.Millisecond, func() { close(g) })
		return g
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the slow sync", func() bool { return f.syncCount() > n })
	f.set("43", "status", "done", true)
	waitFor(t, "the next sync", func() bool { return f.syncCount() > n+1 })
	next, slow := f.times(n+1, n)
	if gap := next.Sub(slow); gap > 300*time.Millisecond || gap < 50*time.Millisecond {
		t.Fatalf("gap = %v, want ~100ms", gap)
	}
	until(t, a, texts("43", "status")+` === 'done,done'`)
}

func TestLiveClearRereadsFieldsOutsideRegions(t *testing.T) {
	t.Parallel()
	f := newFake(t, sideFieldPage)
	a := open(t, f)
	until(t, a, `!!window.__gofastr?.loadedModules?.['live-field'] && `+field42+`?.textContent === 'high'`)
	f.mu.Lock()
	delete(f.recs, "42")
	f.mu.Unlock()
	f.clearAddr("issues")
	until(t, a, `document.querySelector('section#sum').childNodes.length === 0`)
	if err := chromedptest.Poll(a, `!`+field42, 15*time.Second); err != nil {
		t.Fatalf("field outside region kept record after clear: %v", err)
	}
}

func TestLiveSyncAnswerAfterAClearShowsNoRecord(t *testing.T) {
	t.Parallel()
	f := newFake(t, sideFieldPage)
	a := open(t, f)
	until(t, a, `!!window.__gofastr?.loadedModules?.['live-field'] && `+field42+`?.textContent === 'high'`)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`window.__saw = []; new MutationObserver(() => { const e = `+field42+`; if (e) window.__saw.push(e.textContent); }).observe(document.body, {subtree: true, childList: true, characterData: true});`))
	gate := make(chan struct{})
	f.mu.Lock()
	held := len(f.syncs)
	f.bodyHook = func(i int) chan struct{} {
		if i == held {
			return gate
		}
		return nil
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the held read", func() bool { return f.syncCount() > held })
	f.mu.Lock()
	delete(f.recs, "42")
	f.mu.Unlock()
	f.clearAddr("issues")
	until(t, a, `document.querySelector('section#sum').childNodes.length === 0`)
	close(gate)
	if err := chromedptest.Poll(a, `!`+field42, 15*time.Second); err != nil {
		t.Fatalf("lost record stayed on page: %v", err)
	}
	if saw := eval[[]string](t, a, `window.__saw`); strings.Contains(strings.Join(saw, ","), "urgent") {
		t.Fatalf("answer read before clear showed record: %v", saw)
	}
}

func TestLiveValuesRefuseABadShapeAtAnyDepth(t *testing.T) {
	t.Parallel()
	f, c := openValues(t)
	title := `String(window.__gofastr.getSignal('bench.title'))`
	f.setValue("doc/1", 1, 2, map[string]any{"title": "two", "items": []any{map[string]any{"n": 1}}}, map[string]any{"title": "two", "items": []any{map[string]any{"n": 1}}})
	until(t, c, title+` === 'two'`)
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 3, obj: map[string]any{"title": "three"}}
	f.mu.Unlock()
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](liveFrame(`{k: 'doc/1', x: 'p3', r: [], pv: '2', v: '3', p: JSON.parse('{"title": "bad", "items": [{"__proto__": {"polluted": 1}}]}')}`)))
	until(t, c, title+` === 'three'`)
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 4, obj: map[string]any{"title": "four"}}
	f.mu.Unlock()
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](liveFrame(`{k: 'doc/1', x: 'p4', r: [], pv: '3', v: '4', p: {title: 'deep', a: `+nested(20)+`}}`)))
	until(t, c, title+` === 'four'`)
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 5, obj: map[string]any{"title": "bad5", "items": []any{map[string]any{"constructor": 1}}}}
	f.mu.Unlock()
	n := f.syncCount()
	f.bump("doc/1")
	waitFor(t, "the read", func() bool { return f.syncCount() > n })
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, c, title); got != "four" {
		t.Fatalf("snapshot with constructor key applied: %q", got)
	}
	got := eval[string](t, c, `(() => {
		const el = document.createElement('template');
		el.setAttribute('data-cui-live-feed', '{"a":"doc/9","k":"title","s":"bench.t9","v":"1","o":{"title":"x","items":[{"prototype":{}}]}}');
		document.body.append(el);
		window.__gofastr._liveV.scan(el);
		return String(window.__gofastr.getSignal('bench.t9'));
	})()`)
	if got == "x" {
		t.Fatal("feed with prototype key applied")
	}
	if !eval[bool](t, c, `({}).polluted === undefined`) {
		t.Fatal("value reached Object.prototype")
	}
}

func TestLiveSlowSyncFinishesInSmallerBatches(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		b := ""
		for i := range 6 {
			b += f.region(fmt.Sprintf("count%d", i), fmt.Sprintf("count-%d", i))
		}
		return b + f.feed("doc/1", "title", "s.t1") + f.feed("doc/2", "title", "s.t2") + f.field("42", "priority") + f.field("43", "status")
	})
	for _, addr := range []string{"doc/1", "doc/2"} {
		f.vals[addr] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
	}
	a := open(t, f)
	settled(t, f)
	f.mu.Lock()
	f.status = func(req syncReq) int {
		if len(req.Regions) > 2 || len(req.Values) > 1 || recCount(req) > 1 {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	n := len(f.syncs)
	f.recs["44"] = &fakeRec{id: "44", v: 1, f: map[string]string{"priority": "low", "status": "open"}, changed: map[string]int{}}
	f.order = append(f.order, "44")
	f.setLocked("42", "priority", "urgent", false)
	f.setLocked("43", "status", "done", false)
	for _, addr := range []string{"doc/1", "doc/2"} {
		f.vals[addr] = &fakeVal{rev: 2, obj: map[string]any{"title": "two"}}
	}
	x := f.commit()
	f.live("", map[string]any{"b": []any{entry(issues, x, nil), entry("doc/1", x, nil), entry("doc/2", x, nil)}})
	f.mu.Unlock()
	until(t, a, `[...document.querySelectorAll('.count')].map(e => e.textContent).join() === '3,3,3,3,3,3'`)
	until(t, a, texts("42", "priority")+` === 'urgent' && `+texts("43", "status")+` === 'done'`)
	until(t, a, `window.__gofastr.getSignal('s.t1') === 'two' && window.__gofastr.getSignal('s.t2') === 'two'`)
	var got [][3]int
	for i := n; i < n+4; i++ {
		s := f.syncAt(i)
		got = append(got, [3]int{len(s.Regions), len(s.Values), recCount(s)})
	}
	if want := [][3]int{{6, 2, 2}, {3, 2, 2}, {1, 1, 2}, {1, 1, 1}}; !slices.Equal(got, want) {
		t.Fatalf("per sync = %v, want %v", got, want)
	}
	if m := settled(t, f); m-n > 16 {
		t.Fatalf("%d syncs to read 6 regions, 2 values, 2 records", m-n)
	}
}

func TestLiveUnansweredJoinLetsOtherItemsClear(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("waiting", "count-x") + f.region("gone", "card-43") +
			f.feed("doc/1", "title", "s.one") + f.feed("doc/2", "title", "s.two") +
			f.feed("doc/3", "title", "s.three") + f.field("42", "priority")
	})
	for _, addr := range []string{"doc/1", "doc/2", "doc/3"} {
		f.vals[addr] = &fakeVal{rev: 1, obj: map[string]any{"title": "old"}}
	}
	a := open(t, f)
	settled(t, f)
	until(t, a, `!!document.querySelector('#gone .card') && window.__gofastr.getSignal('s.one') === 'old' && `+texts("42", "priority")+` === 'high'`)
	f.mu.Lock()
	first := len(f.syncs)
	delete(f.recs, "42")
	f.deny = func(_, addr string) bool { return addr == "card/43" || addr == "doc/1" }
	f.vals["doc/2"] = &fakeVal{rev: 2, obj: map[string]any{"title": "new"}}
	f.status = func(req syncReq) int {
		if slices.ContainsFunc(req.Regions, func(r syncRegion) bool { return r.D == "count-x" }) || slices.Contains(req.Values, "doc/3") {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.live("", map[string]any{"r": 1})
	f.mu.Unlock()
	until(t, a, `!document.querySelector('#gone .card, .fld') && window.__gofastr.getSignal('s.one') === null && window.__gofastr.getSignal('s.two') === 'new'`)
	if req := f.syncAt(first); len(req.Regions) != 2 || len(req.Values) != 3 || recCount(req) != 1 {
		t.Fatalf("first sync = %+v", req)
	}
	if !eval[bool](t, a, `window.__gofastr.liveStatus.syncFailing && document.querySelector('#waiting[data-cui-live-stale] .count')?.textContent === '2' && window.__gofastr.getSignal('s.three') === 'old'`) {
		t.Fatal("unanswered items should stay stale with original content")
	}
	f.mu.Lock()
	f.status = nil
	f.vals["doc/3"] = &fakeVal{rev: 2, obj: map[string]any{"title": "back"}}
	f.mu.Unlock()
	until(t, a, `!window.__gofastr.liveStatus.stale && document.querySelector('#waiting .count').textContent === '1' && window.__gofastr.getSignal('s.three') === 'back'`)
}

func TestLiveRegionsOfOneDescriptorShareOneAnswer(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("a1", "count-a") + `<section id="a2" data-cui-live="count-a" data-cui-live-ch="issues" data-cui-live-tag="old"><span class="count">9</span></section>` + f.region("b", "count-b")
	})
	a := open(t, f)
	until(t, a, `document.querySelector('#a2 .count').textContent === '2'`)
	if s := f.syncAt(0); len(s.Regions) != 2 || s.Regions[0].D != "count-a" || s.Regions[0].Tag != "" {
		t.Fatalf("first sync regions = %+v", s.Regions)
	}
	f.remove("43")
	until(t, a, `[...document.querySelectorAll('.count')].map(e => e.textContent).join() === '1,1,1'`)
	for i := range settled(t, f) {
		var ds []string
		for _, r := range f.syncAt(i).Regions {
			ds = append(ds, r.D)
		}
		if slices.Sort(ds); len(slices.Compact(slices.Clone(ds))) != len(ds) {
			t.Fatalf("sync %d listed region twice: %v", i, ds)
		}
	}
}

func TestLiveNavigationReadsANewAddressOnce(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") })
	a := open(t, f)
	settled(t, f)
	f.mu.Lock()
	next := f.region("c43", "card-43") + f.region("cnt", "count-x")
	f.mu.Unlock()
	n := f.syncCount()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.querySelector('main').innerHTML = `+js(next)))
	waitFor(t, "the new stream", func() bool { return slices.Contains(f.joinedBy(1), "card/43") })
	m := settled(t, f)
	reads := func(d string) int {
		k := 0
		for i := n; i < m; i++ {
			for _, r := range f.syncAt(i).Regions {
				if r.D == d {
					k++
				}
			}
		}
		return k
	}
	if k := reads("card-43"); k != 1 {
		t.Fatalf("new address read %d times, want 1", k)
	}
	if k := reads("count-x"); k != 2 {
		t.Fatalf("followed address read %d times, want 2", k)
	}
}

func TestLiveSlowItemsWaitBehindTheRest(t *testing.T) {
	t.Parallel()
	counts, count0 := `[...document.querySelectorAll('.count')].map(e => e.textContent).join()`, `document.querySelector('#count0 .count').textContent`
	t1, t2 := `window.__gofastr.getSignal('s.t1')`, `window.__gofastr.getSignal('s.t2')`
	three := func(f *fakeLive) string {
		b := ""
		for i := range 3 {
			b += f.region(fmt.Sprintf("count%d", i), fmt.Sprintf("count-%d", i))
		}
		return b
	}
	for _, c := range []struct {
		name               string
		body               func(f *fakeLive) string
		fast, slow, before string
	}{
		{"regions", three, counts + ` === '2,3,3'`, count0, "2"},
		{"values", func(f *fakeLive) string { return f.feed("doc/1", "title", "s.t1") + f.feed("doc/2", "title", "s.t2") }, t2 + ` === 'two'`, t1, "one"},
		{"records", func(f *fakeLive) string {
			return f.field("42", "priority") + f.field("43", "priority") + f.feed("doc/3", "title", "s.t3")
		}, texts("43", "priority") + ` === 'urgent'`, texts("42", "priority"), "high"},
		{"a region and a value", func(f *fakeLive) string { return f.region("count0", "count-0") + f.feed("doc/2", "title", "s.t2") }, t2 + ` === 'two'`, count0, "2"},
	} {
		t.Run(c.name, func(t *testing.T) { slowFirst(t, c.body, c.fast, c.slow, c.before) })
	}
}

func slowFirst(t *testing.T, body func(f *fakeLive) string, fast, slow, before string) {
	f := newFake(t, body)
	for _, addr := range []string{"doc/1", "doc/2", "doc/3"} {
		f.vals[addr] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
	}
	a := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, a, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the first sync", func() bool { return f.syncCount() > 0 })
	settled(t, f)
	f.mu.Lock()
	f.status = func(req syncReq) int {
		if slices.ContainsFunc(req.Regions, func(r syncRegion) bool { return r.D == "count-0" }) ||
			slices.Contains(req.Values, "doc/1") || req.Recs["issues"]["42"] != "" {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	f.recs["44"] = &fakeRec{id: "44", v: 1, f: map[string]string{"priority": "low", "status": "open"}, changed: map[string]int{}}
	f.order = append(f.order, "44")
	f.setLocked("42", "priority", "urgent", false)
	f.setLocked("43", "priority", "urgent", false)
	for _, addr := range []string{"doc/1", "doc/2"} {
		f.vals[addr] = &fakeVal{rev: 2, obj: map[string]any{"title": "two"}}
	}
	f.mu.Unlock()
	f.eachConn(func(c *fakeConn) { c.send("live", `{"r":1}`, 0) })
	until(t, a, fast)
	if got := eval[string](t, a, `String(`+slow+`)`); got != before {
		t.Fatalf("slow item shows %q, want %q", got, before)
	}
}

func TestLiveRefusedSyncSendsRegionValueAndRecordApart(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("a", "count-a") + f.feed("doc/1", "title", "s.t1") + f.field("42", "priority")
	})
	f.vals["doc/1"] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
	a := open(t, f)
	settled(t, f)
	step := func(refuse func(syncReq) bool, n uint64, prio string) {
		f.mu.Lock()
		f.refuse = refuse
		id := strconv.FormatUint(43+n, 10)
		f.recs[id] = &fakeRec{id: id, v: 1, f: map[string]string{"priority": "low", "status": "open"}, changed: map[string]int{}}
		f.order = append(f.order, id)
		f.setLocked("42", "priority", prio, false)
		f.vals["doc/1"] = &fakeVal{rev: 1 + n, obj: map[string]any{"title": prio}}
		x := f.commit()
		f.live("", map[string]any{"b": []any{entry(issues, x, nil), entry("doc/1", x, nil)}})
		f.mu.Unlock()
	}
	step(func(req syncReq) bool { return len(req.Regions) > 0 && (len(req.Values) > 0 || recCount(req) > 0) }, 1, "urgent")
	until(t, a, `document.querySelector('#a .count').textContent === '3'`)
	until(t, a, `window.__gofastr.getSignal('s.t1') === 'urgent' && `+texts("42", "priority")+` === 'urgent'`)
	settled(t, f)
	step(func(req syncReq) bool { return len(req.Regions) > 0 }, 2, "low")
	until(t, a, `window.__gofastr.getSignal('s.t1') === 'low' && `+texts("42", "priority")+` === 'low'`)
	settled(t, f)
	if got := eval[string](t, a, `document.querySelector('#a .count').textContent`); got != "3" {
		t.Fatalf("refused region shows %q, want 3", got)
	}
}

func TestLiveStaleSignatureEmptiesOnlyItsCopy(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("a1", "count-a.stale") + f.region("a2", "count-a.ok") + f.region("b1", "count-b.ok") + f.region("b2", "count-b.stale")
	})
	a := open(t, f)
	f.remove("43")
	until(t, a, `document.querySelector('#a2 .count')?.textContent === '1' && document.querySelector('#b1 .count')?.textContent === '1'`)
	until(t, a, `document.querySelector('#a1').childElementCount + document.querySelector('#b2').childElementCount === 0`)
}

// joinedBy is the addresses stream i (from 0) joined.
func (f *fakeLive) joinedBy(i int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.conns["k"+strconv.Itoa(i+1)]
	if c == nil {
		return nil
	}
	return slices.Clone(c.joined)
}

func (f *fakeLive) streams() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nconn
}

// The stream joins every address the page's content follows, in
// document order, each once.
func TestLiveStreamJoinsWhatThePageFollows(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("list", "list") + f.region("c42", "card-42") + f.region("again", "count-a")
	})
	open(t, f)
	if got := f.joinedBy(0); !slices.Equal(got, []string{"issues", "card/42"}) {
		t.Fatalf("the stream joined %v, want issues and card/42", got)
	}
}

// A write that lands before the stream is admitted, or while the first
// read is in flight, still shows: ready rereads everything, and a bump
// during a read starts another.
func TestLiveWritesAroundAdmissionAndTheFirstRead(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	admit := make(chan struct{})
	f.admitHook = func(i int) chan struct{} {
		if i == 0 {
			return admit
		}
		return nil
	}
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the stream", func() bool { return f.streams() == 1 })
	// Before admission: no stream hears it.
	f.set("42", "priority", "urgent", true)
	read := make(chan struct{})
	f.mu.Lock()
	f.bodyHook = func(i int) chan struct{} {
		if i == 0 {
			return read
		}
		return nil
	}
	f.mu.Unlock()
	close(admit)
	waitFor(t, "the first read", func() bool { return f.syncCount() == 1 })
	// During the first read: the bump arrives while it is in flight.
	f.set("43", "priority", "urgent", true)
	close(read)
	until(t, ctx, `document.getElementById('sum')?.textContent === 'urgent: 2' && `+texts("42", "priority")+` === 'urgent,urgent'`)
}

// A clear empties what follows the address at once, a region holding an
// edit included, and a read in flight when it came never refills it.
func TestLiveClearEmptiesAtOnceAndStaysEmpty(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") })
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Click(chromedp.ID(`note`)))
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('note').value = 'draft'`))
	gate := make(chan struct{})
	f.mu.Lock()
	held := len(f.syncs)
	f.bodyHook = func(i int) chan struct{} {
		if i == held {
			return gate
		}
		return nil
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the held read", func() bool { return f.syncCount() > held })
	f.clearAddr("issues")
	until(t, a, `document.getElementById('list').childNodes.length === 0`)
	close(gate)
	time.Sleep(500 * time.Millisecond)
	if got := eval[int](t, a, `document.getElementById('list').childNodes.length`); got != 0 {
		t.Fatalf("a read in flight refilled the cleared region with %d nodes", got)
	}
	// Later reads answer the region gone.
	f.bump("issues")
	time.Sleep(300 * time.Millisecond)
	if got := eval[int](t, a, `document.getElementById('list').childNodes.length`); got != 0 {
		t.Fatal("the cleared region filled again")
	}
}

// The page says that its viewer lost everything it follows, not one part of
// it, and takes the words back once an address is granted again.
func TestLiveLostWordsShowWhileEveryAddressIsDenied(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return `<p id="lost" data-cui-live-lost hidden>Sign in again</p>` + f.region("list", "list") + f.region("c42", "card-42")
	})
	a := open(t, f)
	hidden := func() bool { return eval[bool](t, a, `document.getElementById('lost').hidden`) }
	f.clearAddr("card/42")
	until(t, a, `document.getElementById('c42').childNodes.length === 0`)
	if !hidden() {
		t.Error("one lost address says the viewer lost them all")
	}
	f.clearAddr("issues")
	until(t, a, `!document.getElementById('lost').hidden`)
	f.mu.Lock()
	f.deny = nil
	f.live("", map[string]any{"recheck": 1})
	f.mu.Unlock()
	until(t, a, `document.getElementById('lost').hidden`)
}

// A recheck frame rereads what the page shows and joins again the
// addresses it was refused, on a new stream.
func TestLiveRecheckJoinsDeniedAddressesAgain(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") + f.region("c42", "card-42") })
	f.deny = func(_, a string) bool { return a == "card/42" }
	a := open(t, f)
	if got := f.joinedBy(0); !slices.Equal(got, []string{"issues"}) {
		t.Fatalf("the first stream joined %v", got)
	}
	f.mu.Lock()
	f.deny = nil
	f.live("", map[string]any{"recheck": 1})
	f.mu.Unlock()
	waitFor(t, "a second stream", func() bool { return f.streams() == 2 })
	waitFor(t, "card/42 joined", func() bool { return slices.Contains(f.joinedBy(1), "card/42") })
	f.set("42", "priority", "low", false)
	f.bump("card/42", "t42")
	until(t, a, `document.querySelector('#c42 .card')?.textContent === 'low'`)
}

// A region whose address the page newly follows joins on a new stream;
// a write to it reaches the page.
func TestLiveNewAddressRejoins(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") })
	a := open(t, f)
	f.mu.Lock()
	card := f.region("c43", "card-43")
	f.mu.Unlock()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.querySelector('main').insertAdjacentHTML('beforeend', `+js(card)+`)`))
	waitFor(t, "the rejoin", func() bool { return slices.Contains(f.joinedBy(1), "card/43") })
	f.set("43", "priority", "urgent", false)
	f.bump("card/43", "t43")
	until(t, a, `document.querySelector('#c43 .card')?.textContent === 'urgent'`)
	until(t, a, `window.__gofastr.sseStatus.connected`)
}

// receiptFor is a receipt bumping "issues" by commit x.
func receiptFor(x string) string {
	b, _ := json.Marshal(map[string]any{"b": []any{entry("issues", x, nil)}})
	return string(b)
}

// One commit applies once, whether its receipt or its stream frame comes
// first.
func TestLiveCommitAppliesOnceInEitherOrder(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	settle := func() int {
		time.Sleep(400 * time.Millisecond)
		return f.syncCount()
	}
	// The receipt first, then the stream frame.
	n := settle()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`window.__gofastr.fetch('/echo?h=' + encodeURIComponent(`+js(receiptFor("r1"))+`), {method: 'POST', headers: {}})`))
	waitFor(t, "the receipt's sync", func() bool { return f.syncCount() > n })
	n = settle()
	f.eachConn(func(c *fakeConn) { c.send("live", receiptFor("r1"), 0) })
	if m := settle(); m != n {
		t.Fatalf("the stream frame of a commit the receipt applied started %d syncs", m-n)
	}
	// The stream frame first, then the receipt.
	f.eachConn(func(c *fakeConn) { c.send("live", receiptFor("r2"), 0) })
	waitFor(t, "the frame's sync", func() bool { return f.syncCount() > n })
	n = settle()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`window.__gofastr.fetch('/echo?h=' + encodeURIComponent(`+js(receiptFor("r2"))+`), {method: 'POST', headers: {}})`))
	if m := settle(); m != n {
		t.Fatalf("the receipt of a commit the stream applied started %d syncs", m-n)
	}
}

// A writer whose stream misses its own commit still sees it, through the
// receipt.
func TestLiveReceiptAloneUpdatesTheWriter(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("sum", "sum") + f.option("42", "priority", "urgent") })
	f.quiet = true
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)
	if m := f.mutations(); len(m) != 1 || !slices.Equal(m[0].Want, []string{"issues"}) {
		t.Fatalf("writes = %+v, want one naming issues", m)
	}
}

// valuePage feeds doc/1's value: its title into bench.title and its bump
// counter into bench.n.
func valuePage(f *fakeLive) string {
	return f.feed("doc/1", "title", "bench.title") + f.feed("doc/1", "", "bench.n") + `<p id="t" data-cui-signal="bench.title"></p>`
}

// The page already shows "one" before it joins. Wait for the initial
// snapshot to settle before sending any bumps or patches.
func openValues(t *testing.T) (*fakeLive, context.Context) {
	t.Helper()
	f := newFake(t, valuePage)
	f.vals["doc/1"] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
	c := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, c, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the first value read", func() bool { return f.syncCount() > 0 })
	if got := f.syncAt(0).Values; !slices.Equal(got, []string{"doc/1"}) {
		t.Fatalf("first sync read %v, want [doc/1]", got)
	}
	until(t, c, `!!window.__gofastr?.loadedModules?.['live-value'] && window.__gofastr.getSignal('bench.title') === 'one' &&
		window.__gofastr._liveW.rd() > 0 && window.__gofastr._liveW.runs() % 2 === 0`)
	return f, c
}

// A patch applies on top of the revision it was made from; one from
// another revision reads the value again; a snapshot older than what the
// page holds never applies; a patch reaching a prototype is refused.
func TestLiveValuesPatchInOrder(t *testing.T) {
	t.Parallel()
	f, c := openValues(t)
	title := `String(window.__gofastr.getSignal('bench.title'))`

	f.setValue("doc/1", 1, 2, map[string]any{"title": "two"}, map[string]any{"title": "two"})
	until(t, c, title+` === 'two'`)
	n := f.syncCount()
	time.Sleep(300 * time.Millisecond)
	if f.syncCount() != n {
		t.Fatal("a patch on the held revision read the value again")
	}

	// Reversed senders: the patch from 3 arrives before the one to 3.
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 4, obj: map[string]any{"title": "four"}}
	f.live("doc/1", map[string]any{"b": []any{map[string]any{"k": "doc/1", "x": "p4", "r": []string{}, "pv": "3", "v": "4", "p": map[string]any{"title": "four"}}}})
	f.mu.Unlock()
	until(t, c, title+` === 'four'`)
	if f.syncCount() == n {
		t.Fatal("a patch from a revision the page does not hold applied without a read")
	}
	if s := f.syncAt(f.syncCount() - 1); !slices.Equal(s.Values, []string{"doc/1"}) {
		t.Fatalf("the read asked for values %v", s.Values)
	}
	// The late patch to 3 is older than what the page holds: ignored.
	f.mu.Lock()
	f.live("doc/1", map[string]any{"b": []any{map[string]any{"k": "doc/1", "x": "p3", "r": []string{}, "pv": "2", "v": "3", "p": map[string]any{"title": "three"}}}})
	f.mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	if got := eval[string](t, c, title); got != "four" {
		t.Fatalf("a late patch moved the value back to %q", got)
	}
	// A snapshot older than the held revision never applies.
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 2, obj: map[string]any{"title": "stale"}}
	f.mu.Unlock()
	f.bump("doc/1")
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, c, title); got != "four" {
		t.Fatalf("an older snapshot replaced the value: %q", got)
	}
	// A patch with a prototype key is refused and the value read again.
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 5, obj: map[string]any{"title": "five"}}
	f.mu.Unlock()
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`window.__gofastr._live(new MessageEvent('live', {data: JSON.stringify({b: [{k: 'doc/1', x: 'p5', r: [], pv: '4', v: '5', p: JSON.parse('{"__proto__": {"polluted": 1}, "title": "bad"}')}]})}))`))
	until(t, c, title+` === 'five'`)
	if got := eval[bool](t, c, `({}).polluted === undefined`); !got {
		t.Fatal("a patch reached Object.prototype")
	}
}

// A bare bump counts on the bump counter; a clear drops the value at
// once and the next read leaves it denied.
func TestLiveValuesCountBumpsAndClear(t *testing.T) {
	t.Parallel()
	f, c := openValues(t)
	f.bump("doc/1")
	f.bump("doc/1")
	until(t, c, `window.__gofastr.getSignal('bench.n') === 2`)
	f.clearAddr("doc/1")
	until(t, c, `window.__gofastr.getSignal('bench.title') === null`)
	if got := eval[string](t, c, `document.getElementById('t').textContent`); got != "" {
		t.Fatalf("the cleared title still shows %q", got)
	}
}

// boardFake holds n issues on one board.
func boardFake(t *testing.T, n int) *fakeLive {
	f := newFake(t, func(f *fakeLive) string {
		b := ""
		for _, id := range f.order {
			b += f.region("card"+id, "board-"+id)
		}
		return b
	})
	f.recs, f.order = map[string]*fakeRec{}, nil
	for i := range n {
		id := strconv.Itoa(i)
		f.recs[id] = &fakeRec{id: id, v: 1, f: map[string]string{"priority": "low", "status": "open"}, changed: map[string]int{}}
		f.order = append(f.order, id)
	}
	return f
}

// On a board of 500 cards following one channel, a write to one card
// rereads that card only: the bump names its record, and each card
// shows one record.
func TestLiveBoardOf500CardsRereadsOneCard(t *testing.T) {
	t.Parallel()
	f := boardFake(t, 500)
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the first reads", func() bool { return f.syncCount() > 0 })
	until(t, ctx, `!!window.__gofastr?.loadedModules?.['live-region']`)
	time.Sleep(500 * time.Millisecond)
	if got := f.joinedBy(0); !slices.Equal(got, []string{"issues"}) {
		t.Fatalf("a board of 500 cards joined %v, want one address", got)
	}
	n := f.syncCount()
	f.set("317", "priority", "urgent", true)
	until(t, ctx, `document.querySelector('#card317 .card')?.textContent === 'urgent'`)
	var regions int
	for i := n; i < f.syncCount(); i++ {
		regions += len(f.syncAt(i).Regions)
	}
	if regions != 1 {
		t.Fatalf("one card's write reread %d regions, want 1", regions)
	}
}

// Both tabs use the same server. Keep the public viewer's refusal in
// force even when its first read arrives after the staff write.
func TestLiveStaffAndPublicSeeOnlyTheirOwn(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	f.deny = func(viewer, addr string) bool { return viewer == "public" && addr == issues }
	staff := open(t, f)
	pub, cancel := chromedp.NewContext(staff)
	t.Cleanup(cancel)
	chromedptest.MustDo(t, pub,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedptest.Send(network.SetExtraHTTPHeaders, network.SetExtraHTTPHeadersParams{Headers: network.Headers{viewerHeader: "public"}}),
		chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the public stream", func() bool { return f.streams() == 2 })
	until(t, pub, `window.__gofastr?._liveW?.rd() === 1`)
	if got := f.joinedBy(1); len(got) != 0 {
		t.Fatalf("the public stream joined %v", got)
	}
	until(t, pub, `document.getElementById('list').childNodes.length === 0`)
	eval[any](t, pub, `new MutationObserver(ms => {
		if (ms.some(m => m.addedNodes.length)) window.refilled = true;
	}).observe(document.getElementById('list'), {childList: true})`)
	f.set("42", "priority", "urgent", true)
	until(t, staff, `document.getElementById('sum').textContent === 'urgent: 1'`)
	f.mu.Lock()
	f.live("", map[string]any{"recheck": 1})
	f.mu.Unlock()
	until(t, pub, `window.__gofastr._liveW.rd() === 2`)
	if got := f.joinedBy(2); len(got) != 0 {
		t.Fatalf("the public stream rejoined %v", got)
	}
	settled(t, f)
	until(t, pub, `window.__gofastr._liveW.runs() % 2 === 0`)
	if eval[bool](t, pub, `!!window.refilled || document.getElementById('list').childNodes.length !== 0`) {
		t.Fatal("the public page filled the region it was refused")
	}
}

// A bump that reaches nothing the page reads (a feed's bump counter
// alone) counts and posts no sync.
func TestLiveBumpWithNothingToReadPostsNoSync(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.feed(issues, "", "bench.n") })
	c := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, c, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the stream", func() bool { return f.streams() == 1 })
	until(t, c, `!!window.__gofastr?.loadedModules?.['live-value']`)
	f.bump(issues)
	f.bump(issues)
	until(t, c, `window.__gofastr.getSignal('bench.n') === 2`)
	time.Sleep(400 * time.Millisecond)
	if n := f.syncCount(); n != 0 {
		t.Fatalf("a page with nothing to read posted %d syncs", n)
	}
}

// A region, field or value module that loads after the stream's ready
// frame reads what it holds again: the reconcile that frame started
// went out without it, or waited for it.
func TestLiveModuleLoadedAfterReadyReconciles(t *testing.T) {
	t.Parallel()
	for _, mod := range []string{"live-region", "live-field", "live-value"} {
		t.Run(mod, func(t *testing.T) {
			f := newFake(t, func(f *fakeLive) string {
				return f.region("list", "list") + f.feed("doc/1", "title", "bench.title") + `<p>` + f.field("42", "priority") + `</p>`
			})
			f.vals["doc/1"] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
			gate := make(chan struct{})
			f.moduleHook = func(name string) chan struct{} {
				if name == mod {
					return gate
				}
				return nil
			}
			c := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			// The held module holds the load event: navigate without
			// waiting for it.
			chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`location.assign(`+js(f.srv.URL+"/")+`)`), chromedp.WaitVisible(chromedp.ID("ready")))
			waitFor(t, "the stream", func() bool { return f.streams() == 1 })
			time.Sleep(300 * time.Millisecond)
			n := f.syncCount()
			close(gate)
			waitFor(t, "the module's reconcile", func() bool { return f.syncedFor(mod, n) })
		})
	}
}

// syncedFor reports whether a sync from the n-th on read what module mod
// holds on the reconcile page: the list region, record 42 or doc/1.
func (f *fakeLive) syncedFor(mod string, n int) bool {
	for i := n; i < f.syncCount(); i++ {
		s := f.syncAt(i)
		if mod == "live-region" && len(s.Regions) > 0 || mod == "live-field" && s.Recs["issues"]["42"] != "" || mod == "live-value" && slices.Contains(s.Values, "doc/1") {
			return true
		}
	}
	return false
}

// listPage is the live list region plus record 42's priority and
// record 43's status shown again outside it.
func listPage(f *fakeLive) string {
	return f.region("list", "list") + `<aside id="aside">` + f.field("42", "priority") + f.field("43", "status") + `</aside>`
}

func open(t *testing.T, f *fakeLive) context.Context {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	visit(t, ctx, f)
	return ctx
}

// visit loads the page in ctx and waits for the sync that follows the
// connection's first frame.
func visit(t *testing.T, ctx context.Context, f *fakeLive) {
	t.Helper()
	before := f.syncCount()
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the first sync", func() bool { return f.syncCount() > before })
	until(t, ctx, `!!window.__gofastr?.loadedModules?.['live-region']`)
}

func eval[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	var v T
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(expr, &v))
	return v
}

func until(t *testing.T, ctx context.Context, expr string) {
	t.Helper()
	if err := chromedptest.Poll(ctx, expr, 15*time.Second); err != nil {
		t.Fatal(err)
	}
}

// texts is every element bound to a record field, as text joined by commas.
func texts(id, col string) string {
	return fmt.Sprintf(`[...document.querySelectorAll('[data-cui-live-field="issues.%s"][data-cui-live-id="%s"]')].map(e => e.textContent).join()`, col, id)
}

// attr reads an attribute of the first element bound to a record field.
func attr(id, col, name string) string {
	return fmt.Sprintf(`document.querySelector('[data-cui-live-field="issues.%s"][data-cui-live-id="%s"]').getAttribute(%q)`, col, id, name)
}

func click(id string) string {
	return fmt.Sprintf(`document.getElementById(%q).click()`, id)
}

// watch records every text record 42's priority shows from now on.
const watch = `window.__shown = []; new MutationObserver(() => {
  for (const e of document.querySelectorAll('[data-cui-live-field="issues.priority"][data-cui-live-id="42"]')) window.__shown.push(e.textContent);
}).observe(document.body, {subtree: true, childList: true, characterData: true});`

func TestLiveTwoSessionsConverge(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	// The write's answer waits until the pending state has been read, so
	// a fast ack cannot clear it first.
	ack := make(chan struct{})
	f.ackHook = func(i int) chan struct{} {
		if i == 0 {
			return ack
		}
		return nil
	}
	a := open(t, f)
	first := f.syncAt(0)
	if len(first.Regions) != 1 || first.Regions[0].I != 0 || first.Regions[0].D != "list" || first.Regions[0].Tag == "" {
		t.Fatalf("first sync body = %+v, want region 0 with its descriptor and tag", first)
	}
	if first.Recs["issues"]["42"] != "v3" || first.Recs["issues"]["43"] != "v3" || !slices.Equal(first.Fields["issues"], []string{"priority", "status"}) {
		t.Fatalf("first sync records = %v fields = %v", first.Recs, first.Fields)
	}
	b, cancel := chromedp.NewContext(a)
	t.Cleanup(cancel)
	visit(t, b, f)

	// The click shows its prediction everywhere the field is bound, at once.
	if got := eval[string](t, a, `(() => { `+click("priority-42-urgent")+`; return `+texts("42", "priority")+` })()`); got != "urgent,urgent" {
		t.Fatalf("prediction right after the click = %q, want urgent on both elements", got)
	}
	if got := eval[string](t, a, attr("42", "priority", "data-state")); got != "pending" {
		t.Errorf("data-state while pending = %q", got)
	}
	close(ack)
	until(t, b, texts("42", "priority")+` === 'urgent,urgent' && document.getElementById('sum').textContent === 'urgent: 1'`)
	// The writer's own regions catch up too, through the write's receipt
	// or its stream, whichever names the commit first.
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1' && `+attr("42", "priority", "data-cui-live-version")+` === 'v4'`)
	if got := eval[string](t, b, `window.__gofastr.getSignal('live:issues#42.priority')`); got != "urgent" {
		t.Errorf("field signal in the other session = %q, want urgent (fields apply through the signal store)", got)
	}
	until(t, a, attr("42", "priority", "data-state")+` === null && `+attr("42", "priority", "aria-busy")+` === null`)
}

func TestLiveSerializesWritesAndReplacesTheWaitingOne(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	gate := make(chan struct{})
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return gate, 0
		}
		return nil, 0
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")+`; `+click("priority-42-medium")+`; `+click("priority-42-urgent")))
	if got := eval[string](t, a, texts("42", "priority")); got != "urgent,urgent" {
		t.Fatalf("shown while writes are pending = %q, want the newest prediction", got)
	}
	if got := eval[string](t, a, attr("42", "priority", "aria-busy")); got != "true" {
		t.Errorf("aria-busy while pending = %q", got)
	}
	waitFor(t, "the first write", func() bool { return len(f.mutations()) == 1 })
	time.Sleep(400 * time.Millisecond)
	if n := len(f.mutations()); n != 1 {
		t.Fatalf("%d writes reached the server while the first was in flight, want 1", n)
	}
	close(gate)
	waitFor(t, "the second write", func() bool { return len(f.mutations()) == 2 })
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === 'v5' && `+texts("42", "priority")+` === 'urgent,urgent'`)
	time.Sleep(300 * time.Millisecond)
	m := f.mutations()
	if len(m) != 2 || m[0].Value != "low" || m[1].Value != "urgent" {
		t.Fatalf("writes = %+v, want low then urgent (medium was replaced before it was sent)", m)
	}
	if m[0].V != "v3" || m[1].V != "v4" {
		t.Errorf("base versions = %s, %s; want v3, then the ack's v4", m[0].V, m[1].V)
	}
	for _, w := range m {
		if !slices.Equal(w.Want, []string{"issues"}) || w.CSRF != "tok-1" || w.Name != "set-priority" || w.ID != "42" || w.Field != "priority" {
			t.Errorf("write request = %+v: want the page's addresses, the CSRF token and the field", w)
		}
	}
}

// The same holds for "w" versions, which a version column gives.
func TestLiveStaleSyncNeverRevertsAnAck(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"v", "w"} {
		t.Run(prefix, func(t *testing.T) { staleSyncNeverRevertsAnAck(t, prefix) })
	}
}

func staleSyncNeverRevertsAnAck(t *testing.T, prefix string) {
	f := newFake(t, listPage)
	f.prefix = prefix
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](watch))
	gate := make(chan struct{})
	held := f.syncCount()
	f.mu.Lock()
	f.syncHook = func(i int) chan struct{} {
		if i == held {
			return gate
		}
		return nil
	}
	f.mu.Unlock()
	// Another session changes status: the sync this starts reads v4
	// (priority still high), then waits.
	f.set("42", "status", "done", true)
	waitFor(t, "the held sync", func() bool { return f.syncCount() > held })
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === '`+f.ver(5)+`' && `+attr("42", "priority", "data-state")+` === null`)
	close(gate)
	until(t, a, texts("43", "status")+` !== '' && `+texts("42", "status")+` === 'done'`)
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, a, texts("42", "priority")); got != "urgent,urgent" {
		t.Fatalf("priority after the older sync landed = %q, want urgent", got)
	}
	shown := eval[[]string](t, a, `window.__shown`)
	at := slices.Index(shown, "urgent")
	if at < 0 || slices.Contains(shown[at:], "high") {
		t.Fatalf("priority showed %v: the older sync reverted the acked write", shown)
	}
}

func TestLiveRejectShowsTheNextPendingWriteAndNeverRevertsANewerSuccess(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	gates := map[int]chan struct{}{0: make(chan struct{}), 2: make(chan struct{})}
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		switch i {
		case 0:
			return gates[0], 422
		case 3:
			return nil, 422
		}
		return gates[i], 0
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](watch+click("priority-42-low")+`; `+click("priority-42-medium")))
	waitFor(t, "the first write", func() bool { return len(f.mutations()) == 1 })
	close(gates[0])
	// The rejected low goes; the waiting medium shows and is sent.
	until(t, a, texts("42", "priority")+` === 'medium,medium'`)
	waitFor(t, "the second write", func() bool { return len(f.mutations()) == 2 })
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === 'v4' && `+attr("42", "priority", "data-state")+` === null`)
	shown := eval[[]string](t, a, `window.__shown`)
	if slices.Contains(shown, "high") {
		t.Fatalf("priority showed %v: the rejection fell back to the old value while a newer write was pending", shown)
	}

	// A write that succeeds, then a newer one that is rejected: the
	// field stays on the success and shows the error.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")+`; `+click("priority-42-low")))
	waitFor(t, "the held success", func() bool { return len(f.mutations()) == 3 })
	close(gates[2])
	waitFor(t, "the rejected write", func() bool { return len(f.mutations()) == 4 })
	until(t, a, attr("42", "priority", "data-state")+` === 'error'`)
	if got := eval[string](t, a, texts("42", "priority")); got != "urgent,urgent" {
		t.Fatalf("after a rejection following a success: %q, want urgent", got)
	}
	if got := eval[string](t, a, attr("42", "priority", "data-cui-live-version")); got != "v5" {
		t.Errorf("version = %q, want v5", got)
	}
}

func TestLiveConflictAppliesTheAuthoritativeValue(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	// Another session moved priority; this page was not told.
	f.set("42", "priority", "medium", false)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, attr("42", "priority", "data-state")+` === 'error'`)
	if got := eval[string](t, a, texts("42", "priority")); got != "medium,medium" {
		t.Fatalf("after a 409: %q, want the authoritative medium", got)
	}
	if got := eval[string](t, a, attr("42", "priority", "data-cui-live-version")); got != "v4" {
		t.Errorf("version after a 409 = %q, want v4", got)
	}
	if m := f.mutations(); len(m) != 1 || m[0].Status != 409 {
		t.Fatalf("writes = %+v, want one answered 409", m)
	}
}

func TestLiveRemoteChangeDuringAPendingWrite(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	gate := make(chan struct{})
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return gate, 0
		}
		return nil, 0
	}
	a := open(t, f)
	b, cancel := chromedp.NewContext(a)
	t.Cleanup(cancel)
	visit(t, b, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the held write", func() bool { return len(f.mutations()) == 1 })
	// Another session changes the same record's status while the write
	// is in flight: the refresh raises confirmed but leaves the prediction.
	f.set("42", "status", "done", true)
	until(t, a, texts("42", "status")+` === 'done'`)
	if got := eval[string](t, a, texts("42", "priority")+` + '|' + `+attr("42", "priority", "data-state")); got != "urgent,urgent|pending" {
		t.Fatalf("priority during the refresh = %q, want the pending prediction", got)
	}
	close(gate)
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === 'v5' && `+attr("42", "priority", "data-state")+` === null`)
	until(t, b, texts("42", "priority")+` === 'urgent,urgent' && `+texts("42", "status")+` === 'done'`)
	if got := eval[string](t, a, texts("42", "priority")); got != "urgent,urgent" {
		t.Fatalf("writer after settling = %q", got)
	}
}

func TestLiveDefersARegionWhileEditing(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	// Real clicks, so focus moves and focusout fires as it does for a reader.
	chromedptest.MustDo(t, a, chromedp.Click(chromedp.ID(`note`)))
	f.set("42", "priority", "urgent", true)
	// The field outside the region proves the sync landed.
	until(t, a, `document.querySelector('#aside [data-cui-live-field="issues.priority"]').textContent === 'urgent'`)
	time.Sleep(300 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 0" {
		t.Fatalf("region swapped under a focused input: %q", got)
	}
	chromedptest.MustDo(t, a, chromedp.Click(chromedp.ID(`ready`)))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)

	// Typed text the reader has not sent holds the region past the blur.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('note').value = 'draft'`))
	n := f.syncCount()
	f.set("43", "priority", "urgent", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent + '|' + document.getElementById('note').value`); got != "urgent: 1|draft" {
		t.Fatalf("region swapped over unsent typing: %q", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`const n = document.getElementById('note'); n.value = ''; n.dispatchEvent(new FocusEvent('focusout', {bubbles: true}))`))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 2'`)
}

func TestLiveDefersARegionDuringADragAndAnOpenMenu(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("list", "list") + `<ol><li data-hui-sortable-item id="card">card</li></ol>` +
			`<details data-hui-menu id="menu"><summary>Menu</summary>items</details>`
	})
	a := open(t, f)
	// A sortable item inside the region and a drag in progress anywhere.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('list').append(Object.assign(document.createElement('div'), {innerHTML: '<span data-hui-sortable-item></span>'})); document.getElementById('card').classList.add('is-dragging')`))
	n := f.syncCount()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 0" {
		t.Fatalf("region swapped during a drag: %q", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('card').classList.remove('is-dragging'); document.dispatchEvent(new Event('dragend'))`))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)

	// An open menu inside the region holds it until it closes.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`const m = document.getElementById('menu'); document.getElementById('list').append(m); m.open = true`))
	n = f.syncCount()
	f.set("43", "priority", "urgent", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 1" {
		t.Fatalf("region swapped under an open menu: %q", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('menu').open = false`))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 2'`)
}

func TestLiveSwapKeepsFocusDetailsAndScroll(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('more').open = true; document.getElementById('scroller').scrollTop = 100; document.getElementById('focusme').focus(); window.__old = document.getElementById('focusme')`))
	f.set("42", "priority", "urgent", true)
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)
	got := eval[string](t, a, `[!window.__old.isConnected, document.activeElement === document.getElementById('focusme'), document.getElementById('more').open, document.getElementById('scroller').scrollTop].join()`)
	if got != "true,true,true,100" {
		t.Fatalf("after the swap [old button gone, focus on new button, details open, scroll] = %s", got)
	}
	// Panels without an id are told apart by their summary and their place, and a focused summary stays focused.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`const add = document.querySelectorAll('.add')[1]; add.open = true; add.querySelector('summary').focus(); window.__old = add`))
	f.set("43", "priority", "urgent", true)
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 2'`)
	if got := eval[string](t, a, `(() => { const [one, two] = document.querySelectorAll('.add'); return [window.__old.isConnected, one.open, two.open, document.activeElement === two.querySelector('summary')].join(); })()`); got != "false,false,true,true" {
		t.Fatalf("after the swap [old panel there, first open, second open, its summary focused] = %s", got)
	}
}

// A focused control nothing names is not looked for again, and the regions after its own still swap.
func TestLiveSwapGoesOnWithoutANameForTheFocusedControl(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") + f.region("list", "list") })
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`window.__failed = []; addEventListener('error', (e) => __failed.push(e.message)); addEventListener('unhandledrejection', (e) => __failed.push(String(e.reason)));
window.__old = document.getElementById('focusme'); __old.removeAttribute('id'); __old.focus()`))
	f.set("42", "priority", "urgent", true)
	until(t, a, `!window.__old.isConnected`)
	if got := eval[string](t, a, `[...document.querySelectorAll('[id=sum]')].map((s) => s.textContent).join() + '|' + window.__failed.join()`); got != "urgent: 1,urgent: 1|" {
		t.Fatalf("both regions and any script error = %q", got)
	}
}

// bumpIssues is a batch frame bumping "issues", unkeyed, with no commit id.
const bumpIssues = `{"b":[{"k":"issues"}]}`

func TestLiveIDGapAndResetFrameRereadEverything(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("list", "list") + f.region("count", "count-a") + f.region("c42", "card-42") + f.region("c43", "card-43")
	})
	a := open(t, f)
	// A change whose frame was lost: the next frame's id skips.
	f.set("42", "priority", "urgent", false)
	n := f.syncCount()
	f.eachConn(func(c *fakeConn) { c.send("island", `{"island":"none","html":""}`, 2) })
	waitFor(t, "the reread", func() bool { return f.syncCount() > n })
	if s := f.syncAt(n); len(s.Regions) != 4 {
		t.Fatalf("sync after an id gap sent %d regions, want all 4", len(s.Regions))
	}
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)

	// The server's reset frame does the same.
	f.set("43", "priority", "urgent", false)
	n = f.syncCount()
	f.eachConn(func(c *fakeConn) { c.send("live", `{"r":1}`, 0) })
	waitFor(t, "the reread", func() bool { return f.syncCount() > n })
	if s := f.syncAt(n); len(s.Regions) != 4 {
		t.Fatalf("sync after {r:1} sent %d regions, want all 4", len(s.Regions))
	}
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 2'`)

	// A bump of one address sends only the regions that follow it.
	f.set("42", "priority", "low", false)
	n = f.syncCount()
	f.bump("card/42")
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	if s := f.syncAt(n); len(s.Regions) != 1 || s.Regions[0].D != "card-42" {
		t.Fatalf("sync after a bump of card/42 sent %+v, want card-42 only", s.Regions)
	}
	// A record tag on a followed address leaves out a region that shows
	// another record.
	n = f.syncCount()
	f.mu.Lock()
	f.live("", map[string]any{"b": []any{entry("card/42", "y1", []string{"t43"}), entry("issues", "y1", []string{"t43"})}})
	f.mu.Unlock()
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	for _, r := range f.syncAt(n).Regions {
		if r.D == "card-42" {
			t.Fatalf("a bump naming record 43 reread card-42: %+v", f.syncAt(n).Regions)
		}
	}
	until(t, a, `document.querySelector('#c42 .card').textContent === 'low'`)
}

func TestLiveCoalescesFramesIntoOneSyncInFlight(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	open(t, f)
	gate := make(chan struct{})
	held := f.syncCount()
	f.mu.Lock()
	f.syncHook = func(i int) chan struct{} {
		if i == held {
			return gate
		}
		return nil
	}
	f.mu.Unlock()
	f.eachConn(func(c *fakeConn) { c.send("live", bumpIssues, 0) })
	waitFor(t, "the held sync", func() bool { return f.syncCount() == held+1 })
	for range 20 {
		f.eachConn(func(c *fakeConn) { c.send("live", bumpIssues, 0) })
	}
	time.Sleep(500 * time.Millisecond)
	if n := f.syncCount(); n != held+1 {
		t.Fatalf("%d syncs started while one was in flight", n-held-1)
	}
	close(gate)
	waitFor(t, "the follow-up sync", func() bool { return f.syncCount() == held+2 })
	time.Sleep(700 * time.Millisecond)
	if n := f.syncCount(); n != held+2 {
		t.Fatalf("20 frames during a sync led to %d syncs after it, want 1", n-held-1)
	}
}

// A new stream rereads everything the page shows: it may have missed a
// commit while it was down.
func TestLiveReconnectRereadsEverything(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") + f.region("count", "count-a") })
	a := open(t, f)
	f.set("42", "priority", "urgent", false)
	n := f.syncCount()
	f.eachConn(func(c *fakeConn) { close(c.done) })
	waitFor(t, "the second stream", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.nconn == 2
	})
	waitFor(t, "the reread", func() bool { return f.syncCount() > n && len(f.syncAt(f.syncCount()-1).Regions) == 2 })
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)
}

func TestLiveLostRecordsLeaveAndGoneRegionsStop(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return listPage(f) + `<section id="nope" data-cui-live="forbidden"><p>row the viewer may no longer read</p></section>`
	})
	a := open(t, f)
	if s := f.syncAt(0); len(s.Regions) != 2 {
		t.Fatalf("first sync sent %d regions, want 2", len(s.Regions))
	}
	f.remove("43")
	until(t, a, `document.querySelectorAll('[data-cui-live-id="43"][data-cui-live-field]').length === 0`)
	// The element stays, so the layout holds, but what the viewer may no
	// longer read leaves the screen.
	until(t, a, `document.getElementById('nope')?.childNodes.length === 0`)
	n := f.syncCount()
	f.set("42", "priority", "low", true)
	waitFor(t, "a later sync", func() bool { return f.syncCount() > n })
	for i := 1; i < f.syncCount(); i++ {
		for _, x := range f.syncAt(i).Regions {
			if x.D == "forbidden" {
				t.Fatalf("sync %d still sent the gone region", i)
			}
		}
	}
}

// A region that left the page is not synced again; the sync holds no
// state on the server to drop.
func TestLiveRegionsThatLeaveAreNotSynced(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") + f.region("count", "count-a") })
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('count').remove()`))
	n := f.syncCount()
	f.set("42", "priority", "low", true)
	waitFor(t, "a later sync", func() bool { return f.syncCount() > n })
	if s := f.syncAt(n); len(s.Regions) != 1 || s.Regions[0].D != "list" {
		t.Fatalf("regions = %+v, want the list only", s.Regions)
	}
}

func TestLiveBoundsRegionsAndRecordsPerSync(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		b := ""
		for i := range 300 {
			b += fmt.Sprintf(`<div data-cui-live="count-%d" data-cui-live-tag="x" data-cui-live-ch="issues"></div><span data-cui-live-field="issues.priority" data-cui-live-id="r%d" data-cui-live-version="v1">x</span>`, i, i)
		}
		return b
	})
	open(t, f)
	s := f.syncAt(0)
	if len(s.Regions) != 256 || len(s.Recs["issues"]) != 256 {
		t.Fatalf("first sync held %d regions and %d records, want 256 of each", len(s.Regions), len(s.Recs["issues"]))
	}
}

func TestLiveNavigationDropsUnsentWrites(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	gate := make(chan struct{})
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return gate, 0
		}
		return nil, 0
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")+`; `+click("priority-42-medium")+`; window.dispatchEvent(new CustomEvent('gofastr:navigate', {detail: {}}))`))
	if got := eval[string](t, a, `document.getElementById('priority-42-medium').getAttribute('data-state') + '|' + `+texts("42", "priority")); got != "error|low,low" {
		t.Fatalf("after navigating = %q, want the dropped trigger in error and the in-flight prediction shown", got)
	}
	close(gate)
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === 'v4'`)
	time.Sleep(400 * time.Millisecond)
	if m := f.mutations(); len(m) != 1 || m[0].Value != "low" {
		t.Fatalf("writes = %+v, want only the one in flight", m)
	}
	if got := eval[string](t, a, texts("42", "priority")); got != "low,low" {
		t.Fatalf("after the in-flight write settled = %q", got)
	}
}

func TestLiveModulesStayOffPagesWithoutMarkers(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(*fakeLive) string { return `<p>plain</p>` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	time.Sleep(1500 * time.Millisecond)
	for _, m := range []string{"sse", "live", "live-region", "live-write"} {
		if f.loaded(m) {
			t.Errorf("module %s loaded on a page with no live marker", m)
		}
	}
	if got := eval[bool](t, ctx, `!window.__gofastr.loadedModules?.live && !window.__gofastr._liveW`); !got {
		t.Error("the live module ran on a page with no live marker")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nconn != 0 {
		t.Errorf("%d SSE connections opened on a page with no live marker", f.nconn)
	}
}

func TestLiveWriteTriggerAloneLoadsWithoutAStream(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.option("42", "priority", "urgent") })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	until(t, ctx, `!!window.__gofastr?.loadedModules?.['live-write']`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the write", func() bool { return len(f.mutations()) == 1 })
	until(t, ctx, `document.getElementById('priority-42-urgent').getAttribute('data-state') === null`)
	if m := f.mutations()[0]; m.Value != "urgent" || m.V != "v3" || len(m.Want) != 0 {
		t.Errorf("write = %+v, want urgent on the trigger's own version v3 and no address wanted", m)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nconn != 0 {
		t.Errorf("a page with only a write trigger opened %d SSE connections", f.nconn)
	}
}

func TestLiveWaitingWriteIsNotRebasedOverAnotherSessionsChange(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	gate := make(chan struct{})
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return gate, 0
		}
		return nil, 0
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")+`; `+click("priority-42-urgent")))
	waitFor(t, "the held write", func() bool { return len(f.mutations()) == 1 })
	// Another session sets the same field while low is in flight and
	// urgent waits; this page learns of it before either settles.
	f.set("42", "priority", "medium", true)
	until(t, a, `document.querySelector('[data-cui-live-field="issues.priority"][data-cui-live-id="42"]').getAttribute('data-cui-live-version') === 'v4'`)
	close(gate)
	waitFor(t, "the waiting write", func() bool { return len(f.mutations()) == 2 })
	until(t, a, attr("42", "priority", "data-state")+` === 'error'`)
	m := f.mutations()
	if m[1].Value != "urgent" || m[1].V != "v3" || m[1].Status != 409 {
		t.Fatalf("waiting write = %+v: it was clicked before the other session's change, so it keeps its own base v3 and conflicts", m[1])
	}
	if got := eval[string](t, a, texts("42", "priority")); got != "medium,medium" {
		t.Fatalf("after both conflicts = %q, want the other session's medium", got)
	}
}

// A write that moves a sibling field too (a hook setting completed_at
// along with status) reaches the writer's page through its answer, which
// renders every field the page holds of the record, before any sync.
func TestLiveAnswerRefreshesEveryHeldField(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("sum", "sum") + f.option("42", "priority", "urgent") + f.field("42", "priority") + f.field("42", "status")
	})
	f.mutAfter = func(int) { f.recs["42"].f["status"] = "triaged" }
	a := open(t, f)
	// Every later sync waits, so only the write's answer can bring status.
	held := make(chan struct{})
	defer close(held)
	f.mu.Lock()
	syncs := len(f.syncs)
	f.syncHook = func(i int) chan struct{} {
		if i >= syncs {
			return held
		}
		return nil
	}
	f.mu.Unlock()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, texts("42", "priority")+` === 'urgent'`)
	until(t, a, texts("42", "status")+` === 'triaged'`)
}

func init() { live.EnsureRegistered() }
