package framework

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"mime/multipart"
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
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
	"github.com/DonaldMurillo/gofastr/framework/internal/ownertest"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/outbox"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func awaitChan[T any](t testing.TB, ch <-chan T, d time.Duration, msg string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(d):
		t.Fatal(msg)
		var zero T
		return zero
	}
}

func awaitClosed(t testing.TB, ch <-chan struct{}, d time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(msg)
	}
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func tryRecv[T any](ch <-chan T) (T, bool) {
	select {
	case v := <-ch:
		return v, true
	default:
		var zero T
		return zero, false
	}
}

func assertNoEvent[T any](t testing.TB, ch <-chan T, d time.Duration, msg string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("%s: %+v", msg, v)
	case <-time.After(d):
	}
}

func wantReceipt(t testing.TB, raw, wantKey, wantCommit string) {
	t.Helper()
	var receipt struct {
		B []struct {
			K string `json:"k"`
			X string `json:"x"`
		} `json:"b"`
	}
	err := json.Unmarshal([]byte(raw), &receipt)
	badCommit := len(receipt.B) != 1 || receipt.B[0].K != wantKey || receipt.B[0].X == "" || (wantCommit != "" && receipt.B[0].X != wantCommit)
	wantFalsef(t, err != nil || badCommit, "receipt %q: err=%v, want key %q commit %q", raw, err, wantKey, wantCommit)
}

type asyncTxProbeKey struct{}

// TestEmitAsyncSubscriberDoesNotJoinEmitterTx verifies an EmitAsync subscriber
// writes in its own transaction while retaining other context values.
func TestEmitAsyncSubscriberDoesNotJoinEmitterTx(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		createPostsTestTable(t, db)
		app := newPostsApp(t, db)
		type result struct {
			err   error
			value any
		}
		got := make(chan result, 1)
		app.Events().On("post.noted", func(ctx context.Context, _ event.Event) error {
			err := app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error { return insertPost(ctx, tx, "from-subscriber") })
			got <- result{err, ctx.Value(asyncTxProbeKey{})}
			return nil
		})
		ctx := context.WithValue(context.Background(), asyncTxProbeKey{}, "kept")
		must(t, app.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
			if err := insertPost(ctx, tx, "from-request"); err != nil {
				return err
			}
			app.Events().EmitAsync(ctx, event.Event{Type: "post.noted"})
			return nil
		}))
		r := awaitChan(t, got, 10*time.Second, "subscriber never ran")
		checkTruef(t, r.err == nil, "subscriber InTx failed: %v", r.err)
		checkAnyEq(t, r.value, "kept")
		checkEq(t, postIDs(t, db), "from-request,from-subscriber")
	})
}

func TestWithFanout_CrossAppDelivery(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		f := fanout.NewInProcess()
		appB := NewApp(WithFanout(f), WithoutDefaultMiddleware())
		got, remote := make(chan event.Event, 4), make(chan bool, 4)
		appB.Events().On(event.EntityCreated, func(ctx context.Context, e event.Event) error {
			got <- e
			remote <- event.IsRemote(ctx)
			return nil
		})
		appA := NewApp(WithDB(db), WithFanout(f), WithoutDefaultMiddleware())
		appA.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}.WithTimestamps(false))
		mustAutoMigrate(t, db, appA)
		rec := serveReq(t, appA.Router(), http.MethodPost, "/posts", `{"title":"hello"}`, withJSON(), withCtx(func(ctx context.Context) context.Context {
			return handler.SetUser(ctx, struct{ ID string }{ID: "u1"})
		}))
		wantStatus(t, rec, http.StatusCreated)
		e := awaitChan(t, got, 3*time.Second, "event emitted on replica A never reached replica B")
		data, ok := e.Data.(map[string]any)
		wantTruef(t, ok, "remote event data type %T, want map[string]any", e.Data)
		checkAnyEq(t, data["entity"], "posts")
		checkTrue(t, <-remote, "event.IsRemote should be true on replica B")
	})
}

type fanoutHost struct {
	wired   chan fanout.Fanout
	stopped chan struct{}
}

func (*fanoutHost) Mount(*router.Router) {}
func (h *fanoutHost) SetFanout(f fanout.Fanout) (func(), error) {
	h.wired <- f
	return func() { close(h.stopped) }, nil
}

func TestWithFanout_WiresMountedHost(t *testing.T) {
	f := fanout.NewInProcess()
	h := &fanoutHost{wired: make(chan fanout.Fanout, 1), stopped: make(chan struct{})}
	app := NewApp(WithFanout(f), WithoutDefaultMiddleware())
	app.Mount(h)
	gotF, ok := tryRecv(h.wired)
	wantTrue(t, ok, "Mount did not wire SetFanout host")
	checkTrue(t, gotF == fanout.Fanout(f), "host wired to wrong fanout")
	mustf(t, shutdownWithin(app, 5*time.Second), "shutdown")
	checkTrue(t, isClosed(h.stopped), "Shutdown did not detach mounted host fanout")
}

type blockingPresenceFanout struct {
	fanout.Fanout
	blockGoodbye bool
	entered      chan context.Context
	release      chan struct{}
	detached     chan struct{}
	goodbyes     atomic.Int32
}

func (f *blockingPresenceFanout) Publish(ctx context.Context, topic string, payload []byte) error {
	if topic == "gofastr.presence" {
		if _, body, err := fanout.Unwrap(payload); err == nil {
			var msg struct {
				Members []json.RawMessage `json:"m"`
			}
			if json.Unmarshal(body, &msg) == nil {
				goodbye := len(msg.Members) == 0
				if goodbye {
					f.goodbyes.Add(1)
				}
				if goodbye == f.blockGoodbye {
					f.entered <- ctx
					<-f.release
				}
			}
		}
	}
	return f.Fanout.Publish(ctx, topic, payload)
}

func (f *blockingPresenceFanout) Subscribe(topic string, fn func([]byte)) (func(), error) {
	cancel, err := f.Fanout.Subscribe(topic, fn)
	if err != nil || topic != "gofastr.presence" {
		return cancel, err
	}
	return func() { cancel(); close(f.detached) }, nil
}

func waitIslandsDetached(t *testing.T, m *island.Manager) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); !time.Now().After(deadline); time.Sleep(5 * time.Millisecond) {
		if stop, err := m.SetFanout(fanout.NewInProcess()); err == nil {
			stop()
			return
		}
	}
	t.Error("island fanout did not detach after Publish was released")
}

type islandStopCase struct {
	name         string
	blockGoodbye bool
	timeout      time.Duration
}

