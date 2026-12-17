package framework

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

// Two Apps in one process register the same names without a panic, and
// each runs its own closures and serves only its own mutations.
func TestTwoAppsKeepTheirOwnLiveRegistries(t *testing.T) {
	one, two := NewApp(), NewApp()
	r1 := one.Live().Region("board", func(context.Context, live.Params) (render.HTML, error) { return "one", nil })
	r2 := two.Live().Region("board", func(context.Context, live.Params) (render.HTML, error) { return "two", nil })
	notes := one.Live().Field("notes", "title", func(context.Context, map[string]any) render.HTML { return "" })
	two.Live().Field("notes", "title", func(context.Context, map[string]any) render.HTML { return "" })
	notes.Mutation("only-one", func(context.Context, live.Change) error { return nil })

	if got := r1.Render(context.Background(), nil); !strings.Contains(string(got), "one") {
		t.Fatalf("app one rendered %s", got)
	}
	if got := r2.Render(context.Background(), nil); !strings.Contains(string(got), "two") {
		t.Fatalf("app two rendered %s", got)
	}
	req := httptest.NewRequest(http.MethodPost, livehub.MutationPath("only-one"), strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	two.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("app two served app one's mutation: %d", rec.Code)
	}
}

// The live endpoints exist only once an App registers something live.
func TestLiveAttachesOnFirstRegistration(t *testing.T) {
	a := NewApp()
	post := func() int {
		req := httptest.NewRequest(http.MethodPost, livehub.SyncPath, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		a.router.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := post(); code == http.StatusOK {
		t.Fatal("the sync endpoint answered before anything registered")
	}
	a.Live().Field("notes", "title", func(context.Context, map[string]any) render.HTML { return "" })
	if code := post(); code != http.StatusOK {
		t.Fatalf("after a registration the sync endpoint answered %d", code)
	}
}

// Astra 5: a 200 carries the version the caller's write committed apart
// from the record as read after the commit, which a later write may have
// moved on.
func TestMutationAnswersCommittedAndCurrentVersions(t *testing.T) {
	forEachDialect(t, func(t *testing.T, sqlDB *sql.DB, _ Dialect) {
		f := newLiveFixture(t, sqlDB)
		n1 := f.create("u1", "a", "one")
		f.title.Mutation(f.ent+"then", func(ctx context.Context, c live.Change) error {
			if _, err := f.ch.UpdateOne(ctx, c.ID, map[string]any{"title": c.Value}); err != nil {
				return err
			}
			q, _ := db.CommitQueueFromContext(ctx)
			q.Add(func() {
				time.Sleep(2 * time.Millisecond)
				_, _ = f.ch.UpdateOne(liveAs("u1"), c.ID, map[string]any{"title": "after"})
			})
			return nil
		})
		rec, out := f.mutate(livehub.MutationPath(f.ent+"then"), map[string]any{"e": f.ent, "id": n1, "field": "title", "value": "mine"}, nil)
		if rec.Code != http.StatusOK || out.V == "" || out.Cur == nil {
			t.Fatalf("mutation: %d %s", rec.Code, rec.Body)
		}
		if out.Cur.F["title"] != "after" || out.Cur.V == out.V || out.Cur.V != f.version("u1", n1) {
			t.Fatalf("cur is not the record after the later write, or v is not the caller's own: %s", rec.Body)
		}
	})
}

// Review 2, finding 6: the stream does not mark the writer's own record,
// so its answer renders every field the page holds, not only the one it
// wrote. A write to title that moves grp too comes back with both; a
// held column no field renders, or one named twice, adds nothing. A 409
// carries the same fields, or the page's other fields stay behind.
func TestMutationAnswerRendersEveryHeldField(t *testing.T) {
	forEachDialect(t, func(t *testing.T, sqlDB *sql.DB, _ Dialect) {
		f := newLiveFixture(t, sqlDB)
		f.app.Live().Field(f.ent, "grp", func(_ context.Context, row map[string]any) render.HTML {
			return render.HTML("grp=" + row["grp"].(string))
		})
		n1 := f.create("u1", "a", "one")
		f.title.Mutation(f.ent+"move", func(ctx context.Context, c live.Change) error {
			_, err := f.ch.UpdateOne(ctx, c.ID, map[string]any{"title": c.Value, "grp": "b"})
			return err
		})
		rec, out := f.mutate(livehub.MutationPath(f.ent+"move"), map[string]any{
			"e": f.ent, "id": n1, "field": "title", "value": "moved",
			"fs": []string{"title", "grp", "grp", "owner_id"},
		}, nil)
		if rec.Code != http.StatusOK || out.Cur == nil {
			t.Fatalf("mutation: %d %s", rec.Code, rec.Body)
		}
		want := map[string]string{"title": "moved", "grp": "grp=b"}
		if !maps.Equal(out.Cur.F, want) {
			t.Fatalf("cur.f = %v, want %v", out.Cur.F, want)
		}
		rec, out = f.mutate(livehub.MutationPath(f.ent+"conflict"), map[string]any{
			"e": f.ent, "id": n1, "field": "title", "value": "late", "fs": []string{"title", "grp"},
		}, nil)
		if rec.Code != http.StatusConflict || !maps.Equal(out.F, want) {
			t.Fatalf("conflict: %d %s, want f %v", rec.Code, rec.Body, want)
		}
	})
}

// Astra 6: a write that commits answers 200 even when the caller can no
// longer read the record afterwards; it never answers an error for a
// write that happened.
func TestCommittedWriteAnswers200WhenTheRecordIsGone(t *testing.T) {
	forEachDialect(t, func(t *testing.T, sqlDB *sql.DB, dialect Dialect) {
		f := newLiveFixture(t, sqlDB)
		n1 := f.create("u1", "a", "one")
		f.title.Mutation(f.ent+"give", func(ctx context.Context, c live.Change) error {
			tx, _ := db.TxFromContext(ctx)
			q := "UPDATE " + f.ent + " SET owner_id = ? WHERE id = ?"
			if dialect == DialectPostgres {
				q = "UPDATE " + f.ent + " SET owner_id = $1 WHERE id = $2"
			}
			_, err := tx.ExecContext(ctx, q, "u2", c.ID)
			return err
		})
		rec, out := f.mutate(livehub.MutationPath(f.ent+"give"), map[string]any{"e": f.ent, "id": n1, "field": "title", "value": "x"}, nil)
		if rec.Code != http.StatusOK || out.Cur != nil {
			t.Fatalf("a committed write the caller can no longer read answered %d %s", rec.Code, rec.Body)
		}
	})
}

// Neon 12: a multipart form post writes the value it carries.
func TestLiveMultipartFormPost(t *testing.T) {
	forEachDialect(t, func(t *testing.T, sqlDB *sql.DB, _ Dialect) {
		f := newLiveFixture(t, sqlDB)
		n1 := f.create("u1", "a", "one")
		row, _ := f.ch.GetOne(liveAs("u1"), n1, nil)
		attrs := f.title.Option(liveAs("u1"), row, f.set, "by multipart")
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField(attrs["name"], attrs["value"])
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, attrs["formaction"], &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		if rec := f.send("u1", req); rec.Code != http.StatusSeeOther {
			t.Fatalf("multipart post: %d %s", rec.Code, rec.Body)
		}
		if row, _ := f.ch.GetOne(liveAs("u1"), n1, nil); row["title"] != "by multipart" {
			t.Fatalf("multipart post wrote %q", row["title"])
		}
	})
}

// Astra 4: the conflict check live-data.md documents. Two writers read
// the same version, then write; a conditional update on the version
// column claims the row, so exactly one wins and the other gets 409. On
// Postgres both transactions have read before either writes; SQLite runs
// them one after the other.
func TestConditionalUpdateLetsOneWriterWin(t *testing.T) {
	forEachDialect(t, func(t *testing.T, sqlDB *sql.DB, dialect Dialect) {
		f := newLiveFixture(t, sqlDB)
		n1 := f.create("u1", "a", "one")
		if _, err := f.ch.UpdateOne(liveAs("u1"), n1, map[string]any{"version": 0}); err != nil {
			t.Fatal(err)
		}
		f.title.Mutation(f.ent+"guarded", guardedWrite(f, dialect, meetUp(2)))
		v := f.version("u1", n1)
		codes := make([]int, 2)
		var wg sync.WaitGroup
		for i, value := range []string{"first", "second"} {
			wg.Go(func() {
				rec, _ := f.mutate(livehub.MutationPath(f.ent+"guarded"), map[string]any{"e": f.ent, "id": n1, "field": "title", "value": value, "v": v}, nil)
				codes[i] = rec.Code
			})
		}
		wg.Wait()
		slices.Sort(codes)
		if !slices.Equal(codes, []int{http.StatusOK, http.StatusConflict}) {
			t.Fatalf("answers %v, want one 200 and one 409", codes)
		}
	})
}

// meetUp returns a wait that lets n callers through together, or each
// after 300 ms: SQLite holds one connection, so a second writer cannot
// start until the first commits.
func meetUp(n int) func() {
	var arrived sync.WaitGroup
	arrived.Add(n)
	all := make(chan struct{})
	go func() { arrived.Wait(); close(all) }()
	return func() {
		arrived.Done()
		select {
		case <-all:
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// guardedWrite is the mutation live-data.md shows: read as the caller,
// compare the version, claim the row with a conditional update, then
// write through the CRUD handler. wait runs after the read.
func guardedWrite(f *liveFixture, dialect Dialect, wait func()) func(context.Context, live.Change) error {
	q := "UPDATE " + f.ent + " SET version = version + 1 WHERE id = ? AND version = ?"
	if dialect == DialectPostgres {
		q = "UPDATE " + f.ent + " SET version = version + 1 WHERE id = $1 AND version = $2"
	}
	return func(ctx context.Context, c live.Change) error {
		rd, err := f.app.Reader(ctx, f.ent)
		if err != nil {
			return err
		}
		row, err := rd.Get(c.ID)
		if err != nil {
			return err
		}
		if f.app.Live().Version(f.ent, row) != c.Version {
			return live.ErrConflict
		}
		wait()
		tx, _ := db.TxFromContext(ctx)
		res, err := tx.ExecContext(ctx, q, c.ID, row["version"])
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return live.ErrConflict
		}
		_, err = f.ch.UpdateOne(ctx, c.ID, map[string]any{"title": c.Value})
		return err
	}
}

// Fable 1 (review round 2): a mutation writes the one field it was
// registered on. A request naming another field or entity answers 400
// before the mutation runs, and Change names the field's entity.
func TestMutationWritesOnlyItsOwnField(t *testing.T) {
	forEachDialect(t, func(t *testing.T, sqlDB *sql.DB, _ Dialect) {
		f := newLiveFixture(t, sqlDB)
		grp := f.app.Live().Field(f.ent, "grp", func(context.Context, map[string]any) render.HTML { return "" })
		n1 := f.create("u1", "a", "one")
		var got []live.Change
		f.title.Mutation(f.ent+"rec", func(_ context.Context, c live.Change) error {
			got = append(got, c)
			return nil
		})
		path := livehub.MutationPath(f.ent + "rec")
		for name, body := range map[string]map[string]any{
			"another column":        {"e": f.ent, "id": n1, "field": "grp", "value": "x"},
			"another entity":        {"e": "other", "id": n1, "field": "title", "value": "x"},
			"another dotted column": {"id": n1, "field": f.ent + ".grp", "value": "x"},
		} {
			if rec, _ := f.mutate(path, body, nil); rec.Code != http.StatusBadRequest {
				t.Errorf("%s: %d, want 400", name, rec.Code)
			}
		}
		if len(got) != 0 {
			t.Fatalf("the mutation ran for another field: %+v", got)
		}
		if rec, _ := f.mutate(path, map[string]any{"id": n1, "value": "x"}, nil); rec.Code != http.StatusOK {
			t.Fatalf("a request naming no field: %d %s", rec.Code, rec.Body)
		}
		if len(got) != 1 || got[0].Entity != f.ent || got[0].Field != "title" || got[0].ID != n1 {
			t.Fatalf("the mutation got %+v, want %s.title of %s", got, f.ent, n1)
		}
		row := map[string]any{"id": n1}
		assertLivePanic(t, "a nil mutation", func() { f.title.Option(context.Background(), row, nil, "x") })
		assertLivePanic(t, "another field's", func() { grp.Option(context.Background(), row, f.set, "x") })
	})
}

// assertLivePanic checks that fn panics with a live: message.
func assertLivePanic(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "live: ") {
			t.Errorf("%s: recovered %v, want a live: panic", name, r)
		}
	}()
	fn()
}

// A region on the entity's key follows its record's channel: a CRUD write
// of one row bumps that row's address and not another's, through the
// App's own key column lookup.
func TestLiveKeyChannelBumpsOnlyItsRow(t *testing.T) {
	forEachDialect(t, func(t *testing.T, sqlDB *sql.DB, _ Dialect) {
		f := newLiveFixture(t, sqlDB)
		note := f.app.Live().Channel(f.ent+"-note/{id}", func(context.Context, live.Params) (live.Audience, error) {
			return "member", nil
		}).From(f.ent, "id")
		f.app.Live().Region(f.ent+"row", func(context.Context, live.Params) (render.HTML, error) {
			return "row", nil
		}, note)
		ids := []string{f.create("u1", "a", "one"), f.create("u1", "a", "two")}
		conns := make([]*liveConn, len(ids))
		for i, id := range ids {
			c := &liveConn{}
			conn, _ := f.app.live.hub.Admit(liveAs("u1"), url.Values{livehub.JoinParam: {livehub.EncodeJoin([]string{f.ent + "-note/" + id})}}, c)
			t.Cleanup(conn.Close)
			conns[i] = c
		}
		if _, err := f.ch.UpdateOne(liveAs("u1"), ids[0], map[string]any{"title": "moved"}); err != nil {
			t.Fatal(err)
		}
		if got := conns[0].take(); !slices.Equal(got, []string{f.ent + "-note/" + ids[0]}) {
			t.Fatalf("written row's address bumped %v", got)
		}
		if got := conns[1].take(); len(got) != 0 {
			t.Fatalf("other row's address bumped %v, want none", got)
		}
	})
}

// Every way a handler starts its answer through receiptWriter reaches the
// writer underneath: io.Copy keeps its ReadFrom path and
// http.ResponseController reaches its flush.
func TestReceiptWriterForwardsCopyAndFlush(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	rc, ok := livehub.NewReceipt(req.Context(), livehub.EncodeJoin([]string{"a/1"}))
	if !ok {
		t.Fatal("the receipt was refused")
	}
	rf := &readFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	w := &receiptWriter{ResponseWriter: rf, r: req, rc: rc}
	if n, err := io.Copy(w, struct{ io.Reader }{strings.NewReader("body")}); err != nil || n != 4 || rf.Body.String() != "body" || !w.headed || !rf.used {
		t.Fatalf("copy: %d %v, body %q, headed %v, ReadFrom used %v", n, err, rf.Body, w.headed, rf.used)
	}
	rec := httptest.NewRecorder()
	w = &receiptWriter{ResponseWriter: rec, r: req, rc: rc}
	if err := http.NewResponseController(w).Flush(); err != nil || !rec.Flushed || !w.headed || rec.Code != http.StatusOK {
		t.Fatalf("flush: %v, flushed %v, headed %v, status %d", err, rec.Flushed, w.headed, rec.Code)
	}
	// A flush that fails underneath reports its error.
	w = &receiptWriter{ResponseWriter: failingFlusher{httptest.NewRecorder()}, r: req, rc: rc}
	if err := http.NewResponseController(w).Flush(); !errors.Is(err, errFlushFailed) {
		t.Fatalf("a failed flush answered %v, want %v", err, errFlushFailed)
	}
}

// readFromRecorder is a recorder that notes an io.Copy reached its
// ReadFrom.
type readFromRecorder struct {
	*httptest.ResponseRecorder
	used bool
}

func (r *readFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.used = true
	return io.Copy(r.ResponseRecorder.Body, src)
}

var errFlushFailed = errors.New("flush failed")

// failingFlusher is a recorder whose flush fails.
type failingFlusher struct{ *httptest.ResponseRecorder }

func (failingFlusher) FlushError() error { return errFlushFailed }
