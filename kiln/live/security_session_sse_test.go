package live_test

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// --- Poison entry & boot-safety tests ---

func applyNoPanic(t *testing.T, l *live.Live, e journal.Entry, label string) error {
	t.Helper()
	var err error
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("SECURITY: %s panicked: %v", label, r)
		}
	}()
	err = l.Apply(e)
	return err
}

func assertApplyPoisonDoesNotWedge(t *testing.T, poison journal.Entry, countRemaining func(*world.World) int, label string) {
	t.Helper()
	l, _ := newTestLive(t, journal.NewMemory())
	applyEdit(t, l, "1", journal.OpAddEntity, journal.AddEntityPayload{Entity: &world.Entity{
		Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}},
	}})
	_ = applyNoPanic(t, l, poison, "Apply "+label)
	if got := countRemaining(l.Session().World); got != 0 {
		t.Errorf("poison %s survived in world: %d", label, got)
	}
	if n, _ := l.Journal().Len(); n != 1 {
		t.Errorf("journal len = %d, want 1", n)
	}
	follow := newEntry(t, "3", time.Now().Add(2*time.Second), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: &world.Entity{Name: "comments", Fields: []world.Field{{Name: "body", Type: "string"}}}})
	if err := applyNoPanic(t, l, follow, "follow-up after "+label); err != nil {
		t.Fatalf("follow-up Apply: %v", err)
	}
	if _, ok := l.Session().World.Entities["comments"]; !ok {
		t.Error("comments entity missing after follow-up")
	}
}

func assertNewSurvivesPoisonJournal(t *testing.T, label string, entries ...journal.Entry) {
	t.Helper()
	j := journal.NewMemory()
	for _, e := range entries {
		if _, err := j.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	d := sqltest.OpenMemory(t)
	var l *live.Live
	var nErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("SECURITY: live.New panicked on %s: %v", label, r)
			}
		}()
		l, nErr = live.New(j, func() *framework.App { return framework.NewApp(framework.WithDB(d)) })
	}()
	if nErr != nil {
		return
	}
	follow := newEntry(t, "follow", time.Now().Add(3*time.Second), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: &world.Entity{Name: "comments", Fields: []world.Field{{Name: "body", Type: "string"}}}})
	if err := applyNoPanic(t, l, follow, "Apply after booting "+label); err != nil {
		t.Fatalf("Apply after boot: %v", err)
	}
}

func TestApplyPoisonRouteDoesNotWedge(t *testing.T) {
	poison := newEntry(t, "2", time.Now().Add(time.Second), journal.KindWorldEdit, journal.OpAddRoute,
		journal.AddRoutePayload{Route: &world.Route{Method: "GET", Path: "posts"}})
	assertApplyPoisonDoesNotWedge(t, poison, func(w *world.World) int { return len(w.Routes) }, "add_route")
}

func TestNewSurvivesPoisonRouteJournal(t *testing.T) {
	poison := newEntry(t, "1", time.Now(), journal.KindWorldEdit, journal.OpAddRoute,
		journal.AddRoutePayload{Route: &world.Route{Method: "GET", Path: "posts"}})
	assertNewSurvivesPoisonJournal(t, "poison route", poison)
}

func TestApplyPoisonPageDoesNotWedge(t *testing.T) {
	poison := newEntry(t, "2", time.Now().Add(time.Second), journal.KindWorldEdit, journal.OpAddPage,
		journal.AddPagePayload{Page: &world.Page{Path: "/users/{id}", Tree: world.Node{Kind: "div"}}})
	assertApplyPoisonDoesNotWedge(t, poison, func(w *world.World) int { return len(w.Pages) }, "add_page")
}

func TestNewSurvivesPoisonPageJournal(t *testing.T) {
	poison := newEntry(t, "1", time.Now(), journal.KindWorldEdit, journal.OpAddPage,
		journal.AddPagePayload{Page: &world.Page{Path: "/users/{id}", Tree: world.Node{Kind: "div"}}})
	assertNewSurvivesPoisonJournal(t, "poison page", poison)
}

func TestNewSurvivesCollisionJournal(t *testing.T) {
	ent := newEntry(t, "1", time.Now(), journal.KindWorldEdit, journal.OpAddEntity,
		journal.AddEntityPayload{Entity: &world.Entity{Name: "posts", Table: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}})
	page := newEntry(t, "2", time.Now().Add(time.Second), journal.KindWorldEdit, journal.OpAddPage,
		journal.AddPagePayload{Page: &world.Page{Path: "/api/posts", Tree: world.Node{Kind: "div"}}})
	assertNewSurvivesPoisonJournal(t, "entity/page collision", ent, page)
}