func runIslandFanoutStopCase(t *testing.T, tc islandStopCase) {
	f := &blockingPresenceFanout{Fanout: fanout.NewInProcess(), blockGoodbye: tc.blockGoodbye, entered: make(chan context.Context, 1), release: make(chan struct{}), detached: make(chan struct{})}
	a := NewApp(WithFanout(f), WithSecret(strings.Repeat("s", 32)), WithoutDefaultMiddleware())
	host := uihost.New(app.NewApp("presence"))
	a.Mount(host)
	defer host.Islands.PresenceJoin("session", island.PresenceIdentity{UserID: "user"}, []string{"doc:1"}).Leave()
	defer func() {
		close(f.release)
		waitIslandsDetached(t, host.Islands)
		want := int32(0)
		if tc.blockGoodbye {
			want = 1
		}
		checkEq(t, f.goodbyes.Load(), want)
	}()
	if !tc.blockGoodbye {
		awaitChan(t, f.entered, 2*time.Second, "presence Publish did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Shutdown(ctx) }()
	if tc.blockGoodbye {
		got, _ := awaitChan(t, f.entered, 2*time.Second, "presence Publish did not start").Deadline()
		want, _ := ctx.Deadline()
		checkTruef(t, got.Equal(want), "goodbye deadline = %v, want %v", got, want)
	}
	err := awaitChan(t, done, time.Second, "Shutdown waited past deadline for blocked presence Publish")
	wantErrIs(t, err, context.DeadlineExceeded)
	wantErrContains(t, err, "island fanout stop abandoned after the drain deadline")
	awaitClosed(t, f.detached, 2*time.Second, "presence subscription still attached after Shutdown")
}

func TestShutdownBoundsIslandFanoutStop(t *testing.T) {
	for _, tc := range []islandStopCase{
		{name: "queued roster", timeout: 100 * time.Millisecond},
		{name: "goodbye", blockGoodbye: true, timeout: 100 * time.Millisecond},
		{name: "already expired", timeout: -time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) { runIslandFanoutStopCase(t, tc) })
	}
}

func TestShutdownDetachesIslandFanoutInOrder(t *testing.T) {
	f := &blockingPresenceFanout{Fanout: fanout.NewInProcess(), entered: make(chan context.Context, 1), release: make(chan struct{}), detached: make(chan struct{})}
	close(f.release)
	a := NewApp(WithFanout(f), WithSecret(strings.Repeat("s", 32)), WithoutDefaultMiddleware())
	a.OnStop(func() error {
		if !isClosed(f.detached) {
			return errors.New("island fanout is still attached during an earlier OnStop hook")
		}
		if n := f.goodbyes.Load(); n != 1 {
			return fmt.Errorf("goodbyes before OnStop = %d, want 1", n)
		}
		return nil
	})
	host := uihost.New(app.NewApp("presence"))
	a.Mount(host)
	defer host.Islands.PresenceJoin("session", island.PresenceIdentity{UserID: "user"}, []string{"doc:1"}).Leave()
	must(t, shutdownWithin(a, 2*time.Second))
}

func TestWithFanout_NilPanics(t *testing.T) { mustPanic(t, func() { WithFanout(nil) }) }

type blockingEventFanout struct{ publishing, release, detached chan struct{} }

func (f *blockingEventFanout) Publish(context.Context, string, []byte) error {
	close(f.publishing)
	<-f.release
	return nil
}
func (f *blockingEventFanout) Subscribe(string, func([]byte)) (func(), error) {
	return func() { close(f.detached) }, nil
}

func runEventBridgeDeadlineCase(t *testing.T, timeout time.Duration) {
	synctest.Test(t, func(t *testing.T) {
		f := &blockingEventFanout{make(chan struct{}), make(chan struct{}), make(chan struct{})}
		defer close(f.release)
		app := NewApp(WithFanout(f), WithoutDefaultMiddleware())
		finalHookRan := make(chan struct{})
		app.OnStopFirst(func() error {
			close(finalHookRan)
			if timeout > 0 {
				checkTrue(t, isClosed(f.detached), "event bridge not detached before final stop hook")
			}
			return nil
		})
		must(t, app.Events().Emit(context.Background(), event.Event{Type: "ping"}))
		<-f.publishing
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- app.Shutdown(ctx) }()
		if timeout > 0 {
			synctest.Wait()
			if err, early := tryRecv(done); early {
				t.Fatalf("Shutdown returned before deadline: %v", err)
			}
		}
		<-ctx.Done()
		synctest.Wait()
		err, ok := tryRecv(done)
		wantTrue(t, ok, "Shutdown still waiting after deadline")
		checkErrIs(t, err, context.DeadlineExceeded)
		checkErrContains(t, err, "event bridge stop abandoned after the drain deadline")
		checkTrue(t, isClosed(finalHookRan), "Shutdown skipped final stop hook")
		checkTrue(t, isClosed(f.detached), "Shutdown did not start event bridge stop")
	})
}

func TestEventBridgeShutdownDeadline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
	}{{"in-flight", time.Second}, {"already-expired", -time.Second}} {
		t.Run(tc.name, func(t *testing.T) { runEventBridgeDeadlineCase(t, tc.timeout) })
	}
}

func TestWithFanout_GrantStorePropagates(t *testing.T) {
	db, ctx := sqltest.OpenMemory(t), context.Background()
	policyA, policyB := access.NewRolePolicy(), access.NewRolePolicy()
	storeA, storeB := access.NewGrantStore(db, policyA), access.NewGrantStore(db, policyB)
	mustf(t, storeA.EnsureSchema(ctx), "EnsureSchema A")
	mustf(t, storeA.LoadInto(ctx, policyA), "LoadInto A")
	mustf(t, storeB.LoadInto(ctx, policyB), "LoadInto B")
	f := fanout.NewInProcess()
	appA := NewApp(WithFanout(f), WithGrantStore(storeA), WithoutDefaultMiddleware())
	appB := NewApp(WithFanout(f), WithGrantStore(storeB), WithoutDefaultMiddleware())
	defer func() { _ = appA.Shutdown(ctx); _ = appB.Shutdown(ctx) }()
	mustf(t, storeA.Grant(ctx, "editor", "posts:read"), "Grant on A")
	cB := access.WithRoles(access.WithPolicy(ctx, policyB), []string{"editor"})
	for deadline := time.Now().Add(2 * time.Second); !access.Can(cB, "posts:read"); time.Sleep(5 * time.Millisecond) {
		wantFalse(t, time.Now().After(deadline), "grant did not propagate to replica B")
	}
}

type accessSubErrFanout struct{}

func (accessSubErrFanout) Publish(context.Context, string, []byte) error { return nil }
func (accessSubErrFanout) Subscribe(topic string, _ func([]byte)) (func(), error) {
	if topic == "gofastr.access" {
		return nil, errors.New("subscribe boom")
	}
	return func() {}, nil
}

func TestWithGrantStore_FanoutSubscribeErrorPanics(t *testing.T) {
	store := access.NewGrantStore(sqltest.OpenMemory(t), access.NewRolePolicy())
	mustf(t, store.EnsureSchema(context.Background()), "EnsureSchema")
	mustPanicContains(t, "access fanout subscribe", func() {
		NewApp(WithFanout(accessSubErrFanout{}), WithGrantStore(store), WithoutDefaultMiddleware())
	})
}

func TestTwoAppsKeepTheirOwnLiveRegistries(t *testing.T) {
	one, two := NewApp(), NewApp()
	r1 := one.Live().Region("board", func(context.Context, live.Params) (render.HTML, error) { return "one", nil })
	r2 := two.Live().Region("board", func(context.Context, live.Params) (render.HTML, error) { return "two", nil })
	notes := one.Live().Field("notes", "title", func(context.Context, map[string]any) render.HTML { return "" })
	two.Live().Field("notes", "title", func(context.Context, map[string]any) render.HTML { return "" })
	notes.Mutation("only-one", func(context.Context, live.Change) error { return nil })
	wantContains(t, string(r1.Render(context.Background(), nil)), "one")
	wantContains(t, string(r2.Render(context.Background(), nil)), "two")
	wantStatus(t, serveReq(t, two.router, http.MethodPost, livehub.MutationPath("only-one"), `{}`, withJSON()), http.StatusNotFound)
}

func TestLiveAttachesOnFirstRegistration(t *testing.T) {
	a := NewApp()
	post := func() int { return serveReq(t, a.router, http.MethodPost, livehub.SyncPath, `{}`, withJSON()).Code }
	wantNeq(t, post(), http.StatusOK)
	a.Live().Field("notes", "title", func(context.Context, map[string]any) render.HTML { return "" })
	wantEq(t, post(), http.StatusOK)
}

func forEachLiveFixture(t *testing.T, fn func(t *testing.T, f *liveFixture, db *sql.DB, dialect Dialect)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, sqlDB *sql.DB, d Dialect) { fn(t, newLiveFixture(t, sqlDB), sqlDB, d) })
}

func TestMutationAnswersCommittedAndCurrentVersions(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, _ *sql.DB, _ Dialect) {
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
		wantFalsef(t, rec.Code != http.StatusOK || out.V == "" || out.Cur == nil, "mutation: %d %s", rec.Code, rec.Body)
		wantFalsef(t, out.Cur.F["title"] != "after" || out.Cur.V == out.V || out.Cur.V != f.version("u1", n1), "cur/v mismatch: %s", rec.Body)
	})
}

