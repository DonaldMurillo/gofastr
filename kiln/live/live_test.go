package live_test

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/retired"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// --- helpers ----------------------------------------------------------

func newTestLive(t *testing.T, j journal.Journal, opts ...framework.AppOption) (*live.Live, *sql.DB) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	factory := func() *framework.App {
		return framework.NewApp(append([]framework.AppOption{framework.WithDB(db)}, opts...)...)
	}
	l, err := live.New(j, factory)
	if err != nil {
		t.Fatalf("live.New: %v", err)
	}
	return l, db
}

func newEntry(t *testing.T, id string, ts time.Time, kind journal.Kind, op journal.Op, payload any) journal.Entry {
	t.Helper()
	e, err := journal.NewEntry(id, ts, kind, op, payload)
	if err != nil {
		t.Fatalf("NewEntry: %v", err)
	}
	return e
}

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

func TestHTMLAcceptFieldLineParity(t *testing.T) {
	const login = "/login"
	const fallback = "<p>fallback</p>"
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
	type response struct {
		status   int
		location string
		fallback bool
	}
	for _, site := range []struct {
		name        string
		handler     http.Handler
		html, other response
	}{
		{"auth", requireSession, response{status: http.StatusSeeOther, location: login}, response{status: http.StatusUnauthorized}},
		{"kiln", l, response{status: http.StatusOK, fallback: true}, response{status: http.StatusNotFound}},
	} {
		for _, tc := range cases {
			t.Run(site.name+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/missing", nil)
				for _, line := range tc.lines {
					req.Header.Add("Accept", line)
				}
				rec := httptest.NewRecorder()
				site.handler.ServeHTTP(rec, req)
				want := site.other
				if tc.accept {
					want = site.html
				}
				got := response{rec.Code, rec.Header().Get("Location"), rec.Body.String() == fallback}
				t.Logf("status=%d Location=%q fallback=%t", got.status, got.location, got.fallback)
				if got != want {
					t.Errorf("want status=%d Location=%q fallback=%t", want.status, want.location, want.fallback)
				}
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
					t.Errorf("before handler return: flushed = %v, body = %q", rec.Flushed, rec.Body.String())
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
				t.Errorf("stream: status = %d, headers = %v, body = %q", res.StatusCode, res.Header, rec.Body.String())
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
			t.Errorf("Flush after 404: %v, want %v", err, http.ErrNotSupported)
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
		t.Errorf("fallback: status = %d, body = %q, flushed = %v", res.StatusCode, rec.Body.String(), rec.Flushed)
	}
	for name, want := range map[string]string{
		"Content-Type":  "text/html; charset=utf-8",
		"Cache-Control": "no-store",
		"X-Kiln-Server": "kiln",
		"X-App-Only":    "",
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
	if len(rec.hints) != 1 || rec.hints[0] != http.StatusEarlyHints {
		t.Errorf("interim statuses = %v, want [%d]", rec.hints, http.StatusEarlyHints)
	}
	res := rec.Result()
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || rec.Body.String() != fallback ||
		res.Header.Get("Content-Type") != "text/html; charset=utf-8" ||
		res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("X-App-Only") != "" {
		t.Errorf("fallback after 103: status = %d, headers = %v, body = %q", res.StatusCode, res.Header, rec.Body.String())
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
		{"flush-first", http.StatusOK},
		{"write-first", http.StatusOK},
		{"copy-first", http.StatusOK},
		{"explicit-status", http.StatusAccepted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &fallbackResponseRecorder{ResponseRecorder: httptest.NewRecorder()}
			path := "/stream/" + tc.name
			l.App().Router().Get(path, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				rc := http.NewResponseController(w)
				if err := rc.SetWriteDeadline(deadline); err != nil {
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
				t.Errorf("deadline = %v, hints = %v, status = %d, body = %q", rec.deadline, rec.hints, rec.Code, rec.Body.String())
			}
			if tc.name == "flush-first" && !rec.Flushed {
				t.Error("direct http.Flusher did not flush")
			}
		})
	}
}

func startFallbackResponse(t *testing.T, mode string, w http.ResponseWriter, rec *fallbackResponseRecorder) {
	t.Helper()
	switch mode {
	case "flush-first":
		f, ok := w.(http.Flusher)
		if !ok {
			t.Error("writer does not implement http.Flusher")
			return
		}
		f.Flush()
	case "write-first":
		_, _ = io.WriteString(w, "begin")
		if rec.Body.String() != "begin" {
			t.Errorf("before handler return: body = %q", rec.Body.String())
		}
	case "copy-first":
		_, _ = io.Copy(w, struct{ io.Reader }{strings.NewReader("begin")})
		if !rec.copied || rec.Body.String() != "begin" {
			t.Errorf("before handler return: ReadFrom = %v, body = %q", rec.copied, rec.Body.String())
		}
	case "explicit-status":
		w.WriteHeader(http.StatusAccepted)
		if rec.Code != http.StatusAccepted {
			t.Errorf("before handler return: status = %d", rec.Code)
		}
	}
}

// --- Mutator tests ----------------------------------------------------

func TestNewLiveReplaysJournal(t *testing.T) {
	j := journal.NewMemory()
	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	if _, err := j.Append(newEntry(t, "1", time.Now(), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: posts})); err != nil {
		t.Fatal(err)
	}

	l, _ := newTestLive(t, j)
	if _, ok := l.Session().World.Entities["posts"]; !ok {
		t.Fatal("expected posts entity from replay")
	}
}

func TestApplyAddEntityPersistsAndRebuilds(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())

	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	entry := newEntry(t, "1", time.Now(), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: posts})

	if err := l.Apply(entry); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// Session reflects the change.
	if _, ok := l.Session().World.Entities["posts"]; !ok {
		t.Error("session missing posts after Apply")
	}
	// Journal has the entry.
	if n, _ := l.Journal().Len(); n != 1 {
		t.Errorf("journal len = %d, want 1", n)
	}
	// New app handles the route.
	req := httptest.NewRequest(http.MethodGet, "/api/posts", nil)
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	if rec.Code == http.StatusNotFound {
		t.Errorf("/api/posts should be registered after Apply, got 404")
	}
}

