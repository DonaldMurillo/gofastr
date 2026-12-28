package live_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/devmode"
	"github.com/DonaldMurillo/gofastr/internal/retired"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// --- Shared helpers ---------------------------------------------------

func newTestLive(t *testing.T, j journal.Journal, opts ...framework.AppOption) (*live.Live, *sql.DB) {
	t.Helper()
	d := sqltest.OpenMemory(t)
	factory := func() *framework.App {
		return framework.NewApp(append([]framework.AppOption{framework.WithDB(d)}, opts...)...)
	}
	l, err := live.New(j, factory)
	if err != nil {
		t.Fatalf("live.New: %v", err)
	}
	return l, d
}

func oneConnLive(t *testing.T) (*protocol.Tools, *sql.DB) {
	t.Helper()
	d, cleanup, err := db.EphemeralSQLite("kiln-live-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	d.SetMaxOpenConns(1)
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp(framework.WithDB(d)) })
	if err != nil {
		t.Fatal(err)
	}
	return protocol.New(l), d
}

func newEntry(t *testing.T, id string, ts time.Time, kind journal.Kind, op journal.Op, payload any) journal.Entry {
	t.Helper()
	e, err := journal.NewEntry(id, ts, kind, op, payload)
	if err != nil {
		t.Fatalf("NewEntry: %v", err)
	}
	return e
}

func applyEdit(t *testing.T, l *live.Live, id string, op journal.Op, payload any) {
	t.Helper()
	if err := l.Apply(newEntry(t, id, time.Now(), journal.KindWorldEdit, op, payload)); err != nil {
		t.Fatalf("apply %s: %v", op, err)
	}
}

func mustOK(t *testing.T, what string, r protocol.Result) {
	t.Helper()
	if !r.OK {
		t.Fatalf("%s: %+v", what, r)
	}
}

func approve(t *testing.T, tools *protocol.Tools, id, op, name string) {
	t.Helper()
	mustOK(t, "propose_plan", tools.ProposePlan(t.Context(), protocol.ProposePlanArgs{
		PlanID: id, Steps: []string{op + " " + name},
		Targets: []journal.PlanTarget{{Op: op, Name: name}},
	}))
	mustOK(t, "approve_plan", tools.ApprovePlan(t.Context(), protocol.ApprovePlanArgs{PlanID: id}))
}

func columnsOf(t *testing.T, d *sql.DB, table string) []string {
	t.Helper()
	var joined sql.NullString
	if err := d.QueryRow(`SELECT group_concat(name, ',') FROM pragma_table_info(?)`, table).Scan(&joined); err != nil {
		t.Fatal(err)
	}
	if !joined.Valid {
		return nil
	}
	return strings.Split(joined.String, ",")
}

