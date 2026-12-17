package framework

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	gdb "github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
	"github.com/DonaldMurillo/gofastr/framework/internal/ownertest"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type liveUser struct{ id string }

func (u *liveUser) GetID() string    { return u.id }
func (u *liveUser) GetEmail() string { return u.id + "@example.test" }

func liveAs(uid string) context.Context {
	return handler.SetUser(context.Background(), &liveUser{uid})
}

// liveConn stands in for an open stream.
type liveConn struct {
	id, uid string
	mu      sync.Mutex
	stale   map[int]bool
}

func (c *liveConn) ID() string     { return c.id }
func (c *liveConn) UserID() string { return c.uid }
func (c *liveConn) Stale(subs ...int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range subs {
		c.stale[s] = true
	}
}
func (c *liveConn) Resync() {}

func (c *liveConn) take() []int {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []int
	for s := range c.stale {
		out = append(out, s)
	}
	clear(c.stale)
	sort.Ints(out)
	return out
}

var liveSeq atomic.Int64

// liveFixture is an App with an owner-scoped notes entity, a board region
// per group, the title field and two mutations.
type liveFixture struct {
	t        *testing.T
	app      *App
	ent      string
	ch       *crud.CrudHandler
	board    *live.Region
	title    *live.Field
	set      *live.Mutation
	conflict *live.Mutation
	gen      atomic.Uint64
}

func newLiveFixture(t *testing.T, db *sql.DB) *liveFixture {
	t.Helper()
	ownertest.Install[*liveUser](t)
	ent := fmt.Sprintf("livenotes%d", liveSeq.Add(1))
	a := NewApp(WithDB(db), WithSecret(strings.Repeat("k", 32)), WithConfig(AppConfig{Name: ent}))
	a.Entity(ent, entity.EntityConfig{
		Table: ent,
		Scope: &entity.ScopeConfig{OwnerField: "owner_id"},
		Fields: []schema.Field{
			{Name: "title", Type: schema.String},
			{Name: "grp", Type: schema.String},
			{Name: "owner_id", Type: schema.String},
			{Name: "version", Type: schema.Int},
		},
	})
	if err := AutoMigrate(db, a.Registry); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	a.Mount(uihost.New(app.NewApp(ent)))
	ch, err := a.CrudHandler(ent)
	if err != nil {
		t.Fatal(err)
	}
	f := &liveFixture{t: t, app: a, ent: ent, ch: ch}
	f.title = a.Live().Field(ent, "title", func(_ context.Context, row map[string]any) render.HTML {
		return render.HTML(html.EscapeString(fmt.Sprint(row["title"])))
	})
	f.board = a.Live().Region(ent+"board", func(ctx context.Context, p live.Params) (render.HTML, error) {
		rows, err := ch.ListAll(crud.WithReadHooks(ctx), crud.ListOptions{})
		if err != nil {
			return "", err
		}
		var b strings.Builder
		for _, r := range rows {
			if r["grp"] == p["grp"] {
				b.WriteString(string(f.title.Render(ctx, r)))
			}
		}
		return render.HTML(b.String()), nil
	}, live.On(ent, "grp"))
	f.set = f.title.Mutation(ent+"set", func(ctx context.Context, c live.Change) error {
		row, err := ch.GetOne(ctx, c.ID, nil)
		if err != nil {
			return err
		}
		if c.Version != "" && a.Live().Version(ent, row) != c.Version {
			return live.ErrConflict
		}
		_, err = ch.UpdateOne(ctx, c.ID, map[string]any{c.Field: c.Value})
		return err
	})
	f.conflict = f.title.Mutation(ent+"conflict", func(context.Context, live.Change) error { return live.ErrConflict })
	return f
}

func (f *liveFixture) create(uid, grp, title string) string {
	f.t.Helper()
	row, err := f.ch.CreateOne(liveAs(uid), map[string]any{"grp": grp, "title": title})
	if err != nil {
		f.t.Fatal(err)
	}
	return fmt.Sprint(row["id"])
}

func (f *liveFixture) open(id, uid string) *liveConn {
	c := &liveConn{id: id, uid: uid, stale: map[int]bool{}}
	f.app.live.hub.Open(c)
	return c
}

var liveDescRe = regexp.MustCompile(`data-cui-live="([^"]+)" data-cui-live-tag="([^"]+)"`)