func TestFallbackHTMLCarriesNoSniff(t *testing.T) {
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp() })
	if err != nil {
		t.Fatal(err)
	}
	l.SetFallbackHTML("<!DOCTYPE html><html><body>host page</body></html>")
	req := httptest.NewRequest(http.MethodGet, "/nothing-here", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, req)
	res := rec.Result()
	if res.StatusCode != http.StatusOK || !strings.Contains(rec.Body.String(), "host page") ||
		res.Header.Get("Content-Type") != "text/html; charset=utf-8" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("fallback headers/body = %d %v %q", res.StatusCode, res.Header, rec.Body.String())
	}
}

// --- Ephemeral DB lifecycle & session isolation ---

type dbHandle struct {
	path    string
	factory func() *framework.App
}

func newDBHandle(t *testing.T) *dbHandle {
	t.Helper()
	d, cleanup, err := db.EphemeralSQLite("kiln-sess")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	return &dbHandle{
		path:    db.PathFor(d),
		factory: func() *framework.App { return framework.NewApp(framework.WithDB(d)) },
	}
}

func bootSeededPosts(t *testing.T, j journal.Journal, d *dbHandle, marker string) (*live.Live, *protocol.Tools) {
	t.Helper()
	l, err := live.New(j, d.factory)
	if err != nil {
		t.Fatalf("live.New: %v", err)
	}
	tools := protocol.New(l)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	}))
	mustOK(t, "add_seed", tools.AddSeed(t.Context(), protocol.AddSeedArgs{
		Seed: &world.Seed{Entity: "posts", Rows: []map[string]any{{"title": marker}}},
	}))
	return l, tools
}

func postMarkerVisible(t *testing.T, l *live.Live, marker string) bool {
	t.Helper()
	rec := httptest.NewRecorder()
	l.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/posts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/posts = %d %s", rec.Code, rec.Body.String())
	}
	return strings.Contains(rec.Body.String(), marker)
}

func assertNoGhostSeedInJournal(t *testing.T, l *live.Live) {
	t.Helper()
	l.ReadSession(func(sess *journal.Session) {
		for _, s := range sess.World.Seeds {
			if s != nil && s.Entity == "ghost" {
				t.Error("SECURITY: refused ghost seed in world")
			}
		}
	})
	entries, err := l.Journal().Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Kind == journal.KindWorldEdit && e.Op == journal.OpAddSeed {
			var p journal.AddSeedPayload
			if e.Decode(&p) == nil && p.Seed != nil && p.Seed.Entity == "ghost" {
				t.Error("SECURITY: refused ghost seed persisted in journal")
			}
		}
	}
}

func checkResetLeavesNoStale(t *testing.T, marker string, step func(*testing.T, *protocol.Tools)) {
	t.Helper()
	l, tools := bootSeededPosts(t, journal.NewMemory(), newDBHandle(t), marker)
	if !postMarkerVisible(t, l, marker) {
		t.Fatal("marker not visible before mutation")
	}
	step(t, tools)
	if postMarkerVisible(t, l, marker) {
		t.Error("SECURITY: stale rows remained or resurrected")
	}
}