func count(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func checkConnRestored(t *testing.T, d *sql.DB) {
	t.Helper()
	if n := count(t, d, `PRAGMA foreign_keys`); n != 1 {
		t.Errorf("foreign_keys = %d, want 1", n)
	}
	if n := count(t, d, `PRAGMA legacy_alter_table`); n != 0 {
		t.Errorf("legacy_alter_table = %d, want 0", n)
	}
	if n := count(t, d, `SELECT count(*) FROM sqlite_master WHERE name LIKE '_kiln_rebuild_%'`); n != 0 {
		t.Errorf("%d set-aside tables left behind", n)
	}
}

func query(t *testing.T, d *sql.DB, q string, args ...any) []string {
	t.Helper()
	rows, err := d.Query(q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		for i := range vals {
			vals[i] = new(any)
		}
		if err := rows.Scan(vals...); err != nil {
			t.Fatal(err)
		}
		words := make([]string, len(vals))
		for i, v := range vals {
			words[i] = fmt.Sprint(*v.(*any))
		}
		out = append(out, strings.Join(words, " "))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func describeTable(t *testing.T, d *sql.DB, b *strings.Builder, table string) {
	t.Helper()
	fmt.Fprintf(b, "table %s\n", table)
	var cols []string
	for _, c := range query(t, d, `SELECT name FROM pragma_table_info(?) ORDER BY name`, table) {
		if c != "created_at" && c != "updated_at" {
			cols = append(cols, `"`+c+`"`)
		}
	}
	for _, q := range []string{
		`SELECT 'column', name, type, "notnull", dflt_value, pk FROM pragma_table_info(?) ORDER BY name`,
		`SELECT 'key', "from", "table", "to" FROM pragma_foreign_key_list(?) ORDER BY "from"`,
		`SELECT 'unique', group_concat(c.name) FROM pragma_index_list(?) i, pragma_index_info(i.name) c WHERE i."unique" GROUP BY i.name ORDER BY 2`,
	} {
		for _, line := range query(t, d, q, table) {
			fmt.Fprintln(b, " ", line)
		}
	}
	for _, line := range query(t, d, `SELECT 'row', `+strings.Join(cols, ", ")+` FROM "`+table+`" ORDER BY `+strings.Join(cols, ", ")) {
		fmt.Fprintln(b, " ", line)
	}
}

func databaseOf(t *testing.T, d *sql.DB) string {
	t.Helper()
	var b strings.Builder
	for _, table := range query(t, d, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name NOT LIKE 'gofastr_%' ORDER BY name`) {
		describeTable(t, d, &b, table)
	}
	return b.String()
}

func openSSEStream(t *testing.T, l *live.Live) (*http.Response, context.CancelFunc) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(l.ServeSSE))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/.kiln/events", nil)
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp, cancel
}

func recvEvent(t *testing.T, ch <-chan live.Event) live.Event {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(time.Second):
		t.Fatal("no event on the bus")
		return live.Event{}
	}
}

// --- Fallback HTML & ResponseController ---

func TestFallbackMixedCaseHTML(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())
	const fallback = "<p>fallback</p>"
	l.SetFallbackHTML(fallback)
	for _, tc := range []struct {
		method, accept string
		want           bool
	}{
		{http.MethodGet, "application/json, Text/HTML; charset=utf-8", true},
		{http.MethodHead, "Text/HTML", true},
		{http.MethodGet, "", true},
		{http.MethodGet, "*/*", true},
		{http.MethodGet, "text/html;q=0", true},
		{http.MethodGet, `application/json; profile="unterminated, text/html`, true},
		{http.MethodGet, "application/json", false},
		{http.MethodGet, "application/xhtml+xml", false},
		{http.MethodPost, "text/html", false},
	} {
		req := httptest.NewRequest(tc.method, "/missing", nil)
		req.Header.Set("Accept", tc.accept)
		rec := httptest.NewRecorder()
		l.ServeHTTP(rec, req)
		if got := rec.Body.String() == fallback; got != tc.want {
			t.Errorf("%s Accept %q: fallback = %v, want %v", tc.method, tc.accept, got, tc.want)
		}
	}
}

type acceptResp struct {
	status   int
	location string
	fallback bool
}

func checkAcceptCase(t *testing.T, h http.Handler, lines []string, fallback string, want acceptResp) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/missing", nil)
	for _, line := range lines {
		req.Header.Add("Accept", line)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := (acceptResp{rec.Code, rec.Header().Get("Location"), rec.Body.String() == fallback}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestHTMLAcceptFieldLineParity(t *testing.T) {
	const login, fallback = "/login", "<p>fallback</p>"
	l, _ := newTestLive(t, journal.NewMemory())
	l.SetFallbackHTML(fallback)
	requireSession := auth.RequireSession(auth.WithRedirectOnFail(login))(http.NotFoundHandler())
	cases := []struct {
		name   string
		lines  []string
		accept bool
	}{
		{"split", []string{"application/json", "text/html"}, true},
		{"combined", []string{"application/json, text/html"}, true},
		{"JSON only", []string{"application/json"}, false},
		{"blank before JSON", []string{"", "application/json"}, false},
		{"blank before HTML", []string{" ", "text/html"}, true},
		{"split with zero quality", []string{"application/json", "text/html;q=0"}, true},
	}
	for _, site := range []struct {
		name        string
		handler     http.Handler
		html, other acceptResp
	}{
		{"auth", requireSession, acceptResp{status: http.StatusSeeOther, location: login}, acceptResp{status: http.StatusUnauthorized}},
		{"kiln", l, acceptResp{status: http.StatusOK, fallback: true}, acceptResp{status: http.StatusNotFound}},
	} {
		for _, tc := range cases {
			want := site.other
			if tc.accept {
				want = site.html
			}
			t.Run(site.name+"/"+tc.name, func(t *testing.T) {
				checkAcceptCase(t, site.handler, tc.lines, fallback, want)
			})
		}
	}
}

func TestHTMLFallbackStreamsAppRoute(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())
	l.SetFallbackFunc(func(*http.Request) string { return "<p>fallback</p>" })
	for _, accept := range []string{"text/event-stream", "text/html"} {
		t.Run(accept, func(t *testing.T) {
			path := "/stream/" + accept
			rec := httptest.NewRecorder()
			l.App().Router().Get(path, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: ready\n\n")
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Errorf("Flush: %v", err)
				}
				if !rec.Flushed || rec.Body.String() != "data: ready\n\n" {
					t.Errorf("before return: flushed=%v body=%q", rec.Flushed, rec.Body.String())
				}
				_, _ = io.WriteString(w, "data: done\n\n")
			}))
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Accept", accept)
			l.ServeHTTP(rec, req)
			res := rec.Result()
			defer res.Body.Close()
			if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" ||
				rec.Body.String() != "data: ready\n\ndata: done\n\n" {
				t.Errorf("stream = %d %v %q", res.StatusCode, res.Header, rec.Body.String())
			}
		})
	}
}

func TestHTMLFallbackReplacesMatched404(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory(), framework.WithoutDefaultMiddleware())
	const fallback = "<p>fallback</p>"
	l.SetFallbackHTML(fallback)
	l.App().Router().Get("/registered", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Del("X-Kiln-Server")
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("X-App-Only", "discard me")
		w.WriteHeader(http.StatusNotFound)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "app not found")
		_, _ = io.Copy(w, struct{ io.Reader }{strings.NewReader("discard this too")})
		if err := http.NewResponseController(w).Flush(); !errors.Is(err, http.ErrNotSupported) {
			t.Errorf("Flush after 404: %v", err)
		}
	}))
	req := httptest.NewRequest(http.MethodGet, "/registered", nil)
	req = req.WithContext(retired.ProductionContext(t, req.Context()))
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	res := rec.Result()
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || rec.Body.String() != fallback || rec.Flushed {
		t.Errorf("fallback = %d %q flushed=%v", res.StatusCode, rec.Body.String(), rec.Flushed)
	}
	for name, want := range map[string]string{
		"Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store",
		"X-Kiln-Server": "kiln", "X-App-Only": "",
	} {
		if got := res.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

type fallbackResponseRecorder struct {
	*httptest.ResponseRecorder
	hints    []int
	deadline time.Time
	copied   bool
}

func (r *fallbackResponseRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.copied = true
	return io.Copy(r.ResponseRecorder, src)
}

func (r *fallbackResponseRecorder) SetWriteDeadline(deadline time.Time) error {
	r.deadline = deadline
	return nil
}

func (r *fallbackResponseRecorder) WriteHeader(code int) {
	if code == http.StatusEarlyHints {
		r.hints = append(r.hints, code)
		return
	}
	r.ResponseRecorder.WriteHeader(code)
}

func TestHTMLFallbackReplaces404AfterEarlyHints(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory(), framework.WithoutDefaultMiddleware())
	const fallback = "<p>fallback</p>"
	l.SetFallbackHTML(fallback)
	l.App().Router().Get("/missing-data", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("X-App-Only", "discard me")
		http.NotFound(w, r)
	}))
	req := httptest.NewRequest(http.MethodGet, "/missing-data", nil)
	req = req.WithContext(retired.ProductionContext(t, req.Context()))
	req.Header.Set("Accept", "text/html")
	rec := &fallbackResponseRecorder{ResponseRecorder: httptest.NewRecorder()}
	l.ServeHTTP(rec, req)
	res := rec.Result()
	defer res.Body.Close()
	if len(rec.hints) != 1 || rec.hints[0] != http.StatusEarlyHints || res.StatusCode != http.StatusOK || rec.Body.String() != fallback ||
		res.Header.Get("Content-Type") != "text/html; charset=utf-8" || res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("X-App-Only") != "" {
		t.Errorf("fallback after 103: hints=%v status=%d hdr=%v body=%q", rec.hints, res.StatusCode, res.Header, rec.Body.String())
	}
}