// desc renders the board for grp as uid, as the first page load does, and
// returns its descriptor and tag.
func (f *liveFixture) desc(uid, grp string) (string, string) {
	f.t.Helper()
	out := f.board.Render(liveAs(uid), live.Params{"grp": grp})
	m := liveDescRe.FindStringSubmatch(string(out))
	if m == nil {
		f.t.Fatalf("region markup carries no descriptor: %s", out)
	}
	return m[1], m[2]
}

func (f *liveFixture) send(uid string, req *http.Request) *httptest.ResponseRecorder {
	req = req.WithContext(handler.SetUser(req.Context(), &liveUser{uid}))
	rec := httptest.NewRecorder()
	f.app.router.ServeHTTP(rec, req)
	return rec
}

func (f *liveFixture) postJSON(uid, path string, body any, header map[string]string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	return f.send(uid, req)
}

type liveSyncOut struct {
	Subs map[string]struct {
		Tag  string `json:"tag"`
		HTML string `json:"html"`
	} `json:"subs"`
	Gone []int `json:"gone"`
	Recs map[string]map[string]struct {
		V string            `json:"v"`
		F map[string]string `json:"f"`
	} `json:"recs"`
	Lost map[string][]string `json:"lost"`
}

func (f *liveFixture) sync(uid string, body map[string]any) (liveSyncOut, string) {
	f.t.Helper()
	// The page numbers its syncs; so does the fixture.
	body["g"] = f.gen.Add(1)
	rec := f.postJSON(uid, livehub.SyncPath, body, nil)
	if rec.Code != http.StatusOK {
		f.t.Fatalf("sync: %d %s", rec.Code, rec.Body)
	}
	var out liveSyncOut
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		f.t.Fatal(err)
	}
	return out, rec.Body.String()
}

func (f *liveFixture) version(uid, id string) string {
	f.t.Helper()
	row, err := f.ch.GetOne(liveAs(uid), id, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.app.Live().Version(f.ent, row)
}

// pastVersion waits until the clock is past the updated_at version v, so
// the next write gets a newer version: two writes in one microsecond tie.
func pastVersion(v string) {
	us, err := strconv.ParseInt(strings.TrimPrefix(v, "v"), 10, 64)
	if err != nil || !strings.HasPrefix(v, "v") {
		return
	}
	for time.Now().UnixMicro() <= us {
		time.Sleep(50 * time.Microsecond)
	}
}

func TestLiveSyncRendersWhatChanged(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		f := newLiveFixture(t, db)
		n1 := f.create("u1", "a", "one")
		c := f.open("c1", "u1")
		d, tag := f.desc("u1", "a")
		req := map[string]any{
			"c":      "c1",
			"subs":   []map[string]any{{"i": 1, "d": d, "tag": tag}},
			"recs":   map[string]map[string]string{f.ent: {n1: "old"}},
			"fields": map[string][]string{f.ent: {"title"}},
		}
		out, _ := f.sync("u1", req)
		if len(out.Subs) != 0 {
			t.Fatalf("unchanged region came back: %v", out.Subs)
		}
		if got := out.Recs[f.ent][n1].F["title"]; got != "one" {
			t.Fatalf("record title %q, want one", got)
		}

		if _, err := f.ch.UpdateOne(liveAs("u1"), n1, map[string]any{"title": "two"}); err != nil {
			t.Fatal(err)
		}
		if got := c.take(); !slices.Equal(got, []int{0, 1}) {
			t.Fatalf("update marked %v, want [0 1]", got)
		}
		out, _ = f.sync("u1", req)
		if !strings.Contains(out.Subs["1"].HTML, "two") {
			t.Fatalf("region after update: %+v", out.Subs)
		}
	})
}