func TestResetLeavesNoStaleRowsInDB(t *testing.T) {
	const marker = "stale-row-from-old-world"
	reAddPosts := func(t *testing.T, tools *protocol.Tools) {
		mustOK(t, "re-add posts", tools.AddEntity(t.Context(), protocol.AddEntityArgs{
			Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
		}))
	}
	t.Run("reset_session then re-add serves empty table", func(t *testing.T) {
		checkResetLeavesNoStale(t, marker, func(t *testing.T, tools *protocol.Tools) {
			mustOK(t, "reset_session", tools.ResetSession(t.Context(), protocol.ResetSessionArgs{}))
			reAddPosts(t, tools)
		})
	})
	t.Run("undo of add_seed leaves no rows", func(t *testing.T) {
		checkResetLeavesNoStale(t, marker, func(t *testing.T, tools *protocol.Tools) {
			mustOK(t, "undo", tools.Undo(t.Context(), protocol.UndoArgs{}))
		})
	})
	t.Run("approved delete_entity then re-add serves empty table", func(t *testing.T) {
		checkResetLeavesNoStale(t, marker, func(t *testing.T, tools *protocol.Tools) {
			deleteEntity(t, tools, "posts")
			reAddPosts(t, tools)
		})
	})
	t.Run("reboot from journal rebuilds seeded rows", func(t *testing.T) {
		j, err := journal.OpenJSONL(filepath.Join(t.TempDir(), "session.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer j.Close()
		bootSeededPosts(t, j, newDBHandle(t), marker)
		l2, err := live.New(j, newDBHandle(t).factory)
		if err != nil {
			t.Fatalf("reboot live.New: %v", err)
		}
		if !postMarkerVisible(t, l2, marker) {
			t.Error("SECURITY: reboot failed to re-derive seeded rows")
		}
	})
}

func TestFailedSeedSideEffectRollsBack(t *testing.T) {
	l, err := live.New(journal.NewMemory(), newDBHandle(t).factory)
	if err != nil {
		t.Fatal(err)
	}
	tools := protocol.New(l)
	mustOK(t, "add_entity", tools.AddEntity(t.Context(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	}))
	res := tools.AddSeed(t.Context(), protocol.AddSeedArgs{Seed: &world.Seed{Entity: "ghost", Rows: []map[string]any{{"title": "x"}}}})
	if res.OK || res.Kind != "validation" {
		t.Fatalf("missing-entity seed = %+v, want validation refusal", res)
	}
	assertNoGhostSeedInJournal(t, l)
	mustOK(t, "chat", tools.Chat(t.Context(), protocol.ChatArgs{Role: "user", Text: "still alive"}))
}

func TestConcurrentWorldsShareNothing(t *testing.T) {
	a, b := newDBHandle(t), newDBHandle(t)
	if a.path == b.path {
		t.Fatalf("shared ephemeral DB path: %s", a.path)
	}
	bootSeededPosts(t, journal.NewMemory(), a, "world-a-row")
	lb, err := live.New(journal.NewMemory(), b.factory)
	if err != nil {
		t.Fatal(err)
	}
	mustOK(t, "add_entity B", protocol.New(lb).AddEntity(t.Context(), protocol.AddEntityArgs{
		Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}},
	}))
	if postMarkerVisible(t, lb, "world-a-row") {
		t.Error("SECURITY: world A rows visible in world B")
	}
}

func TestEphemeralCleanupRemovesWorld(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-cleanup")
	if err != nil {
		t.Fatal(err)
	}
	path := db.PathFor(d)
	if path == "" {
		t.Fatal("PathFor empty")
	}
	if _, err := d.Exec(`CREATE TABLE residue (secret TEXT); INSERT INTO residue VALUES ('world-data')`); err != nil {
		t.Fatal(err)
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("SECURITY: ephemeral DB %s survived cleanup (%v)", path, err)
	}
	cleanup()
}

// --- SSE event-kind header scrubbing ---

func readBufUntil(buf *bufio.Reader, body *[]byte, marker string, deadline time.Time) bool {
	for time.Now().Before(deadline) {
		b, err := buf.ReadByte()
		if err == io.EOF {
			return false
		}
		if err != nil {
			continue
		}
		*body = append(*body, b)
		if strings.Contains(string(*body), marker) {
			return true
		}
	}
	return false
}

func checkSSEScrubCase(t *testing.T, kind, summary, wantEvent string) {
	t.Helper()
	l, _ := newTestLive(t, journal.NewMemory())
	resp, cancel := openSSEStream(t, l)
	buf := bufio.NewReader(resp.Body)
	var body []byte
	deadline := time.Now().Add(3 * time.Second)
	if !readBufUntil(buf, &body, "event: ready", deadline) {
		t.Fatalf("stream never opened: %q", body)
	}
	l.Notify(kind, summary)
	if !readBufUntil(buf, &body, `"summary":"`+summary+`"`, deadline) {
		t.Fatalf("event never streamed: %q", body)
	}
	cancel()
	lines := strings.Split(strings.ReplaceAll(string(body), "\r", "\n"), "\n")
	for _, ln := range lines {
		if strings.HasPrefix(ln, "data: injected") || strings.HasPrefix(ln, "event: injected") {
			t.Errorf("injected SSE line %q in %q", ln, body)
		}
	}
	if wantEvent != "" && !slices.Contains(lines, wantEvent) {
		t.Errorf("missing clean event line %q in %q", wantEvent, body)
	}
}

func TestServeSSEScrubEventKind(t *testing.T) {
	for _, tc := range []struct{ name, kind, summary, wantEvent string }{
		{"clean kind streams intact", "world_edit", "clean-marker", "event: world_edit"},
		{"LF in kind cannot inject fields", "world_edit\ndata: injected", "lf-marker", ""},
		{"CR in kind cannot inject fields", "world_edit\rdata: injected", "cr-marker", ""},
		{"CRLF in kind cannot inject fields", "world_edit\r\ndata: injected", "crlf-marker", ""},
	} {
		t.Run(tc.name, func(t *testing.T) { checkSSEScrubCase(t, tc.kind, tc.summary, tc.wantEvent) })
	}
}