func TestMutationAnswerRendersEveryHeldField(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, _ *sql.DB, _ Dialect) {
		f.app.Live().Field(f.ent, "grp", func(_ context.Context, row map[string]any) render.HTML {
			return render.HTML("grp=" + row["grp"].(string))
		})
		n1 := f.create("u1", "a", "one")
		f.title.Mutation(f.ent+"move", func(ctx context.Context, c live.Change) error {
			return err2(f.ch.UpdateOne(ctx, c.ID, map[string]any{"title": c.Value, "grp": "b"}))
		})
		rec, out := f.mutate(livehub.MutationPath(f.ent+"move"), map[string]any{"e": f.ent, "id": n1, "field": "title", "value": "moved", "fs": []string{"title", "grp", "grp", "owner_id"}}, nil)
		wantFalsef(t, rec.Code != http.StatusOK || out.Cur == nil, "mutation: %d %s", rec.Code, rec.Body)
		want := map[string]string{"title": "moved", "grp": "grp=b"}
		wantTruef(t, maps.Equal(out.Cur.F, want), "cur.f = %v, want %v", out.Cur.F, want)
		rec, out = f.mutate(livehub.MutationPath(f.ent+"conflict"), map[string]any{"e": f.ent, "id": n1, "field": "title", "value": "late", "fs": []string{"title", "grp"}}, nil)
		wantFalsef(t, rec.Code != http.StatusConflict || !maps.Equal(out.F, want), "conflict: %d %s", rec.Code, rec.Body)
	})
}

func TestCommittedWriteAnswers200WhenTheRecordIsGone(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, _ *sql.DB, dialect Dialect) {
		n1 := f.create("u1", "a", "one")
		f.title.Mutation(f.ent+"give", func(ctx context.Context, c live.Change) error {
			tx, _ := db.TxFromContext(ctx)
			return err2(tx.ExecContext(ctx, updateOwnerSQL(dialect, f.ent), "u2", c.ID))
		})
		rec, out := f.mutate(livehub.MutationPath(f.ent+"give"), map[string]any{"e": f.ent, "id": n1, "field": "title", "value": "x"}, nil)
		wantFalsef(t, rec.Code != http.StatusOK || out.Cur != nil, "committed unreadable write answered %d %s", rec.Code, rec.Body)
	})
}

func TestLiveMultipartFormPost(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, _ *sql.DB, _ Dialect) {
		n1 := f.create("u1", "a", "one")
		attrs := f.option("u1", n1, f.set, "by multipart")
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField(attrs["name"], attrs["value"])
		_ = mw.Close()
		wantStatus(t, f.sendReq("u1", http.MethodPost, attrs["formaction"], &body, withHeader("Content-Type", mw.FormDataContentType())), http.StatusSeeOther)
		wantAnyEq(t, f.rowTitle("u1", n1), "by multipart")
	})
}

func TestConditionalUpdateLetsOneWriterWin(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, _ *sql.DB, dialect Dialect) {
		n1 := f.create("u1", "a", "one")
		must(t, err2(f.ch.UpdateOne(liveAs("u1"), n1, map[string]any{"version": 0})))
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
		wantTruef(t, slices.Equal(codes, []int{http.StatusOK, http.StatusConflict}), "answers %v", codes)
	})
}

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
		return err2(f.ch.UpdateOne(ctx, c.ID, map[string]any{"title": c.Value}))
	}
}

func TestMutationWritesOnlyItsOwnField(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, _ *sql.DB, _ Dialect) {
		grp := f.app.Live().Field(f.ent, "grp", func(context.Context, map[string]any) render.HTML { return "" })
		n1 := f.create("u1", "a", "one")
		var got []live.Change
		f.title.Mutation(f.ent+"rec", func(_ context.Context, c live.Change) error { got = append(got, c); return nil })
		path := livehub.MutationPath(f.ent + "rec")
		for _, body := range []map[string]any{
			{"e": f.ent, "id": n1, "field": "grp", "value": "x"},
			{"e": "other", "id": n1, "field": "title", "value": "x"},
			{"id": n1, "field": f.ent + ".grp", "value": "x"},
		} {
			rec, _ := f.mutate(path, body, nil)
			checkStatus(t, rec, http.StatusBadRequest)
		}
		wantEq(t, len(got), 0)
		rec, _ := f.mutate(path, map[string]any{"id": n1, "value": "x"}, nil)
		wantStatus(t, rec, http.StatusOK)
		wantFalsef(t, len(got) != 1 || got[0].Entity != f.ent || got[0].Field != "title" || got[0].ID != n1, "got %+v", got)
		row := map[string]any{"id": n1}
		mustPanicContains(t, "live: ", func() { f.title.Option(context.Background(), row, nil, "x") })
		mustPanicContains(t, "live: ", func() { grp.Option(context.Background(), row, f.set, "x") })
	})
}

func TestLiveKeyChannelBumpsOnlyItsRow(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, _ *sql.DB, _ Dialect) {
		note := f.app.Live().Channel(f.ent+"-note/{id}", func(context.Context, live.Params) (live.Audience, error) { return "member", nil }).From(f.ent, "id")
		f.app.Live().Region(f.ent+"row", func(context.Context, live.Params) (render.HTML, error) { return "row", nil }, note)
		ids := []string{f.create("u1", "a", "one"), f.create("u1", "a", "two")}
		conns := make([]*liveConn, len(ids))
		for i, id := range ids {
			c := &liveConn{}
			conn, _ := f.app.live.hub.Admit(liveAs("u1"), url.Values{livehub.JoinParam: {livehub.EncodeJoin([]string{f.ent + "-note/" + id})}}, c)
			t.Cleanup(conn.Close)
			conns[i] = c
		}
		must(t, err2(f.ch.UpdateOne(liveAs("u1"), ids[0], map[string]any{"title": "moved"})))
		wantTruef(t, slices.Equal(conns[0].take(), []string{f.ent + "-note/" + ids[0]}), "written row did not bump")
		wantEq(t, len(conns[1].take()), 0)
	})
}

func TestReceiptWriterForwardsCopyAndFlush(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	rc, ok := livehub.NewReceipt(req.Context(), livehub.EncodeJoin([]string{"a/1"}))
	wantTrue(t, ok, "receipt refused")
	rf := &readFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	w := &receiptWriter{ResponseWriter: rf, r: req, rc: rc}
	n, err := io.Copy(w, struct{ io.Reader }{strings.NewReader("body")})
	wantFalsef(t, err != nil || n != 4 || rf.Body.String() != "body" || !w.headed || !rf.used, "copy: %d %v %q", n, err, rf.Body)
	rec := httptest.NewRecorder()
	w = &receiptWriter{ResponseWriter: rec, r: req, rc: rc}
	err = http.NewResponseController(w).Flush()
	wantFalsef(t, err != nil || !rec.Flushed || !w.headed || rec.Code != http.StatusOK, "flush: %v %v %d", err, rec.Flushed, rec.Code)
	w = &receiptWriter{ResponseWriter: failingFlusher{httptest.NewRecorder()}, r: req, rc: rc}
	wantErrIs(t, http.NewResponseController(w).Flush(), errFlushFailed)
}

type readFromRecorder struct {
	*httptest.ResponseRecorder
	used bool
}

func (r *readFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.used = true
	return io.Copy(r.ResponseRecorder.Body, src)
}

var errFlushFailed = errors.New("flush failed")

type failingFlusher struct{ *httptest.ResponseRecorder }

func (failingFlusher) FlushError() error { return errFlushFailed }

func TestLiveFeedSliceRefusesBindHTML(t *testing.T) {
	a := NewApp()
	ch := feedChannel(a, map[string]any{"s": `<img src=x onerror=alert(1)>`})
	s := store.New(fmt.Sprintf("feedhtml%d", feedSeq.Add(1))).String("s", "")
	ctx := store.WithValues(liveAs("u1"))
	must(t, err2(live.Feed(ctx, ch, live.Params{"x": "1"}, "s", s)))
	mustPanicContains(t, s.Name(), func() { _ = s.BindHTML(ctx, "div", nil) })
	wantNotContains(t, string(s.Bind(ctx, "span", nil)), "<img")
	other := store.WithValues(liveAs("u1"))
	_ = s.BindHTML(other, "div", nil)
	mustPanicContains(t, s.Name(), func() { _, _ = live.Feed(other, ch, live.Params{"x": "1"}, "s", s) })
}

func headerAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if uid := r.Header.Get("X-Test-User"); uid != "" {
			ctx = handler.SetUser(ctx, &liveUser{uid})
		}
		if tnt := r.Header.Get("X-Test-Tenant"); tnt != "" {
			ctx = tenant.SetTenantID(ctx, tnt)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func memberInT1(ctx context.Context, _ live.Params) (live.Audience, error) {
	if u, ok := handler.GetUser(ctx); !ok || u.(*liveUser).id != "u1" || tenant.GetTenantID(ctx) != "t1" {
		return live.Deny, nil
	}
	return "member", nil
}

func TestLiveReceiptRunsInsideAuthAndTenant(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire func(*App) *live.Channel
	}{
		{"auth first true", func(a *App) *live.Channel { a.Use(headerAuth); return a.Live().Channel("rcpt/{x}", memberInT1) }},
		{"auth first false", func(a *App) *live.Channel {
			ch := a.Live().Channel("rcpt/{x}", memberInT1)
			a.Use(headerAuth)
			return ch
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := NewApp()
			ch := tc.wire(a)
			a.router.Post("/rcpt-write", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := ch.NotifyTo(r.Context(), live.Params{"x": "1"}, "member"); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			rec := serveReq(t, a.router, http.MethodPost, "/rcpt-write", nil,
				withHeader("X-Test-User", "u1"), withHeader("X-Test-Tenant", "t1"),
				withHeader(livehub.WantHeader, livehub.EncodeJoin([]string{"rcpt/1"})))
			wantStatus(t, rec, http.StatusNoContent)
			wantReceipt(t, rec.Header().Get(livehub.ChangesHeader), "rcpt/1", "")
		})
	}
}

func TestLiveRegionJoinRunsOncePerPageLoad(t *testing.T) {
	a := NewApp()
	var joins atomic.Int32
	ch := a.Live().Channel("once/{x}", func(context.Context, live.Params) (live.Audience, error) { joins.Add(1); return "member", nil })
	region := a.Live().Region("oncebox", func(context.Context, live.Params) (render.HTML, error) { return "box", nil }, ch)
	a.router.Get("/once", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := live.Params{"x": "1"}
		_, _ = w.Write([]byte(region.Render(r.Context(), p) + region.Render(r.Context(), p)))
	}))
	for range 2 {
		wantEq(t, strings.Count(serveReq(t, a.router, http.MethodGet, "/once", nil, withReqCtx(liveAs("u1"))).Body.String(), "box"), 2)
	}
	wantEq(t, joins.Load(), int32(2))
}

var feedSeq atomic.Int64

func feedChannel(a *App, obj map[string]any) *live.Channel {
	return a.Live().Channel(fmt.Sprintf("feed%d/{x}", feedSeq.Add(1)), func(context.Context, live.Params) (live.Audience, error) { return "member", nil }).
		Values(func(context.Context, live.Params, live.Audience) (uint64, map[string]any, error) { return 3, obj, nil })
}

func TestLiveFeedRefusesASeedThatDoesNotDecode(t *testing.T) {
	a := NewApp()
	n := store.New(fmt.Sprintf("feedbad%d", feedSeq.Add(1))).Int("n", 5)
	ctx := store.WithValues(liveAs("u1"))
	out, err := live.Feed(ctx, feedChannel(a, map[string]any{"n": "twelve"}), live.Params{"x": "1"}, "n", n)
	wantFalsef(t, err == nil || out != "", "Feed string into int: %q, %v", out, err)
	wantEq(t, n.Value(ctx), 5)
	out, err = live.Feed(ctx, feedChannel(a, map[string]any{}), live.Params{"x": "1"}, "n", n)
	wantFalsef(t, err != nil || out == "" || n.Value(ctx) != 0, "Feed missing key: %q, %v, val=%d", out, err, n.Value(ctx))
}

func TestLiveFeedRefusesAKeyWithoutValues(t *testing.T) {
	a := NewApp()
	ch := a.Live().Channel("novalues/{x}", func(context.Context, live.Params) (live.Audience, error) { return "member", nil })
	s := store.New(fmt.Sprintf("feedkey%d", feedSeq.Add(1))).String("s", "")
	out, err := live.Feed(store.WithValues(liveAs("u1")), ch, live.Params{"x": "1"}, "s", s)
	wantEq(t, out, "")
	wantErrContains(t, err, "Values")
}

func TestLiveValuesNilPanics(t *testing.T) {
	ch := NewApp().Live().Channel("nilvalues/{x}", func(context.Context, live.Params) (live.Audience, error) { return "member", nil })
	mustPanicContains(t, "live: ", func() { ch.Values(nil) })
}

func TestLiveReceiptNeedsTheWritersJoin(t *testing.T) {
	a := NewApp()
	a.Use(headerAuth)
	ch := a.Live().Channel("rcptjoin/{x}", memberInT1)
	a.router.Post("/rcpt-notify", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := ch.Notify(r.Context(), live.Params{"x": "1"}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	for uid, want := range map[string]bool{"u1": true, "u2": false} {
		rec := serveReq(t, a.router, http.MethodPost, "/rcpt-notify", nil,
			withHeader("X-Test-User", uid), withHeader("X-Test-Tenant", "t1"),
			withHeader(livehub.WantHeader, livehub.EncodeJoin([]string{"rcptjoin/1"})))
		checkStatus(t, rec, http.StatusNoContent)
		checkEq(t, rec.Header().Get(livehub.ChangesHeader) != "", want)
	}
}

func assertNoCanary(t *testing.T, where, body string) {
	t.Helper()
	wantFalsef(t, strings.Contains(body, "CANARY"), "%s carried a canary: %s", where, body)
}

func assertMutationsRefuse(t *testing.T, f *liveFixture, secret string) {
	t.Helper()
	for _, m := range []string{f.ent + "set", f.ent + "conflict"} {
		rec := f.postJSON("u1", livehub.MutationPath(m)+"?e="+f.ent, map[string]any{"id": secret, "field": "title", "value": "x"}, nil)
		wantStatus(t, rec, http.StatusNotFound)
		assertNoCanary(t, m+" answer", rec.Body.String())
	}
	d2, _ := f.desc("u2", "a")
	_, body := f.sync("u1", map[string]any{"regions": []map[string]any{{"i": 9, "d": d2}}})
	assertNoCanary(t, "sync with u2's descriptor", body)
}

func updateOwnerSQL(dialect Dialect, table string) string {
	if dialect == DialectPostgres {
		return "UPDATE " + table + " SET owner_id = $1 WHERE id = $2"
	}
	return "UPDATE " + table + " SET owner_id = ? WHERE id = ?"
}

func TestLiveCanaryNeverReachesAnotherViewer(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, db *sql.DB, dialect Dialect) {
		f.create("u1", "a", "mine")
		secret, moving := f.create("u2", "a", "CANARY-u2-secret"), f.create("u1", "a", "CANARY-moving")
		c := f.open("u1", "a")
		d, _ := f.desc("u1", "a")
		req := map[string]any{"regions": []map[string]any{{"i": 1, "d": d, "tag": "stale"}}, "recs": map[string]map[string]string{f.ent: {secret: "", moving: ""}}, "fields": map[string][]string{f.ent: {"title"}}}
		out, body := f.sync("u1", req)
		wantNotContains(t, body, "CANARY-u2")
		wantTruef(t, slices.Contains(out.Lost[f.ent], secret), "u2's record not lost: %s", body)
		assertMutationsRefuse(t, f, secret)
		must(t, err2(db.Exec(updateOwnerSQL(dialect, f.ent), "u2", moving)))
		must(t, f.app.Live().Changed(context.Background(), f.ent, moving, nil))
		bumps := c.snapshotBumps()
		wantFalsef(t, len(bumps) != 1 || bumps[0].Addr != f.addr("a") || bumps[0].Tags != nil, "losing a row bumped %+v", bumps)
		c.take()
		out, body = f.sync("u1", req)
		assertNoCanary(t, "sync after losing row", body)
		wantTruef(t, slices.Contains(out.Lost[f.ent], moving), "lost row not listed: %s", body)
	})
}

func TestLiveRefusesCrossSiteWrites(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, _ *sql.DB, _ Dialect) {
		n1 := f.create("u1", "a", "one")
		action := livehub.MutationPath(f.ent+"set") + "?" + url.Values{"e": {f.ent}, "id": {n1}, "field": {"title"}}.Encode()
		for _, h := range [][2]string{{"Sec-Fetch-Site", "cross-site"}, {"Origin", "https://evil.example"}} {
			wantStatus(t, f.sendReq("u1", http.MethodPost, action, "value=pwned", withHeader("Content-Type", "application/x-www-form-urlencoded"), withHeader(h[0], h[1])), http.StatusForbidden)
			wantStatus(t, f.sendReq("u1", http.MethodPost, livehub.SyncPath, `{}`, withHeader(h[0], h[1])), http.StatusForbidden)
		}
		wantAnyEq(t, f.rowTitle("u1", n1), "one")
	})
}

