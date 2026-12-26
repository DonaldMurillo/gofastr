package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
)

type savedViewsEnv struct {
	*env
	store entityui.SavedViewStore
}

func newSavedViewsEnv(t *testing.T) *savedViewsEnv {
	t.Helper()
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, SavedViews: true}, nil)
	if x.b.SavedViews() == nil {
		t.Fatal("SavedViews nil")
	}
	return &savedViewsEnv{env: x, store: x.b.SavedViews()}
}

func ownerCtx(id, ten string) context.Context {
	ctx := context.Background()
	if id != "" {
		ctx = handler.SetUser(ctx, roleUser{id: id})
	}
	if ten != "" {
		ctx = tenant.SetTenantID(ctx, ten)
	}
	return ctx
}

func mustCreateView(t *testing.T, ctx context.Context, s entityui.SavedViewStore, name string) entityui.SavedView {
	t.Helper()
	v, err := s.Create(ctx, entityui.SavedView{Entity: "posts", Name: name, Filter: "status = published"})
	mustNoErr(t, err)
	return v
}

func TestSavedViewsOwnerIsolation(t *testing.T) {
	x := newSavedViewsEnv(t)
	mine, other := mustCreateView(t, ownerCtx("u1", ""), x.store, "Mine"), mustCreateView(t, ownerCtx("u2", ""), x.store, "Theirs")
	u1 := ownerCtx("u1", "")
	views, err := x.store.List(u1, "posts")
	mustNoErr(t, err)
	for _, v := range views {
		if v.ID == other.ID {
			t.Fatal("SECURITY: u1 listed u2's view")
		}
	}
	if _, err := x.store.Get(u1, "posts", other.ID); !errors.Is(err, entityui.ErrSavedViewNotFound) {
		t.Fatalf("SECURITY: u1 Get u2's view = %v", err)
	}
	if err := x.store.Delete(u1, "posts", other.ID); !errors.Is(err, entityui.ErrSavedViewNotFound) {
		t.Fatalf("SECURITY: u1 Delete u2's view = %v", err)
	}
	_, err = x.store.Get(ownerCtx("u2", ""), "posts", other.ID)
	mustNoErr(t, err)
	_, err = x.store.Get(u1, "posts", mine.ID)
	mustNoErr(t, err)
}

func TestSavedViewsTenantIsolation(t *testing.T) {
	x := newSavedViewsEnv(t)
	home := mustCreateView(t, ownerCtx("u1", "t1"), x.store, "Home")
	peer := ownerCtx("u1", "t2")
	views, err := x.store.List(peer, "posts")
	mustNoErr(t, err)
	if len(views) != 0 {
		t.Fatalf("SECURITY: t2 listed t1's views")
	}
	if _, err := x.store.Get(peer, "posts", home.ID); !errors.Is(err, entityui.ErrSavedViewNotFound) {
		t.Fatalf("SECURITY: t2 read t1's view: %v", err)
	}
	if err := x.store.Delete(peer, "posts", home.ID); !errors.Is(err, entityui.ErrSavedViewNotFound) {
		t.Fatalf("SECURITY: t2 deleted t1's view: %v", err)
	}
	_, err = x.store.Get(ownerCtx("u1", "t1"), "posts", home.ID)
	mustNoErr(t, err)
}

func TestSavedViewsRefuseNoUser(t *testing.T) {
	x := newSavedViewsEnv(t)
	ctx := context.Background()
	if _, err := x.store.List(ctx, "posts"); err == nil {
		t.Error("SECURITY: List ran without user")
	}
	if _, err := x.store.Get(ctx, "posts", "any"); err == nil {
		t.Error("SECURITY: Get ran without user")
	}
	if _, err := x.store.Create(ctx, entityui.SavedView{Entity: "posts", Name: "X"}); err == nil {
		t.Error("SECURITY: Create ran without user")
	}
	if err := x.store.Delete(ctx, "posts", "any"); err == nil {
		t.Error("SECURITY: Delete ran without user")
	}
}