func startFallbackResponse(t *testing.T, mode string, w http.ResponseWriter, rec *fallbackResponseRecorder) {
	t.Helper()
	switch mode {
	case "flush-first":
		if f, ok := w.(http.Flusher); !ok {
			t.Error("writer does not implement http.Flusher")
		} else {
			f.Flush()
		}
	case "write-first":
		_, _ = io.WriteString(w, "begin")
		if rec.Body.String() != "begin" {
			t.Errorf("before return: body = %q", rec.Body.String())
		}
	case "copy-first":
		_, _ = io.Copy(w, struct{ io.Reader }{strings.NewReader("begin")})
		if !rec.copied || rec.Body.String() != "begin" {
			t.Errorf("before return: ReadFrom=%v body=%q", rec.copied, rec.Body.String())
		}
	case "explicit-status":
		w.WriteHeader(http.StatusAccepted)
		if rec.Code != http.StatusAccepted {
			t.Errorf("before return: status = %d", rec.Code)
		}
	}
}

func TestHTMLFallbackResponseController(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory(), framework.WithoutDefaultMiddleware())
	l.SetFallbackHTML("<p>fallback</p>")
	deadline := time.Unix(100, 0)
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"flush-first", http.StatusOK}, {"write-first", http.StatusOK},
		{"copy-first", http.StatusOK}, {"explicit-status", http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &fallbackResponseRecorder{ResponseRecorder: httptest.NewRecorder()}
			path := "/stream/" + tc.name
			l.App().Router().Get(path, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if err := http.NewResponseController(w).SetWriteDeadline(deadline); err != nil {
					t.Errorf("SetWriteDeadline: %v", err)
				}
				w.WriteHeader(http.StatusEarlyHints)
				startFallbackResponse(t, tc.name, w, rec)
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, "end")
			}))
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req = req.WithContext(retired.ProductionContext(t, req.Context()))
			req.Header.Set("Accept", "text/html")
			l.ServeHTTP(rec, req)
			if rec.deadline != deadline || len(rec.hints) != 1 || rec.Code != tc.status || !strings.HasSuffix(rec.Body.String(), "end") {
				t.Errorf("deadline=%v hints=%v status=%d body=%q", rec.deadline, rec.hints, rec.Code, rec.Body.String())
			}
			if tc.name == "flush-first" && !rec.Flushed {
				t.Error("direct http.Flusher did not flush")
			}
		})
	}
}

// --- Mutator, Reload, SSE, Undo, Docs/Debug, OpenAPI ---

func TestNewLiveReplaysJournal(t *testing.T) {
	j := journal.NewMemory()
	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	if _, err := j.Append(newEntry(t, "1", time.Now(), journal.KindWorldEdit, journal.OpAddEntity, journal.AddEntityPayload{Entity: posts})); err != nil {
		t.Fatal(err)
	}
	l, _ := newTestLive(t, j)
	if _, ok := l.Session().World.Entities["posts"]; !ok {
		t.Fatal("expected posts entity from replay")
	}
}