func TestLiveRefusedSyncReadsNothing(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, db *sql.DB, _ Dialect) {
		nums := f.intKeyedEntity(t, db)
		secret := f.create("u2", "a", "CANARY-u2")
		c := f.open("u1", "a")
		junk := make(map[string]string, filter.MaxINListEntries+1)
		for i := range filter.MaxINListEntries + 1 {
			junk[strconv.Itoa(i)] = ""
		}
		for name, tc := range map[string]struct {
			held map[string]string
			want int
		}{
			"more ids than an IN list takes": {junk, http.StatusRequestEntityTooLarge},
			"an id the key cannot hold":      {map[string]string{"x1": ""}, http.StatusOK},
		} {
			rec := f.postJSON("u1", livehub.SyncPath, map[string]any{"recs": map[string]map[string]string{f.ent: {secret: ""}, nums: tc.held}, "fields": map[string][]string{f.ent: {"title"}, nums: {"title"}}}, nil)
			checkStatus(t, rec, tc.want)
			var lost struct{ Lost map[string][]string }
			checkFalsef(t, rec.Code == http.StatusOK && (json.Unmarshal(rec.Body.Bytes(), &lost) != nil || len(lost.Lost[nums]) != 1 || len(lost.Lost[f.ent]) != 1), "%s: %s", name, rec.Body)
			assertNoCanary(t, name, rec.Body.String())
		}
		f.update("u2", secret, "CANARY-y")
		assertBumpsHideRecord(t, c, secret)
	})
}

func assertBumpsHideRecord(t *testing.T, c *liveConn, secret string) {
	for _, b := range c.snapshotBumps() {
		for _, tag := range b.Tags {
			wantFalsef(t, strings.Contains(tag, secret) || strings.Contains(tag, "CANARY"), "bump tag spells record: %+v", b)
		}
		wantTruef(t, b.Patch == nil, "record write carried patch: %+v", b)
	}
}

func (f *liveFixture) intKeyedEntity(t *testing.T, db *sql.DB) string {
	t.Helper()
	nums := "zzlivenums" + strconv.Itoa(int(liveSeq.Add(1)))
	f.app.Entity(nums, entity.EntityConfig{Table: nums, PrimaryKey: []string{"n"}, Fields: []schema.Field{{Name: "n", Type: schema.Int}, {Name: "title", Type: schema.String}}})
	mustAutoMigrate(t, db, f.app)
	f.app.Live().Field(nums, "title", func(context.Context, map[string]any) render.HTML { return "" })
	return nums
}

func (f *liveFixture) update(uid, id, title string) {
	f.t.Helper()
	must(f.t, err2(f.ch.UpdateOne(liveAs(uid), id, map[string]any{"title": title})))
}

type liveUser struct{ id string }

func (u *liveUser) GetID() string    { return u.id }
func (u *liveUser) GetEmail() string { return u.id + "@example.test" }

func liveAs(uid string) context.Context { return handler.SetUser(context.Background(), &liveUser{uid}) }

type liveConn struct {
	mu     sync.Mutex
	bumps  []liveseam.Bump
	checks int
}

func (*liveConn) Join(map[string]uint64)          {}
func (*liveConn) Clear([]string)                  {}
func (*liveConn) Reset()                          {}
func (c *liveConn) Bump(b liveseam.Bump)          { c.mu.Lock(); c.bumps = append(c.bumps, b); c.mu.Unlock() }
func (c *liveConn) Check([]string, liveseam.Then) { c.mu.Lock(); c.checks++; c.mu.Unlock() }
func (c *liveConn) snapshotBumps() []liveseam.Bump {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.bumps)
}
func (c *liveConn) take() []string {
	out := c.drainUnique(func(b liveseam.Bump) string { return b.Addr })
	sort.Strings(out)
	return out
}
func (c *liveConn) commits() []string {
	return c.drainUnique(func(b liveseam.Bump) string { return b.Commit })
}

func (c *liveConn) drainUnique(field func(liveseam.Bump) string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, b := range c.bumps {
		if v := field(b); !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	c.bumps = nil
	return out
}

var liveSeq atomic.Int64

type liveFixture struct {
	t        *testing.T
	app      *App
	ent      string
	ch       *crud.CrudHandler
	group    *live.Channel
	board    *live.Region
	title    *live.Field
	set      *live.Mutation
	conflict *live.Mutation
}

func newLiveFixture(t *testing.T, db *sql.DB) *liveFixture {
	t.Helper()
	ownertest.Install[*liveUser](t)
	ent := fmt.Sprintf("livenotes%d", liveSeq.Add(1))
	a := NewApp(WithDB(db), WithSecret(strings.Repeat("k", 32)), WithConfig(AppConfig{Name: ent}))
	a.Entity(ent, entity.EntityConfig{
		Table:  ent,
		Scope:  &entity.ScopeConfig{OwnerField: "owner_id"},
		Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "grp", Type: schema.String}, {Name: "owner_id", Type: schema.String}, {Name: "version", Type: schema.Int}},
	})
	mustAutoMigrate(t, db, a)
	a.Mount(uihost.New(app.NewApp(ent)))
	ch, err := a.CrudHandler(ent)
	must(t, err)
	f := &liveFixture{t: t, app: a, ent: ent, ch: ch}
	f.title = a.Live().Field(ent, "title", func(_ context.Context, row map[string]any) render.HTML {
		return render.HTML(html.EscapeString(fmt.Sprint(row["title"])))
	})
	f.group = a.Live().Channel(ent+"/{grp}", func(ctx context.Context, _ live.Params) (live.Audience, error) {
		if _, ok := handler.GetUser(ctx); !ok {
			return live.Deny, nil
		}
		return "member", nil
	}).From(ent, "grp")
	f.board = a.Live().Region(ent+"board", f.renderBoard, f.group)
	f.set = f.title.Mutation(ent+"set", f.setField)
	f.conflict = f.title.Mutation(ent+"conflict", func(context.Context, live.Change) error { return live.ErrConflict })
	return f
}

func (f *liveFixture) renderBoard(ctx context.Context, p live.Params) (render.HTML, error) {
	rows, err := f.ch.ListAll(crud.WithReadHooks(ctx), crud.ListOptions{})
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
}

func (f *liveFixture) setField(ctx context.Context, c live.Change) error {
	row, err := f.ch.GetOne(ctx, c.ID, nil)
	if err != nil {
		return err
	}
	if c.Version != "" && f.app.Live().Version(f.ent, row) != c.Version {
		return live.ErrConflict
	}
	return err2(f.ch.UpdateOne(ctx, c.ID, map[string]any{c.Field: c.Value}))
}

func (f *liveFixture) create(uid, grp, title string) string {
	f.t.Helper()
	row, err := f.ch.CreateOne(liveAs(uid), map[string]any{"grp": grp, "title": title})
	must(f.t, err)
	return fmt.Sprint(row["id"])
}

func (f *liveFixture) rowTitle(uid, id string) any {
	row, _ := f.ch.GetOne(liveAs(uid), id, nil)
	return row["title"]
}

func (f *liveFixture) option(uid, id string, m *live.Mutation, val string) map[string]string {
	row, _ := f.ch.GetOne(liveAs(uid), id, nil)
	return f.title.Option(liveAs(uid), row, m, val)
}

func (f *liveFixture) addr(grp string) string { return f.ent + "/" + grp }

func (f *liveFixture) open(uid string, grps ...string) *liveConn {
	f.t.Helper()
	addrs := make([]string, len(grps))
	for i, g := range grps {
		addrs[i] = f.addr(g)
	}
	c := &liveConn{}
	conn, _ := f.app.live.hub.Admit(liveAs(uid), url.Values{livehub.JoinParam: {livehub.EncodeJoin(addrs)}}, c)
	f.t.Cleanup(conn.Close)
	return c
}

var liveDescRe = regexp.MustCompile(`data-cui-live="([^"]+)"[^>]* data-cui-live-tag="([^"]+)"`)

func (f *liveFixture) desc(uid, grp string) (string, string) {
	f.t.Helper()
	out := f.board.Render(liveAs(uid), live.Params{"grp": grp})
	m := liveDescRe.FindStringSubmatch(string(out))
	wantFalsef(f.t, m == nil, "region markup carries no descriptor: %s", out)
	return m[1], m[2]
}