func TestSavedViewsCapPerOwnerEntity(t *testing.T) {
	x := newSavedViewsEnv(t)
	ctx := ownerCtx("u1", "")
	for i := range entityui.SavedViewCap {
		mustCreateView(t, ctx, x.store, "view-"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	if _, err := x.store.Create(ctx, entityui.SavedView{Entity: "posts", Name: "one too many"}); !errors.Is(err, entityui.ErrSavedViewCap) {
		t.Fatalf("over-cap = %v", err)
	}
	_, err := x.store.Create(ownerCtx("u2", ""), entityui.SavedView{Entity: "posts", Name: "fine"})
	mustNoErr(t, err)
}

func TestSavedViewsContractLimits(t *testing.T) {
	x := newSavedViewsEnv(t)
	ctx := ownerCtx("u1", "")
	mustCreateView(t, ctx, x.store, "Mine")
	cols := make([]string, entityui.SavedViewColumnsMax+1)
	for i := range cols {
		cols[i] = "c"
	}
	for _, tc := range []struct {
		v    entityui.SavedView
		want error
	}{
		{entityui.SavedView{Entity: "posts", Name: "  "}, entityui.ErrSavedViewBlank},
		{entityui.SavedView{Entity: "posts", Name: "Mine"}, entityui.ErrSavedViewExists},
		{entityui.SavedView{Entity: "posts", Name: strings.Repeat("n", entityui.SavedViewNameMax+1)}, entityui.ErrSavedViewTooLong},
		{entityui.SavedView{Entity: "posts", Name: "ok", Filter: strings.Repeat("f", entityui.SavedViewFilterMax+1)}, entityui.ErrSavedViewTooLong},
		{entityui.SavedView{Entity: "posts", Name: "ok", Columns: cols}, entityui.ErrSavedViewTooLong},
	} {
		if _, err := x.store.Create(ctx, tc.v); !errors.Is(err, tc.want) {
			t.Fatalf("Create(%+v) = %v, want %v", tc.v, err, tc.want)
		}
	}
	_, err := x.store.Create(ctx, entityui.SavedView{Entity: "notes", Name: "Mine"})
	mustNoErr(t, err)
}

func TestSavedViewsRoundTrip(t *testing.T) {
	x := newSavedViewsEnv(t)
	ctx := ownerCtx("u1", "")
	odd := "mine'; DROP TABLE admin_saved_views; --"
	v, err := x.store.Create(ctx, entityui.SavedView{Entity: "posts", Name: odd, Filter: "title ~ 'x'", Columns: []string{"status", "title"}})
	mustNoErr(t, err)
	got, err := x.store.Get(ctx, "posts", v.ID)
	mustNoErr(t, err)
	if got.Name != odd || got.Filter != "title ~ 'x'" || strings.Join(got.Columns, ",") != "status,title" {
		t.Fatalf("round-trip = %+v", got)
	}
	var one int
	mustNoErr(t, x.db.QueryRow(`SELECT 1 FROM admin_saved_views WHERE name = ?`, odd).Scan(&one))
	mustCreateView(t, ctx, x.store, "aaa")
	views, err := x.store.List(ctx, "posts")
	mustNoErr(t, err)
	if len(views) != 2 || views[0].Name != "aaa" {
		t.Fatalf("List order = %v", views)
	}
	mustNoErr(t, x.store.Delete(ctx, "posts", v.ID))
	if _, err := x.store.Get(ctx, "posts", v.ID); !errors.Is(err, entityui.ErrSavedViewNotFound) {
		t.Fatalf("deleted view = %v", err)
	}
	plain := mustCreateView(t, ctx, x.store, "plain")
	if got, err := x.store.Get(ctx, "posts", plain.ID); err != nil || len(got.Columns) != 0 {
		t.Fatalf("no-columns = %+v %v", got, err)
	}
}

func TestSavedViewsRefuseAUserWithNoID(t *testing.T) {
	x := newSavedViewsEnv(t)
	if _, err := x.store.Create(handler.SetUser(context.Background(), roleUser{id: "", roles: []string{"admin"}}), entityui.SavedView{Entity: "posts", Name: "X"}); err == nil {
		t.Error("SECURITY: Create ran for idless user")
	}
}

func TestSavedViewLockKeysDoNotAlias(t *testing.T) {
	if savedViewLockKey("t", "a:b", "c", "posts") == savedViewLockKey("t", "a", "b:c", "posts") {
		t.Error("advisory lock keys alias")
	}
}

func TestEraseRemovesSavedViews(t *testing.T) {
	x := newSavedViewsEnv(t)
	mustCreateView(t, ownerCtx("u1", ""), x.store, "Mine")
	mustCreateView(t, ownerCtx("u1", "t1"), x.store, "Tenant copy")
	mustCreateView(t, ownerCtx("u2", ""), x.store, "Theirs")
	count := func(owner string) int {
		var n int
		mustNoErr(t, x.db.QueryRow(`SELECT COUNT(*) FROM admin_saved_views WHERE owner = ?`, owner).Scan(&n))
		return n
	}
	ctx, dir := context.Background(), t.TempDir()
	mustNoErr(t, x.app.ExportData(ctx, dir))
	_, err := os.Stat(filepath.Join(dir, "admin_saved_views.ndjson"))
	mustNoErr(t, err)
	_, err = x.app.EraseUserData(ctx, "u1")
	mustNoErr(t, err)
	if count("u1") != 0 || count("u2") != 1 {
		t.Errorf("counts u1=%d u2=%d", count("u1"), count("u2"))
	}
}

func TestSavedViewsCapHoldsUnderConcurrency(t *testing.T) {
	db := pgtest.DB(t)
	db.SetMaxOpenConns(32)
	store, err := newSavedViews(context.Background(), db, "admin_saved_views")
	mustNoErr(t, err)
	ctx := ownerCtx("u1", "t1")
	for i := range entityui.SavedViewCap - 1 {
		mustCreateView(t, ctx, store, fmt.Sprintf("seed-%02d", i))
	}
	db.SetMaxIdleConns(32)
	conns := make([]*sql.Conn, 24)
	for i := range conns {
		conns[i], err = db.Conn(context.Background())
		mustNoErr(t, err)
	}
	for _, c := range conns {
		_ = c.Close()
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _ = store.Create(ctx, entityui.SavedView{Entity: "posts", Name: fmt.Sprintf("race-%02d", i)})
		}()
	}
	close(start)
	wg.Wait()
	views, err := store.List(ctx, "posts")
	mustNoErr(t, err)
	if len(views) != entityui.SavedViewCap {
		t.Fatalf("SECURITY: %d views, want %d", len(views), entityui.SavedViewCap)
	}
}