func TestApplyAddEntityPersistsAndRebuilds(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())
	applyEdit(t, l, "1", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}},
	}})
	if _, ok := l.Session().World.Entities["posts"]; !ok {
		t.Error("session missing posts")
	}
	if n, _ := l.Journal().Len(); n != 1 {
		t.Errorf("journal len = %d, want 1", n)
	}
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/posts", nil))
	if rec.Code == http.StatusNotFound {
		t.Errorf("/api/posts got 404 after Apply")
	}
}

func TestApplyInvalidEntryDoesNotPersist(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())
	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	applyEdit(t, l, "1", journal.OpAddEntity, journal.AddEntityPayload{Entity: posts})
	if err := l.Apply(newEntry(t, "2", time.Now(), journal.KindWorldEdit, journal.OpAddEntity, journal.AddEntityPayload{Entity: posts})); err == nil {
		t.Fatal("duplicate add_entity should error")
	}
	if n, _ := l.Journal().Len(); n != 1 {
		t.Errorf("journal len = %d, want 1", n)
	}
}

func TestReloadRecoversFromJournal(t *testing.T) {
	j := journal.NewMemory()
	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	if _, err := j.Append(newEntry(t, "1", time.Now(), journal.KindWorldEdit, journal.OpAddEntity, journal.AddEntityPayload{Entity: posts})); err != nil {
		t.Fatal(err)
	}
	l, _ := newTestLive(t, j)
	if _, err := j.Append(newEntry(t, "2", time.Now(), journal.KindWorldEdit, journal.OpAddPage,
		journal.AddPagePayload{Page: &world.Page{Path: "/x", Type: "page", Tree: world.Node{Kind: "div"}}})); err != nil {
		t.Fatal(err)
	}
	if err := l.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if _, ok := l.Session().World.Pages["/x"]; !ok {
		t.Error("Reload missed out-of-band journal entry")
	}
}

func TestApplyBroadcastsEvent(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())
	ch, unsub := l.Subscribe()
	defer unsub()
	applyEdit(t, l, "e1", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "body", Type: "string"}},
	}})
	ev := recvEvent(t, ch)
	if ev.EntryID != "e1" || ev.Kind != string(journal.KindWorldEdit) || ev.Summary != "name=posts fields=2" {
		t.Errorf("unexpected event: %+v", ev)
	}
}

func readSSEUntil(r io.Reader, marker string, limit int, deadline time.Time) string {
	buf := bufio.NewReader(r)
	out := make([]byte, 0, limit)
	for time.Now().Before(deadline) && len(out) < limit {
		b, err := buf.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			continue
		}
		out = append(out, b)
		if strings.Contains(string(out), marker) {
			break
		}
	}
	return string(out)
}

func TestSSEHandlerStreamsEvents(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())
	resp, cancel := openSSEStream(t, l)
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("Content-Type = %q", resp.Header.Get("Content-Type"))
	}
	var wg sync.WaitGroup
	wg.Add(1)
	got := make(chan string, 1)
	go func() {
		defer wg.Done()
		got <- readSSEUntil(resp.Body, `"entry_id":"e1"`, 2048, time.Now().Add(2*time.Second))
	}()
	time.Sleep(50 * time.Millisecond)
	applyEdit(t, l, "e1", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}},
	}})
	select {
	case body := <-got:
		if !strings.Contains(body, "e1") {
			t.Errorf("SSE body missing e1: %q", body)
		}
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("SSE handler did not stream event")
	}
	cancel()
	wg.Wait()
}

func TestBroadcasterMultipleSubscribers(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())
	a, unsubA := l.Subscribe()
	b, unsubB := l.Subscribe()
	defer unsubA()
	defer unsubB()
	applyEdit(t, l, "e1", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}},
	}})
	for name, ch := range map[string]<-chan live.Event{"a": a, "b": b} {
		if ev := recvEvent(t, ch); ev.EntryID != "e1" {
			t.Errorf("subscriber %s got %v", name, ev)
		}
	}
}

func TestUndoBroadcastsEvent(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())
	ch, unsub := l.Subscribe()
	defer unsub()
	applyEdit(t, l, "e1", journal.OpAddPage, journal.AddPagePayload{Page: &world.Page{Path: "/about", Tree: world.Node{Kind: "div"}}})
	if ev := recvEvent(t, ch); ev.Kind != string(journal.KindWorldEdit) {
		t.Fatalf("first event kind = %q", ev.Kind)
	}
	if err := l.UndoLast(); err != nil {
		t.Fatalf("UndoLast: %v", err)
	}
	if ev := recvEvent(t, ch); ev.Kind != live.EventUndo {
		t.Errorf("undo event kind = %q, want %q", ev.Kind, live.EventUndo)
	}
}

func TestReloadClientCoversEveryEdit(t *testing.T) {
	rec := httptest.NewRecorder()
	live.ServeReloadJS(rec, httptest.NewRequest("GET", "/.kiln/reload.js", nil))
	js := rec.Body.String()
	if strings.Contains(js, "RELOAD_OPS") {
		t.Error("reload client still gates world_edit on RELOAD_OPS")
	}
	for _, ev := range []string{"'world_edit'", "'session_reset'", "'" + live.EventUndo + "'"} {
		if !strings.Contains(js, "addEventListener("+ev) {
			t.Errorf("reload client missing %s", ev)
		}
	}
}