func (f *liveFixture) sendReq(uid, method, path string, body any, opts ...reqOpt) *httptest.ResponseRecorder {
	f.t.Helper()
	opts = append(opts, withCtx(func(ctx context.Context) context.Context { return handler.SetUser(ctx, &liveUser{uid}) }))
	return serveReq(f.t, f.app.router, method, path, body, opts...)
}

func (f *liveFixture) postJSON(uid, path string, body any, header map[string]string) *httptest.ResponseRecorder {
	var opts []reqOpt
	for k, v := range header {
		opts = append(opts, withHeader(k, v))
	}
	return f.sendReq(uid, http.MethodPost, path, body, opts...)
}

type liveSyncOut struct {
	Regions map[string]struct {
		Tag  string `json:"tag"`
		HTML string `json:"html"`
	} `json:"regions"`
	Gone []int `json:"gone"`
	Recs map[string]map[string]struct {
		V string            `json:"v"`
		F map[string]string `json:"f"`
	} `json:"recs"`
	Lost map[string][]string `json:"lost"`
}

func (f *liveFixture) sync(uid string, body map[string]any) (liveSyncOut, string) {
	f.t.Helper()
	rec := f.postJSON(uid, livehub.SyncPath, body, nil)
	wantStatus(f.t, rec, http.StatusOK)
	return decodeJSON[liveSyncOut](f.t, rec), rec.Body.String()
}

func (f *liveFixture) version(uid, id string) string {
	f.t.Helper()
	row, err := f.ch.GetOne(liveAs(uid), id, nil)
	must(f.t, err)
	return f.app.Live().Version(f.ent, row)
}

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
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, _ *sql.DB, _ Dialect) {
		n1 := f.create("u1", "a", "one")
		c := f.open("u1", "a", "b")
		d, tag := f.desc("u1", "a")
		req := map[string]any{"regions": []map[string]any{{"i": 1, "d": d, "tag": tag}}, "recs": map[string]map[string]string{f.ent: {n1: "old"}}, "fields": map[string][]string{f.ent: {"title"}}}
		out, _ := f.sync("u1", req)
		wantEq(t, len(out.Regions), 0)
		wantEq(t, out.Recs[f.ent][n1].F["title"], "one")
		f.update("u1", n1, "two")
		wantTruef(t, slices.Equal(c.take(), []string{f.addr("a")}), "update did not bump group a")
		out, _ = f.sync("u1", req)
		wantContains(t, out.Regions["1"].HTML, "two")
		wantContains(t, f.postJSON("", livehub.SyncPath, req, nil).Body.String(), `"gone":[1]`)
	})
}

func (f *liveFixture) writeAroundSavepoint(t *testing.T, c *liveConn, n1, n2 string) {
	t.Helper()
	boom := errors.New("boom")
	must(t, f.app.InTx(liveAs("u1"), func(ctx context.Context, _ *sql.Tx) error {
		_ = f.app.InTx(ctx, func(ctx context.Context, _ *sql.Tx) error {
			if _, err := f.ch.UpdateOne(ctx, n1, map[string]any{"title": "y"}); err != nil {
				return err
			}
			return boom
		})
		if _, err := f.ch.UpdateOne(ctx, n2, map[string]any{"title": "z"}); err != nil {
			return err
		}
		checkEq(t, len(c.take()), 0)
		return nil
	}))
}

func TestLiveRollbackAndSavepointDropChanges(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, _ *sql.DB, _ Dialect) {
		n1, n2 := f.create("u1", "a", "one"), f.create("u1", "b", "two")
		c := f.open("u1", "a", "b")
		boom := errors.New("boom")
		err := f.app.InTx(liveAs("u1"), func(ctx context.Context, _ *sql.Tx) error {
			if _, err := f.ch.UpdateOne(ctx, n1, map[string]any{"title": "x"}); err != nil {
				return err
			}
			return boom
		})
		wantErrIs(t, err, boom)
		wantEq(t, len(c.take()), 0)
		f.writeAroundSavepoint(t, c, n1, n2)
		wantTruef(t, slices.Equal(c.take(), []string{f.addr("b")}), "savepoint commit did not bump group b")
	})
}

func TestLiveChangedRefusesATransactionWithNoQueue(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, conn *sql.DB, _ Dialect) {
		n1 := f.create("u1", "a", "one")
		c := f.open("u1", "a")
		tx, err := conn.Begin()
		must(t, err)
		boom := errors.New("boom")
		var staged error
		err = db.InSavepoint(db.WithTx(context.Background(), tx), tx, func(ctx context.Context, _ *sql.Tx) error {
			staged = f.app.Live().Changed(ctx, f.ent, n1, map[string]any{"grp": "a"})
			return boom
		})
		wantErrIs(t, err, boom)
		wantErrIs(t, staged, live.ErrNoCommitQueue)
		must(t, tx.Rollback())
		wantEq(t, len(c.take()), 0)
	})
}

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
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, _ *sql.DB, _ Dialect) {
		n1 := f.create("u1", "a", "one")
		mine, other := f.open("u1", "a"), f.open("u1", "a")
		path, v := livehub.MutationPath(f.ent+"set"), f.version("u1", n1)
		pastVersion(v)
		want := livehub.EncodeJoin([]string{f.addr("a"), f.addr("b")})
		rec, out := f.mutate(path, map[string]any{"e": f.ent, "id": n1, "field": "title", "value": "fresh", "v": v}, map[string]string{livehub.WantHeader: want})
		wantFalsef(t, rec.Code != http.StatusOK || out.Cur == nil || out.Cur.F["title"] != "fresh" || out.V == v || out.V == "" || out.Cur.V != out.V, "mutation: %d %s", rec.Code, rec.Body)
		commits := mine.commits()
		wantFalsef(t, len(commits) != 1 || !slices.Equal(other.commits(), commits), "tabs got commits %v", commits)
		wantReceipt(t, rec.Header().Get(livehub.ChangesHeader), f.addr("a"), commits[0])
		rec, out = f.mutate(path, map[string]any{"e": f.ent, "id": n1, "field": "title", "value": "late", "v": v}, nil)
		wantFalsef(t, rec.Code != http.StatusConflict || out.F["title"] != "fresh" || out.Error != "Updated elsewhere" || out.V != f.version("u1", n1), "stale write: %d %s", rec.Code, rec.Body)
		wantEq(t, rec.Header().Get(livehub.ChangesHeader), "")
	})
}

func TestLiveMutationAnswersTheHooksStatus(t *testing.T) {
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		for name, tc := range map[string]struct {
			refusal error
			want    int
			reason  string
		}{
			"plain error":               {errors.New("closed period"), http.StatusBadRequest, "<title>bad request<"},
			"its own status":            {handler.Errorf(http.StatusConflict, "closed period"), http.StatusConflict, "<title>conflict<"},
			"its own status over cause": {&handler.Error{Code: http.StatusConflict, Message: "closed period", Err: crud.ErrForbidden}, http.StatusConflict, "<title>conflict<"},
			"forbidden":                 {crud.ErrForbidden, http.StatusForbidden, "<title>forbidden<"},
			"a record it cannot read":   {fmt.Errorf("wrap: %w", sql.ErrNoRows), http.StatusBadRequest, "<title>bad request<"},
		} {
			f := newLiveFixture(t, db)
			n1 := f.create("u1", "a", "one")
			f.app.HookRegistry(f.ent).RegisterHook(BeforeUpdate, func(context.Context, any) error { return tc.refusal })
			rec, _ := f.mutate(livehub.MutationPath(f.ent+"set"), map[string]any{"e": f.ent, "id": n1, "field": "title", "value": "two"}, nil)
			checkStatus(t, rec, tc.want)
			page := f.sendReq("u1", http.MethodPost, f.option("u1", n1, f.set, "two")["formaction"], "value=two", withHeader("Content-Type", "application/x-www-form-urlencoded"))
			assertFormRefusal(t, name, page, tc.want, tc.reason, `href="/"`)
		}
	})
}