func TestApplyInvalidEntryDoesNotPersist(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())

	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	first := newEntry(t, "1", time.Now(), journal.KindWorldEdit, journal.OpAddEntity, journal.AddEntityPayload{Entity: posts})
	if err := l.Apply(first); err != nil {
		t.Fatalf("Apply 1: %v", err)
	}

	// Duplicate add, should fail.
	dup := newEntry(t, "2", time.Now(), journal.KindWorldEdit, journal.OpAddEntity, journal.AddEntityPayload{Entity: posts})
	if err := l.Apply(dup); err == nil {
		t.Fatal("duplicate add_entity should error")
	}

	if n, _ := l.Journal().Len(); n != 1 {
		t.Errorf("journal len = %d after rejected entry, want 1", n)
	}
}

func TestReloadRecoversFromJournal(t *testing.T) {
	j := journal.NewMemory()
	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	if _, err := j.Append(newEntry(t, "1", time.Now(), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: posts})); err != nil {
		t.Fatal(err)
	}
	l, _ := newTestLive(t, j)
	// Append directly to the journal (simulating an external write or restart).
	pages := &world.Page{Path: "/x", Type: "page", Tree: world.Node{Kind: "div"}}
	if _, err := j.Append(newEntry(t, "2", time.Now(), journal.KindWorldEdit, journal.OpAddPage,
		journal.AddPagePayload{Page: pages})); err != nil {
		t.Fatal(err)
	}
	if err := l.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if _, ok := l.Session().World.Pages["/x"]; !ok {
		t.Error("Reload should pick up out-of-band journal entries")
	}
}

// --- SSE / Broadcaster tests ------------------------------------------

func TestApplyBroadcastsEvent(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())

	ch, unsub := l.Subscribe()
	defer unsub()

	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "body", Type: "string"}}}
	entry := newEntry(t, "e1", time.Now(), journal.KindWorldEdit, journal.OpAddEntity, journal.AddEntityPayload{Entity: posts})

	if err := l.Apply(entry); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	select {
	case ev := <-ch:
		if ev.EntryID != "e1" {
			t.Errorf("event EntryID = %q, want e1", ev.EntryID)
		}
		if ev.Kind != string(journal.KindWorldEdit) {
			t.Errorf("event Kind = %q, want world_edit", ev.Kind)
		}
		if ev.Summary != "name=posts fields=2" {
			t.Errorf("event Summary = %q, want %q", ev.Summary, "name=posts fields=2")
		}
	case <-time.After(time.Second):
		t.Fatal("no SSE event after Apply")
	}
}

func TestSSEHandlerStreamsEvents(t *testing.T) {
	l, _ := newTestLive(t, journal.NewMemory())

	srv := httptest.NewServer(http.HandlerFunc(l.ServeSSE))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Per-test client whose transport closes idle conns at cleanup. The
	// process-wide http.DefaultClient pools per-Transport, so connections
	// from finished tests stay open until the keep-alive timer fires,
	// under parallel package execution that burns the macOS 49152-65535
	// ephemeral range faster than TIME_WAIT clears (15s), and outbound
	// dials surface as "can't assign requested address".
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr}

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/.kiln/events", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("Content-Type = %q", resp.Header.Get("Content-Type"))
	}

	// Apply an edit; the streamed body should contain it.
	var wg sync.WaitGroup
	wg.Add(1)
	got := make(chan string, 1)
	go func() {
		defer wg.Done()
		buf := bufio.NewReader(resp.Body)
		// Read up to 2KB or 2s, whichever comes first.
		out := make([]byte, 0, 2048)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && len(out) < 2048 {
			b, err := buf.ReadByte()
			if err == io.EOF {
				break
			}
			if err != nil {
				continue
			}
			out = append(out, b)
			if strings.Contains(string(out), "\"entry_id\":\"e1\"") {
				break
			}
		}
		got <- string(out)
	}()

	// Brief wait so the subscriber is registered before we Apply.
	time.Sleep(50 * time.Millisecond)
	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	if err := l.Apply(newEntry(t, "e1", time.Now(), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: posts})); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	select {
	case body := <-got:
		if !strings.Contains(body, "e1") {
			t.Errorf("SSE body did not contain e1: %q", body)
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

	posts := &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	if err := l.Apply(newEntry(t, "e1", time.Now(), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: posts})); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	for name, ch := range map[string]<-chan live.Event{"a": a, "b": b} {
		select {
		case ev := <-ch:
			if ev.EntryID != "e1" {
				t.Errorf("subscriber %s got %v, want e1", name, ev)
			}
		case <-time.After(time.Second):
			t.Fatalf("subscriber %s timed out", name)
		}
	}
}