func TestReloadClientFollowsLikeTheOthers(t *testing.T) {
	rec := httptest.NewRecorder()
	live.ServeReloadJS(rec, httptest.NewRequest("GET", "/.kiln/reload.js", nil))
	js := rec.Body.String()
	if !strings.Contains(js, devmode.FollowJS) || strings.Count(js, "new EventSource(") != 1 || !strings.Contains(js, "{ insist: true, ") {
		t.Error("reload client does not use devmode.FollowJS with insist: true")
	}
}

type previewRoleUser struct{ roles []string }

func (u previewRoleUser) GetRoles() []string { return u.roles }

func assertDocsDebugRequest(t *testing.T, l *live.Live, ctx context.Context, path string, want int, contains string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code != want || !strings.Contains(rec.Body.String(), contains) {
		t.Errorf("GET %s = %d %s; want %d containing %q", path, rec.Code, rec.Body, want, contains)
	}
}

func checkDocsDebugEnabled(t *testing.T, l *live.Live, bg, member, admin context.Context) {
	t.Helper()
	for _, path := range []string{"/api/posts/llm.md", "/api/llm.md"} {
		assertDocsDebugRequest(t, l, bg, path, http.StatusUnauthorized, "Unauthorized")
		assertDocsDebugRequest(t, l, member, path, http.StatusOK, "posts")
		assertDocsDebugRequest(t, l, admin, path, http.StatusOK, "posts")
	}
	for _, path := range []string{"/.debug/stats", "/.debug/goroutineleak"} {
		assertDocsDebugRequest(t, l, bg, path, http.StatusUnauthorized, "Unauthorized")
		assertDocsDebugRequest(t, l, member, path, http.StatusForbidden, "Forbidden")
	}
	assertDocsDebugRequest(t, l, admin, "/.debug/stats", http.StatusOK, `"pid"`)
	if pprof.Lookup("goroutineleak") == nil {
		assertDocsDebugRequest(t, l, admin, "/.debug/goroutineleak", http.StatusNotImplemented, "Not Implemented")
	} else {
		assertDocsDebugRequest(t, l, admin, "/.debug/goroutineleak", http.StatusOK, "goroutineleak profile:")
	}
}

func TestLiveDocsDebugRoutes(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-docs-debug")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	j := journal.NewMemory()
	config := world.New().App
	config.Name, config.LLMMD, config.DebugEndpoints = "Preview docs", true, true
	if _, err := j.Append(newEntry(t, "config", time.Now(), journal.KindWorldEdit, journal.OpSetAppConfig, journal.SetAppConfigPayload{Config: config})); err != nil {
		t.Fatal(err)
	}
	l, err := live.New(j, func() *framework.App { return framework.NewApp(framework.WithDB(d)) })
	if err != nil {
		t.Fatal(err)
	}
	bg := context.Background()
	member := handler.SetUser(bg, previewRoleUser{roles: []string{"member"}})
	admin := handler.SetUser(bg, previewRoleUser{roles: []string{"admin"}})
	assertDocsDebugRequest(t, l, bg, "/api/llm.md", http.StatusNotFound, "problem_no_route")
	assertDocsDebugRequest(t, l, bg, "/.debug/stats", http.StatusUnauthorized, "Unauthorized")
	applyEdit(t, l, "entity", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}},
	}})
	checkDocsDebugEnabled(t, l, bg, member, admin)
	if err := l.Reload(); err != nil {
		t.Fatal(err)
	}
	checkDocsDebugEnabled(t, l, bg, member, admin)
	config.LLMMD, config.DebugEndpoints = false, false
	applyEdit(t, l, "off", journal.OpSetAppConfig, journal.SetAppConfigPayload{Config: config})
	assertDocsDebugRequest(t, l, admin, "/api/posts/llm.md", http.StatusNotFound, "not_found")
	assertDocsDebugRequest(t, l, admin, "/api/llm.md", http.StatusNotFound, "problem_no_route")
	assertDocsDebugRequest(t, l, admin, "/.debug/stats", http.StatusNotFound, "problem_no_route")
	config.LLMMD, config.DebugEndpoints = true, true
	applyEdit(t, l, "on", journal.OpSetAppConfig, journal.SetAppConfigPayload{Config: config})
	checkDocsDebugEnabled(t, l, bg, member, admin)
}