func TestLiveFormPost(t *testing.T) {
	forEachLiveFixture(t, func(t *testing.T, f *liveFixture, _ *sql.DB, _ Dialect) {
		n1 := f.create("u1", "a", "one")
		attrs := f.option("u1", n1, f.set, "by form")
		wantFalsef(t, attrs["formmethod"] != "post" || attrs["data-cui-live-html"] != "by form" || attrs["data-cui-live-m"] != f.ent+"set", "option attrs: %v", attrs)
		post := func(action, referer string) *httptest.ResponseRecorder {
			form := url.Values{attrs["name"]: {attrs["value"]}}
			return f.sendReq("u1", http.MethodPost, action, form.Encode(), withHeader("Content-Type", "application/x-www-form-urlencoded"), withHeader("Referer", referer))
		}
		rec := post(attrs["formaction"], "http://example.com/board?tab=2")
		wantStatus(t, rec, http.StatusSeeOther)
		wantEq(t, rec.Header().Get("Location"), "/board?tab=2")
		wantAnyEq(t, f.rowTitle("u1", n1), "by form")
		n2 := f.create("u1", "a", "two")
		wantEq(t, post(f.option("u1", n2, f.set, "x")["formaction"], "http://elsewhere.test/phish").Header().Get("Location"), "/")
		assertFormRefusal(t, "conflict", post(f.option("u1", n1, f.conflict, "y")["formaction"], "http://example.com/board?tab=2"), http.StatusConflict, "Updated elsewhere", `href="/board?tab=2"`)
		missing := strings.Replace(attrs["formaction"], "id="+n1, "id=no-such-record", 1)
		assertFormRefusal(t, "missing record", post(missing, "http://elsewhere.test/phish"), http.StatusNotFound, "", `href="/"`)
		raw := func(body string) *httptest.ResponseRecorder {
			return f.sendReq("u1", http.MethodPost, attrs["formaction"], body, withHeader("Content-Type", "application/x-www-form-urlencoded"), withHeader("Referer", "http://example.com/board"))
		}
		assertFormRefusal(t, "malformed body", raw("value=%zz"), http.StatusBadRequest, "", `href="/board"`)
		assertFormRefusal(t, "oversized body", raw("value="+strings.Repeat("x", livehub.MaxSyncBody)), http.StatusRequestEntityTooLarge, "", `href="/board"`)
	})
}

func assertFormRefusal(t *testing.T, name string, rec *httptest.ResponseRecorder, status int, reason, back string) {
	t.Helper()
	wantStatus(t, rec, status)
	wantEq(t, rec.Header().Get("Location"), "")
	body := rec.Body.String()
	wantFalsef(t, !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(body, reason) || !strings.Contains(body, back), "%s: page %q lacks %q or %q", name, body, reason, back)
	checkEq(t, rec.Header().Get("Cache-Control"), "no-store")
}

type stalledRelayConnector struct {
	probed           atomic.Bool
	entered, release chan struct{}
}

type sqliteProbeConn struct{}

func (sqliteProbeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not implemented") }
func (sqliteProbeConn) Close() error                        { return nil }
func (sqliteProbeConn) Begin() (driver.Tx, error)           { return nil, errors.New("not implemented") }
func (sqliteProbeConn) IsValid() bool                       { return false }
func (sqliteProbeConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "version()") {
		return nil, errors.New("no such function: version")
	}
	return nil, errors.New("connection unavailable")
}

func (c *stalledRelayConnector) Connect(context.Context) (driver.Conn, error) {
	if c.probed.CompareAndSwap(false, true) {
		return sqliteProbeConn{}, nil
	}
	if c.entered != nil {
		select {
		case c.entered <- struct{}{}:
		default:
		}
		<-c.release
	}
	return nil, errors.New("connection unavailable")
}
func (*stalledRelayConnector) Driver() driver.Driver { return nil }

type outboxShutdownCase struct {
	name             string
	expired, release bool
	want             error
}

func waitServicesReady(t *testing.T, app *App, run <-chan error) {
	t.Helper()
	select {
	case <-app.ServicesReady():
	case err := <-run:
		t.Fatalf("app did not start: %v", err)
	}
}

func runOutboxShutdownCase(t *testing.T, tc outboxShutdownCase) {
	synctest.Test(t, func(t *testing.T) {
		connector := &stalledRelayConnector{}
		db := sql.OpenDB(connector)
		defer db.Close()
		relay, err := outbox.New(db, outbox.WithoutEnsureTable())
		must(t, err)
		relay.Consume("witness", "example", func(context.Context, event.Event) error { return nil })
		release := func() {}
		if !tc.expired {
			connector.entered, connector.release = make(chan struct{}, 1), make(chan struct{})
			release = sync.OnceFunc(func() { close(connector.release) })
		}
		app := NewApp(WithRole(RoleWorker))
		app.outbox = relay
		stopped := make(chan struct{})
		app.OnStop(func() error { close(stopped); return nil })
		runCtx, cancelRun := context.WithCancel(t.Context())
		defer cancelRun()
		defer release()
		run := make(chan error, 1)
		go func() { run <- app.Run(runCtx, ServicesHost()) }()
		waitServicesReady(t, app, run)
		if !tc.expired {
			awaitClosed(t, connector.entered, time.Second, "relay never entered Connect")
		}
		const budget = time.Second
		ctx, cancel := context.WithTimeout(t.Context(), budget)
		defer cancel()
		if tc.expired {
			synctest.Wait()
			cancel()
		}
		shutdown := make(chan error, 1)
		go func() { shutdown <- app.Shutdown(ctx) }()
		synctest.Wait()
		wantFalse(t, !tc.expired && isClosed(stopped), "OnStop ran while relay was blocked before deadline")
		if tc.release {
			release()
		}
		err = awaitChan(t, shutdown, budget+time.Second, "Shutdown blocked past deadline while outbox relay was stuck")
		wantErrIs(t, err, tc.want)
		wantFalsef(t, tc.want != nil && !strings.Contains(err.Error(), "outbox relay stop abandoned"), "Shutdown error: %v", err)
		wantTrue(t, isClosed(stopped), "Shutdown skipped following OnStop hook")
		mustf(t, <-run, "Run")
	})
}

func TestShutdownJoinsOutboxRelay(t *testing.T) {
	for _, tc := range []outboxShutdownCase{
		{name: "before deadline", release: true},
		{name: "at deadline", want: context.DeadlineExceeded},
		{name: "already-expired ctx", expired: true, want: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) { runOutboxShutdownCase(t, tc) })
	}
}