// writeAroundSavepoint commits a write to n2 in a transaction whose
// savepoint wrote n1 and rolled back.
func (f *liveFixture) writeAroundSavepoint(t *testing.T, c *liveConn, n1, n2 string) {
	t.Helper()
	boom := errors.New("boom")
	err := f.app.InTx(liveAs("u1"), func(ctx context.Context, _ *sql.Tx) error {
		_ = f.app.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
			if _, err := f.ch.UpdateOne(ctx, n1, map[string]any{"title": "y"}); err != nil {
				return err
			}
			return boom
		})
		if _, err := f.ch.UpdateOne(ctx, n2, map[string]any{"title": "z"}); err != nil {
			return err
		}
		if got := c.take(); len(got) != 0 {
			t.Errorf("marked %v before commit", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLiveRollbackAndSavepointDropChanges(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		f := newLiveFixture(t, db)
		n1, n2 := f.create("u1", "a", "one"), f.create("u1", "b", "two")
		c := f.open("c1", "u1")
		da, ta := f.desc("u1", "a")
		db_, tb := f.desc("u1", "b")
		f.sync("u1", map[string]any{"c": "c1", "subs": []map[string]any{{"i": 1, "d": da, "tag": ta}, {"i": 2, "d": db_, "tag": tb}}})

		boom := errors.New("boom")
		err := f.app.InTx(liveAs("u1"), func(ctx context.Context, _ *sql.Tx) error {
			if _, err := f.ch.UpdateOne(ctx, n1, map[string]any{"title": "x"}); err != nil {
				return err
			}
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatal(err)
		}
		if got := c.take(); len(got) != 0 {
			t.Fatalf("rolled-back write marked %v", got)
		}

		f.writeAroundSavepoint(t, c, n1, n2)
		if got := c.take(); !slices.Equal(got, []int{2}) {
			t.Fatalf("commit with a rolled-back savepoint marked %v, want [2]", got)
		}
	})
}

// A transaction carried by db.WithTx alone has no queue to hold a change
// until the commit. Changed refuses it rather than sending it before the
// commit, where a rollback would leave the pages told of a write that
// never landed.
func TestLiveChangedRefusesATransactionWithNoQueue(t *testing.T) {
	forEachDialect(t, func(t *testing.T, conn *sql.DB, _ Dialect) {
		f := newLiveFixture(t, conn)
		n1 := f.create("u1", "a", "one")
		c := f.open("c1", "u1")
		da, ta := f.desc("u1", "a")
		f.sync("u1", map[string]any{"c": "c1", "subs": []map[string]any{{"i": 1, "d": da, "tag": ta}}})

		tx, err := conn.Begin()
		if err != nil {
			t.Fatal(err)
		}
		boom := errors.New("boom")
		var staged error
		err = gdb.InSavepoint(gdb.WithTx(context.Background(), tx), tx, func(ctx context.Context, _ *sql.Tx) error {
			staged = f.app.Live().Changed(ctx, f.ent, n1, map[string]any{"grp": "a"})
			return boom
		})
		if !errors.Is(err, boom) || !errors.Is(staged, live.ErrNoCommitQueue) {
			t.Fatalf("savepoint = %v, Changed = %v; want boom and ErrNoCommitQueue", err, staged)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		if got := c.take(); len(got) != 0 {
			t.Fatalf("a change in a rolled-back transaction with no queue marked %v", got)
		}
	})
}

// liveAnswer is a mutation answer: a 200 carries v and cur, a 409 v, f
// and error.
type liveAnswer struct {
	V   string `json:"v"`
	Cur *struct {
		V string            `json:"v"`
		F map[string]string `json:"f"`
	} `json:"cur"`
	F     map[string]string `json:"f"`
	Error string            `json:"error"`
}

func (f *liveFixture) mutate(path string, body map[string]any, headers map[string]string) (*httptest.ResponseRecorder, liveAnswer) {
	rec := f.postJSON("u1", path, body, headers)
	var out liveAnswer
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func TestLiveMutation(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		f := newLiveFixture(t, db)
		n1 := f.create("u1", "a", "one")
		mine, other := f.open("tab1", "u1"), f.open("tab2", "u1")
		d, tag := f.desc("u1", "a")
		for _, id := range []string{"tab1", "tab2"} {
			f.sync("u1", map[string]any{"c": id, "subs": []map[string]any{{"i": 1, "d": d, "tag": tag}}, "recs": map[string]map[string]string{f.ent: {n1: ""}}})
		}
		// The body and headers core-ui/live's live-write module sends.
		path := livehub.MutationPath(f.ent + "set")
		v := f.version("u1", n1)
		pastVersion(v)

		rec, out := f.mutate(path, map[string]any{"e": f.ent, "id": n1, "field": "title", "value": "fresh", "v": v}, map[string]string{livehub.ConnHeader: "tab1"})
		if rec.Code != http.StatusOK || out.Cur == nil || out.Cur.F["title"] != "fresh" || out.V == v || out.V == "" || out.Cur.V != out.V {
			t.Fatalf("mutation: %d %s", rec.Code, rec.Body)
		}
		if got := mine.take(); !slices.Equal(got, []int{1}) {
			t.Fatalf("originating tab marked %v, want only its region [1]", got)
		}
		if got := other.take(); !slices.Equal(got, []int{0, 1}) {
			t.Fatalf("other tab marked %v, want [0 1]", got)
		}

		rec, out = f.mutate(path, map[string]any{"e": f.ent, "id": n1, "field": "title", "value": "late", "v": v}, nil)
		if rec.Code != http.StatusConflict || out.F["title"] != "fresh" || out.Error != "Updated elsewhere" || out.V != f.version("u1", n1) {
			t.Fatalf("stale write: %d %s", rec.Code, rec.Body)
		}
	})
}

func TestLiveFormPost(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		f := newLiveFixture(t, db)
		n1 := f.create("u1", "a", "one")
		row, _ := f.ch.GetOne(liveAs("u1"), n1, nil)
		attrs := f.title.Option(liveAs("u1"), row, f.set, "by form")
		if attrs["formmethod"] != "post" || attrs["data-cui-live-html"] != "by form" || attrs["data-cui-live-m"] != f.ent+"set" {
			t.Fatalf("option attrs: %v", attrs)
		}
		post := func(action, referer string) *httptest.ResponseRecorder {
			form := url.Values{attrs["name"]: {attrs["value"]}}
			req := httptest.NewRequest(http.MethodPost, action, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Referer", referer)
			return f.send("u1", req)
		}
		if rec := post(attrs["formaction"], "http://example.com/board?tab=2"); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/board?tab=2" {
			t.Fatalf("form post: %d %q", rec.Code, rec.Header().Get("Location"))
		}
		if row, _ := f.ch.GetOne(liveAs("u1"), n1, nil); row["title"] != "by form" {
			t.Fatalf("form post did not write: %v", row["title"])
		}
		n2 := f.create("u1", "a", "two")
		row2, _ := f.ch.GetOne(liveAs("u1"), n2, nil)
		if rec := post(f.title.Option(liveAs("u1"), row2, f.set, "x")["formaction"], "http://elsewhere.test/phish"); rec.Header().Get("Location") != "/" {
			t.Fatalf("form post from another referer redirected to %q, want /", rec.Header().Get("Location"))
		}

		// F2: a refused form post says so instead of redirecting as if
		// it had worked.
		row, _ = f.ch.GetOne(liveAs("u1"), n1, nil)
		stale := post(f.title.Option(liveAs("u1"), row, f.conflict, "y")["formaction"], "http://example.com/board?tab=2")
		assertFormRefusal(t, "conflict", stale, http.StatusConflict, "Updated elsewhere", `href="/board?tab=2"`)
		missing := strings.Replace(attrs["formaction"], "id="+n1, "id=no-such-record", 1)
		assertFormRefusal(t, "missing record", post(missing, "http://elsewhere.test/phish"), http.StatusNotFound, "", `href="/"`)

		// Neon 10: a form body the server cannot read answers the same
		// HTML page, not JSON a browser with no script would show raw.
		raw := func(body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, attrs["formaction"], strings.NewReader(body))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Referer", "http://example.com/board")
			return f.send("u1", req)
		}
		assertFormRefusal(t, "malformed body", raw("value=%zz"), http.StatusBadRequest, "", `href="/board"`)
		assertFormRefusal(t, "oversized body", raw("value="+strings.Repeat("x", livehub.MaxSyncBody)), http.StatusRequestEntityTooLarge, "", `href="/board"`)
	})
}

func assertFormRefusal(t *testing.T, name string, rec *httptest.ResponseRecorder, status int, reason, back string) {
	t.Helper()
	body := rec.Body.String()
	if rec.Code != status || rec.Header().Get("Location") != "" {
		t.Fatalf("%s: answered %d to %q, want %d and no redirect", name, rec.Code, rec.Header().Get("Location"), status)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(body, reason) || !strings.Contains(body, back) {
		t.Fatalf("%s: page %q lacks %q or %q", name, body, reason, back)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s: Cache-Control %q, want no-store", name, got)
	}
}