func mapKeysSorted[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func TestLiveOpenAPIFollowsSnakeCaseWorld(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-oacase")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp(framework.WithDB(d)) })
	if err != nil {
		t.Fatal(err)
	}
	prev := l.Session().World.App
	next := prev
	next.JSONCase = "snake"
	applyEdit(t, l, "1", journal.OpSetAppConfig, journal.SetAppConfigPayload{Config: next, Prev: &prev})
	applyEdit(t, l, "2", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name:   "posts",
		Fields: []world.Field{{Name: "title", Type: "string", Required: true}, {Name: "author_name", Type: "string"}},
	}})

	req := httptest.NewRequest(http.MethodPost, "/api/posts", bytes.NewReader([]byte(`{"title":"t","author_name":"ann"}`)))
	req.Header.Set("Content-Type", "application/json")
	created := httptest.NewRecorder()
	l.ServeHTTP(created, req)
	if created.Code != http.StatusCreated && created.Code != http.StatusOK {
		t.Fatalf("POST /api/posts = %d %s", created.Code, created.Body)
	}
	var env struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &env); err != nil || env.Data["author_name"] != "ann" {
		t.Fatalf("snake POST = %v %s", err, created.Body)
	}

	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /openapi.json = %d", rec.Code)
	}
	var doc struct {
		Paths      map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]any `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc.Paths["/api/posts"]; !ok {
		t.Errorf("spec paths %v miss /api/posts", mapKeysSorted(doc.Paths))
	}
	var schemaKeys []string
	for name, s := range doc.Components.Schemas {
		if strings.EqualFold(name, "posts") || strings.EqualFold(name, "post") {
			schemaKeys = append(schemaKeys, mapKeysSorted(s.Properties)...)
		}
	}
	slices.Sort(schemaKeys)
	if rowKeys := mapKeysSorted(env.Data); !slices.Equal(rowKeys, schemaKeys) {
		t.Errorf("row keys %v != spec properties %v", rowKeys, schemaKeys)
	}
}

// --- Convergence tests (from converge_test.go) ---

func updateEntity(t *testing.T, tools *protocol.Tools, e *world.Entity) {
	t.Helper()
	approve(t, tools, "update-"+e.Name, "update_entity", e.Name)
	mustOK(t, "update_entity", tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{Entity: e, PlanID: "update-" + e.Name}))
}

func deleteEntity(t *testing.T, tools *protocol.Tools, name string) {
	t.Helper()
	approve(t, tools, "delete-"+name, "delete_entity", name)
	mustOK(t, "delete_entity", tools.DeleteEntity(t.Context(), protocol.DeleteEntityArgs{Name: name, PlanID: "delete-" + name}))
}

func createdOver(tools *protocol.Tools, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	tools.Live().ServeHTTP(w, r)
	return w
}

var (
	authorsEntity = world.Entity{Name: "authors", Fields: []world.Field{{Name: "name", Type: "string"}}}
	authorKey     = []world.Relation{{Name: "author", Type: "belongs_to", Entity: "authors", ForeignKey: "author_id"}}
	noteFields    = []world.Field{{Name: "title", Type: "string"}, {Name: "count", Type: "string"}, {Name: "author_id", Type: "uuid"}}
	tagsEntity    = world.Entity{Name: "tags", Fields: []world.Field{{Name: "name", Type: "string"}}}
	noteTags      = world.Relation{Name: "tags", Type: "many_to_many", Entity: "tags", Through: "note_tags", LocalKey: "note_id", ForeignKeyTarget: "tag_id"}
	statusField   = world.Field{Name: "status", Type: "string", Required: true}
)

func note(change func(*world.Entity)) *world.Entity {
	e := &world.Entity{Name: "notes", Fields: slices.Clone(noteFields), Relations: slices.Clone(authorKey)}
	change(e)
	return e
}

func joinAuthors(e *world.Entity) { e.Table, e.CRUD = "authors", new(bool) }
func uniqueTitle(e *world.Entity) { e.Fields[0].Unique, e.Fields[1].Required = true, true }

func withStatus(change func(*world.Entity)) *world.Entity {
	return note(func(e *world.Entity) {
		uniqueTitle(e)
		e.Fields = append(e.Fields, statusField)
		change(e)
	})
}

func checkEditedDatabase(t *testing.T, notes *world.Entity, edit func(*testing.T, *protocol.Tools)) {
	t.Helper()
	tools, d := oneConnLive(t)
	for _, e := range []*world.Entity{&authorsEntity, notes} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{
		Entity: "notes", Rows: []map[string]any{{"id": "n1", "title": "one", "count": "10"}},
	}}))
	start := databaseOf(t, d)

	edit(t, tools)
	edited := databaseOf(t, d)
	checkConnRestored(t, d)
	if err := tools.Live().Reload(); err != nil {
		t.Fatal(err)
	}
	if reloaded := databaseOf(t, d); edited != reloaded {
		t.Errorf("edit left\n%s\nreload derives\n%s", edited, reloaded)
	}
	if !strings.Contains(edited, "row") || !strings.Contains(edited, "one") {
		t.Errorf("seeded note gone:\n%s", edited)
	}
	mustOK(t, "undo", tools.Undo(t.Context(), protocol.UndoArgs{}))
	if undone := databaseOf(t, d); undone != start {
		t.Errorf("undo left\n%s\nstart was\n%s", undone, start)
	}
}

func TestEditLeavesTheReloadedDatabase(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start *world.Entity
		edit  func(*testing.T, *protocol.Tools)
	}{
		{"parent deleted", note(func(*world.Entity) {}), func(t *testing.T, tools *protocol.Tools) { deleteEntity(t, tools, "authors") }},
		{"relation removed", note(func(*world.Entity) {}), func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Relations = nil }))
		}},
		{"relation added", note(func(e *world.Entity) { e.Relations = nil }), func(t *testing.T, tools *protocol.Tools) { updateEntity(t, tools, note(func(*world.Entity) {})) }},
		{"table renamed", note(func(*world.Entity) {}), func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Table = "articles" }))
		}},
		{"parent table renamed", note(func(*world.Entity) {}), func(t *testing.T, tools *protocol.Tools) {
			writers := authorsEntity
			writers.Table = "writers"
			updateEntity(t, tools, &writers)
		}},
		{"relation removed from a schema-qualified table", note(func(e *world.Entity) { e.Table = "main.notes" }), func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Table, e.Relations = "main.notes", nil }))
		}},
		{"table joined to another entity's", note(func(e *world.Entity) { e.Relations = nil }), func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Relations = nil; joinAuthors(e) }))
		}},
		{"field retyped", note(func(*world.Entity) {}), func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Fields[1].Type = "int" }))
		}},
		{"field renamed by case", note(func(*world.Entity) {}), func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Fields[0].Name = "Title" }))
		}},
		{"default changed", note(func(e *world.Entity) { e.Fields[1].Default = "1" }), func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Fields[1].Default = "2" }))
		}},
		{"unique index removed", note(func(e *world.Entity) { e.Indices = []world.Index{{Columns: []string{"title", "count"}, Unique: true}} }), func(t *testing.T, tools *protocol.Tools) { updateEntity(t, tools, note(func(*world.Entity) {})) }},
		{"unique column and pivot table dropped", note(func(e *world.Entity) {
			e.Fields[1].Unique = true
			e.Relations = []world.Relation{{Name: "authors", Type: "many_to_many", Entity: "authors", Through: "note_authors", LocalKey: "note_id", ForeignKeyTarget: "author_id"}}
		}), func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, note(func(e *world.Entity) { e.Fields, e.Relations = slices.Delete(e.Fields, 1, 2), nil }))
		}},
		{"soft delete switched off", note(func(e *world.Entity) { e.SoftDelete = true }), func(t *testing.T, tools *protocol.Tools) { updateEntity(t, tools, note(func(*world.Entity) {})) }},
	} {
		t.Run(tc.name, func(t *testing.T) { checkEditedDatabase(t, tc.start, tc.edit) })
	}
}

func TestCreatesSurviveParentDelete(t *testing.T) {
	tools, _ := oneConnLive(t)
	for _, e := range []*world.Entity{&authorsEntity, note(func(*world.Entity) {})} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	deleteEntity(t, tools, "authors")
	if w := createdOver(tools, "/api/notes", `{"title":"after"}`); w.Code != http.StatusCreated {
		t.Fatalf("create = %d %s, want 201", w.Code, w.Body)
	}
}

func TestLateParentGetsItsForeignKey(t *testing.T) {
	tools, d := oneConnLive(t)
	for _, e := range []*world.Entity{note(func(*world.Entity) {}), &authorsEntity} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	if _, err := d.Exec(`INSERT INTO notes (id, title, author_id) VALUES ('n1', 'x', 'nobody')`); err == nil {
		t.Error("note naming no author was accepted")
	}
}

func TestRefusedEditAddsNothing(t *testing.T) {
	for name, change := range map[string]func(*world.Entity){
		"field retyped": func(e *world.Entity) { e.Fields[0].Unique, e.Fields[1].Type = true, "int" },
		"table renamed": func(e *world.Entity) { e.Fields[0].Unique, e.Table = true, "articles" },
		"table joined":  func(e *world.Entity) { e.Fields[0].Unique = true; joinAuthors(e) },
		"unique field replaced by a required one": func(e *world.Entity) { e.Fields[1] = statusField },
	} {
		t.Run(name, func(t *testing.T) {
			tools, d := oneConnLive(t)
			for _, e := range []*world.Entity{&authorsEntity, &tagsEntity, note(func(e *world.Entity) { e.Fields[1].Unique = true })} {
				mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
			}
			if _, err := d.Exec(`INSERT INTO notes (id, title) VALUES ('n1', 'same'), ('n2', 'same')`); err != nil {
				t.Fatal(err)
			}
			before := databaseOf(t, d)
			approve(t, tools, "p1", "update_entity", "notes")
			if r := tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{PlanID: "p1", Entity: note(func(e *world.Entity) {
				change(e)
				e.Relations = append(e.Relations, noteTags)
			})}); r.OK || r.Kind != "validation" {
				t.Fatalf("update_entity = %+v, want validation refusal", r)
			}
			if after := databaseOf(t, d); after != before {
				t.Errorf("refused edit changed DB:\n%s\nwas:\n%s", after, before)
			}
			checkConnRestored(t, d)
		})
	}
}

func TestPivotTableGoesWithItsRelation(t *testing.T) {
	tools, d := oneConnLive(t)
	tagged := note(func(e *world.Entity) { e.Relations = []world.Relation{noteTags} })
	for _, e := range []*world.Entity{&tagsEntity, tagged} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	if len(columnsOf(t, d, "note_tags")) == 0 {
		t.Fatal("missing pivot table")
	}
	updateEntity(t, tools, note(func(e *world.Entity) { e.Relations = nil }))
	if cols := columnsOf(t, d, "note_tags"); len(cols) != 0 {
		t.Errorf("pivot table remained: %v", cols)
	}
	checkConnRestored(t, d)
}

func TestRenamedTableKeepsCRUDRows(t *testing.T) {
	tools, d := oneConnLive(t)
	libraryWorld(t, tools)
	if _, err := d.Exec(`INSERT INTO authors (id, name, handle) VALUES ('crud1', 'bo', '@bo')`); err != nil {
		t.Fatal(err)
	}
	updateEntity(t, tools, &world.Entity{Name: "authors", Table: "writers", Fields: []world.Field{{Name: "name", Type: "string"}, {Name: "handle", Type: "string", Required: true, Unique: true}}})
	if n := count(t, d, `SELECT count(*) FROM writers w WHERE id = 'crud1' OR EXISTS (SELECT 1 FROM books WHERE author_id = w.id)`); n != 2 {
		t.Errorf("writers has %d/2 rows", n)
	}
	checkConnRestored(t, d)
}

type lockCase struct {
	name  string
	edit  func(*testing.T, *protocol.Tools)
	table string
	took  string
}

func (tc lockCase) check(t *testing.T) {
	tools, d := oneConnLive(t)
	for _, e := range []*world.Entity{&authorsEntity, note(uniqueTitle)} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	if w := createdOver(tools, "/api/notes", `{"title":"one","count":"10"}`); w.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", w.Code, w.Body)
	}
	mustOK(t, "add_field", tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "notes", Field: statusField}))
	tc.edit(t, tools)
	if n := count(t, d, tc.took); n != 1 {
		t.Errorf("edit not in DB:\n%s", databaseOf(t, d))
	}
	if n := count(t, d, `SELECT count(*) FROM `+tc.table+` WHERE title = 'one' AND status IS NULL`); n != 1 {
		t.Error("pre-edit row gone")
	}
	if n := count(t, d, `SELECT group_concat("notnull", '') FROM (SELECT "notnull" FROM pragma_table_info(?) WHERE name IN ('count', 'status') ORDER BY name)`, tc.table); n != 10 {
		t.Errorf("NOT NULL = %02d, want 10", n)
	}
	checkConnRestored(t, d)
}

func TestRowsWithoutARequiredValueLockNoEdit(t *testing.T) {
	for _, tc := range []lockCase{
		{"delete_entity of the parent", func(t *testing.T, tools *protocol.Tools) { deleteEntity(t, tools, "authors") }, "notes", `SELECT count(*) = 0 FROM pragma_foreign_key_list('notes')`},
		{"relation removed", func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, withStatus(func(e *world.Entity) { e.Relations = nil }))
		}, "notes", `SELECT count(*) = 0 FROM pragma_foreign_key_list('notes')`},
		{"field retyped", func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, withStatus(func(e *world.Entity) { e.Fields[1].Type = "int" }))
		}, "notes", `SELECT count(*) FROM notes WHERE count > 9`},
		{"table renamed", func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, withStatus(func(e *world.Entity) { e.Table = "articles" }))
		}, "articles", `SELECT count(*) = 0 FROM sqlite_master WHERE name = 'notes'`},
		{"unique removed", func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, withStatus(func(e *world.Entity) { e.Fields[0].Unique = false }))
		}, "notes", `SELECT count(*) = 1 FROM pragma_index_list('notes') WHERE "unique"`},
		{"relation removed and a second required field added", func(t *testing.T, tools *protocol.Tools) {
			updateEntity(t, tools, withStatus(func(e *world.Entity) {
				e.Relations = nil
				e.Fields = append(e.Fields, world.Field{Name: "kind", Type: "string", Required: true})
			}))
		}, "notes", `SELECT count(*) FROM pragma_table_info('notes') WHERE name = 'kind' AND "notnull" = 0`},
	} {
		t.Run(tc.name, tc.check)
	}
}

func TestRefusedRenameRestoresEveryTable(t *testing.T) {
	tools, d := oneConnLive(t)
	articles := note(func(e *world.Entity) { e.Name = "articles" })
	for _, e := range []*world.Entity{&authorsEntity, articles} {
		mustOK(t, "add_entity "+e.Name, tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: e}))
	}
	if _, err := d.Exec(`INSERT INTO authors (id, name) VALUES ('a1', 'ada'), ('a2', 'ada')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO articles (id, title, author_id) VALUES ('n1', 'one', 'a1')`); err != nil {
		t.Fatal(err)
	}
	before := databaseOf(t, d)
	approve(t, tools, "p1", "update_entity", "authors")
	writers := &world.Entity{Name: "authors", Table: "writers", Fields: []world.Field{{Name: "name", Type: "string", Unique: true}}}
	if r := tools.UpdateEntity(t.Context(), protocol.UpdateEntityArgs{Entity: writers, PlanID: "p1"}); r.OK || r.Kind != "validation" || !strings.Contains(r.Error, "writers.name") || strings.Contains(r.Error+r.Hint, "ada") {
		t.Errorf("refusal = %+v", r)
	}
	if after := databaseOf(t, d); after != before {
		t.Errorf("refused rename changed DB:\n%s\nwas:\n%s", after, before)
	}
	checkConnRestored(t, d)
}

func TestFieldRepeatedInAnotherCaseIsRefused(t *testing.T) {
	tools, _ := oneConnLive(t)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{Entity: &authorsEntity}))
	if r := tools.AddField(t.Context(), protocol.AddFieldArgs{Entity: "authors", Field: world.Field{Name: "Name", Type: "string"}}); r.OK {
		t.Error("add_field accepted Name beside name")
	}
	if _, err := journal.Replay(tools.Live().Journal()); err != nil {
		t.Fatal(err)
	}
	if err := tools.Live().Reload(); err != nil {
		t.Errorf("Reload failed: %v", err)
	}
}