func forEachOutboxApp(t *testing.T, fn func(t *testing.T, app *App, durable chan event.Event, do func(method, path, body string) *httptest.ResponseRecorder)) {
	t.Helper()
	forEachDialect(t, func(t *testing.T, db *sql.DB, _ Dialect) {
		db.SetMaxOpenConns(1)
		durable := make(chan event.Event, 16)
		witness := func(_ context.Context, e event.Event) error { durable <- e; return nil }
		app := NewApp(WithDB(db), WithOutbox(outbox.WithHandlerGrace(0)), WithoutDefaultMiddleware(),
			WithOutboxConsumer("witness", event.EntityCreated, witness),
			WithOutboxConsumer("witness", event.EntityUpdated, witness),
			WithOutboxConsumer("witness", event.EntityDeleted, witness),
		)
		app.Entity("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}.WithTimestamps(false))
		mustAutoMigrate(t, db, app)
		ctx, cancel := context.WithCancel(context.Background())
		stop := app.Outbox().StartRelay(ctx)
		t.Cleanup(func() { cancel(); stop() })
		do := func(method, path, body string) *httptest.ResponseRecorder {
			opts := []reqOpt{withCtx(func(ctx context.Context) context.Context { return handler.SetUser(ctx, struct{ ID string }{ID: "u1"}) })}
			var b any
			if body != "" {
				b, opts = body, append(opts, withJSON())
			}
			return serveReq(t, app.Router(), method, path, b, opts...)
		}
		fn(t, app, durable, do)
	})
}

func TestOutbox_CreateDeliversViaRelay(t *testing.T) {
	forEachOutboxApp(t, func(t *testing.T, app *App, durable chan event.Event, do func(string, string, string) *httptest.ResponseRecorder) {
		got := make(chan event.Event, 4)
		app.Events().On(event.EntityCreated, func(_ context.Context, e event.Event) error { got <- e; return nil })
		wantStatus(t, do(http.MethodPost, "/posts", `{"title":"hello"}`), http.StatusCreated)
		e := awaitChan(t, durable, 3*time.Second, "declared consumer never received create event")
		checkFalse(t, e.ID == "", "relayed event has no durable ID")
		data, ok := e.Data.(map[string]any)
		wantTruef(t, ok, "event data type %T", e.Data)
		checkAnyEq(t, data["entity"], "posts")
		awaitChan(t, got, 3*time.Second, "real-time bus never received create event")
		assertNoEvent(t, got, 200*time.Millisecond, "bus event delivered twice")
		waitOutboxStatus(t, app, "dispatched", 1)
	})
}

func TestOutbox_RollbackStagesNothing(t *testing.T) {
	forEachOutboxApp(t, func(t *testing.T, app *App, durable chan event.Event, do func(string, string, string) *httptest.ResponseRecorder) {
		wantStatus(t, do(http.MethodPost, "/posts", `{}`), http.StatusBadRequest)
		assertNoEvent(t, durable, 300*time.Millisecond, "rolled-back write delivered an event")
		for _, status := range []string{"pending", "dispatched"} {
			rows, err := app.Outbox().List(context.Background(), status, 10)
			mustf(t, err, "list %s", status)
			wantEq(t, len(rows), 0)
		}
	})
}

func TestOutbox_UpdateAndDeleteDeliver(t *testing.T) {
	forEachOutboxApp(t, func(t *testing.T, app *App, durable chan event.Event, do func(string, string, string) *httptest.ResponseRecorder) {
		rec := do(http.MethodPost, "/posts", `{"title":"hello"}`)
		wantStatus(t, rec, http.StatusCreated)
		created := decodeJSON[struct {
			Data struct{ ID any }
		}](t, rec)
		id := fmt.Sprintf("%v", created.Data.ID)
		if f, ok := created.Data.ID.(float64); ok {
			id = fmt.Sprintf("%d", int64(f))
		}
		wantStatus(t, do(http.MethodPut, "/posts/"+id, `{"title":"renamed"}`), http.StatusOK)
		delRec := do(http.MethodDelete, "/posts/"+id, "")
		wantTruef(t, delRec.Code == http.StatusOK || delRec.Code == http.StatusNoContent, "delete = %d: %s", delRec.Code, delRec.Body)
		want := map[string]bool{event.EntityCreated: false, event.EntityUpdated: false, event.EntityDeleted: false}
		for range 3 {
			want[awaitChan(t, durable, 3*time.Second, "missing lifecycle event on outbox consumer").Type] = true
		}
		for et, seen := range want {
			checkTruef(t, seen, "event %s never reached consumer", et)
		}
		waitOutboxStatus(t, app, "dispatched", 3)
	})
}

func TestOutbox_WithoutDBPanics(t *testing.T) { mustPanic(t, func() { NewApp(WithOutbox()) }) }

func TestOutboxConsumer_WithoutOutboxPanics(t *testing.T) {
	mustPanic(t, func() {
		NewApp(WithOutboxConsumer("email", "entity.created", func(context.Context, event.Event) error { return nil }))
	})
}

func waitOutboxStatus(t *testing.T, app *App, status string, n int) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		rows, err := app.Outbox().List(context.Background(), status, 50)
		mustf(t, err, "outbox list")
		if len(rows) == n {
			return
		}
	}
	rows, _ := app.Outbox().List(context.Background(), status, 50)
	t.Fatalf("outbox %s rows = %d, want %d", status, len(rows), n)
}

func TestProjectEventUsesTheEventsEntityVersion(t *testing.T) {
	db := sqltest.OpenMemory(t)
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	base := []schema.Field{{Name: "title", Type: schema.String}, {Name: "card", Type: schema.String}}
	app.Entity("orders", entity.EntityConfig{Table: "orders", Exposure: &entity.ExposureConfig{Public: true}, Fields: base})
	masked := []schema.Field{{Name: "title", Type: schema.String}, {Name: "card", Type: schema.String, Mask: func(context.Context, any) any { return "****" }}}
	app.GroupEntity(app.Group("/v2"), "orders", entity.EntityConfig{Table: "orders", Exposure: &entity.ExposureConfig{Public: true}, Fields: masked})
	mustAutoMigrate(t, db, app)
	got := make(chan event.Event, 4)
	app.Events().Subscribe(event.EntityCreated, func(_ context.Context, ev event.Event) error { got <- ev; return nil })
	wantStatus(t, serveReq(t, app.Router(), http.MethodPost, "/v2/orders", `{"title":"t","card":"4111111111111111"}`, withJSON()), http.StatusCreated)
	ev := awaitChan(t, got, 3*time.Second, "no created event")
	data := ev.Data.(map[string]any)
	wantAnyEq(t, data[event.DataKeyVersion], "/v2")
	viewed, ok := app.ProjectEvent(context.Background(), ev)
	wantTrue(t, ok, "projection refused public record")
	checkAnyEq(t, viewed.Data.(map[string]any)["record"].(map[string]any)["card"], "****")
	other := maps.Clone(data)
	other[event.DataKeyVersion] = "/v9"
	_, ok = app.ProjectEvent(context.Background(), event.Event{Type: ev.Type, Data: other})
	checkFalse(t, ok, "unregistered version /v9 projected")
	unversioned := maps.Clone(data)
	delete(unversioned, event.DataKeyVersion)
	app2 := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app2.GroupEntity(app2.Group("/v2"), "orders", entity.EntityConfig{Table: "orders", Exposure: &entity.ExposureConfig{Public: true}, Fields: masked})
	_, ok = app2.ProjectEvent(context.Background(), event.Event{Type: ev.Type, Data: unversioned})
	checkFalse(t, ok, "unversioned event projected through versioned-only registration")
}

func TestProjectEventRefusesAnEntityWithNoReadRoute(t *testing.T) {
	db := sqltest.OpenMemory(t)
	fields := []schema.Field{{Name: "title", Type: schema.String}}
	ev := func(name string) event.Event {
		return event.Event{Type: event.EntityCreated, Data: map[string]any{event.DataKeyEntity: name, "record": map[string]any{"id": "1", "title": "internal"}}}
	}
	app := NewApp(WithDB(db), WithoutDefaultMiddleware())
	app.Entity("ledger", entity.EntityConfig{Table: "ledger", Fields: fields, Exposure: &entity.ExposureConfig{Public: true, CRUD: new(false)}})
	app.Entity("notes", entity.EntityConfig{Table: "notes", Fields: fields, Exposure: &entity.ExposureConfig{Public: true}})
	_, ok := app.ProjectEvent(context.Background(), ev("ledger"))
	checkFalse(t, ok, "CRUD-off entity projected")
	_, ok = app.ProjectEvent(context.Background(), ev("notes"))
	checkTrue(t, ok, "public entity with routes refused")
	_, ok = app.ProjectEvent(access.WithHeldScopes(context.Background(), nil), ev("notes"))
	checkFalse(t, ok, "token with no scopes shown public record")
	noDB := NewApp(WithoutDefaultMiddleware())
	noDB.Entity("notes", entity.EntityConfig{Table: "notes", Fields: fields, Exposure: &entity.ExposureConfig{Public: true}})
	_, ok = noDB.ProjectEvent(context.Background(), ev("notes"))
	checkFalse(t, ok, "no-DB app projected entity with no routes")
}

type blockingQueue struct {
	returned, closedFirst atomic.Bool
	panics                bool
}

func (*blockingQueue) StartBlocks() bool { return true }
func (q *blockingQueue) Start(ctx context.Context) {
	if q.panics {
		panic("start")
	}
	<-ctx.Done()
	q.returned.Store(true)
}
func (q *blockingQueue) Close() error { q.closedFirst.Store(!q.returned.Load()); return nil }

func TestAddQueueRunsABlockingStartOnItsOwnGoroutine(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	q := &blockingQueue{}
	app.AddQueue(q)
	must(t, app.runStartHooks())
	must(t, app.Shutdown(t.Context()))
	wantTrue(t, q.returned.Load(), "Start did not return before Close")
	wantFalse(t, q.closedFirst.Load(), "Close ran before Start returned")
}

func TestAddQueueContainsABlockingStartPanic(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	app.AddQueue(&blockingQueue{panics: true})
	must(t, app.runStartHooks())
	must(t, app.Shutdown(t.Context()))
}
