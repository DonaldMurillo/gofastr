package protocol_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func callRecovered(fn func() protocol.Result) (res protocol.Result, panicked any) {
	defer func() { panicked = recover() }()
	return fn(), nil
}

func addRouteRecovered(t *testing.T, tools *protocol.Tools, method, path string) (protocol.Result, any) {
	t.Helper()
	return callRecovered(func() protocol.Result {
		return tools.AddRoute(context.Background(), protocol.AddRouteArgs{Route: &world.Route{Method: method, Path: path}})
	})
}

func addEntityRecovered(t *testing.T, tools *protocol.Tools, ent *world.Entity) (protocol.Result, any) {
	t.Helper()
	return callRecovered(func() protocol.Result {
		return tools.AddEntity(context.Background(), protocol.AddEntityArgs{Entity: ent})
	})
}

func addPageRecovered(t *testing.T, tools *protocol.Tools, path string) (protocol.Result, any) {
	t.Helper()
	return callRecovered(func() protocol.Result {
		return tools.AddPage(context.Background(), protocol.AddPageArgs{Page: &world.Page{Path: path, Tree: world.Node{Kind: "div"}}})
	})
}

func simpleEntity(name string) *world.Entity {
	return &world.Entity{Name: name, Fields: []world.Field{{Name: "title", Type: "string"}}}
}

func TestAddRouteRejectsMuxPoisonPatterns(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		needsEntity        bool
	}{
		{"lowercase method", "get", "/lower", false},
		{"path without leading slash", "GET", "posts", false},
		{"malformed wildcard", "GET", "/x/{oops", false},
		{"conflicts with kiln openapi registration", "GET", "/openapi.json", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := newTools(t)
			if tc.needsEntity {
				if er, p := addEntityRecovered(t, tools, simpleEntity("posts")); p != nil || !er.OK {
					t.Fatalf("baseline AddEntity: panicked=%v res=%+v", p, er)
				}
			}
			res, panicked := addRouteRecovered(t, tools, tc.method, tc.path)
			if panicked != nil || res.OK || len(tools.Live().Session().World.Routes) != 0 {
				t.Errorf("SECURITY: add_route(%s %s) panicked=%v ok=%v routes=%d", tc.method, tc.path, panicked, res.OK, len(tools.Live().Session().World.Routes))
			}
			if follow, fp := addEntityRecovered(t, tools, simpleEntity("comments")); fp != nil || !follow.OK {
				t.Errorf("SECURITY: world wedged after rejected add_route: panicked=%v res=%+v", fp, follow)
			}
		})
	}
}

func TestAddPageRejectsScreenPoisonPaths(t *testing.T) {
	for _, tc := range []struct{ name, path string }{
		{"dynamic path without SetParams", "/users/{id}"},
		{"catch-all not final", "/docs/{path...}/edit"},
		{"unknown constraint", "/x/{v:string}"},
		{"malformed catch-all constraint", "/x/{p...:int}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := newTools(t)
			res, panicked := addPageRecovered(t, tools, tc.path)
			_, stuck := tools.Live().Session().World.Pages[tc.path]
			if panicked != nil || res.OK || stuck {
				t.Errorf("SECURITY: add_page(%s) panicked=%v ok=%v stuck=%v", tc.path, panicked, res.OK, stuck)
			}
			if follow, fp := addEntityRecovered(t, tools, simpleEntity("comments")); fp != nil || !follow.OK {
				t.Errorf("SECURITY: world wedged after rejected add_page: panicked=%v res=%+v", fp, follow)
			}
		})
	}
}

func TestAddPageRejectsEntityMountCollisions(t *testing.T) {
	for _, tc := range []struct {
		name     string
		entity   *world.Entity
		pagePath string
	}{
		{"default table under api prefix", simpleEntity("posts"), "/api/posts"},
		{"table override", &world.Entity{Name: "stuff", Table: "clashes", Fields: []world.Field{{Name: "title", Type: "string"}}}, "/api/clashes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := newTools(t)
			if base, p := addEntityRecovered(t, tools, tc.entity); p != nil || !base.OK {
				t.Fatalf("baseline AddEntity: panicked=%v res=%+v", p, base)
			}
			res, panicked := addPageRecovered(t, tools, tc.pagePath)
			_, stuck := tools.Live().Session().World.Pages[tc.pagePath]
			if panicked != nil || res.OK || stuck {
				t.Errorf("SECURITY: add_page(%s) collided with %q: panicked=%v ok=%v stuck=%v", tc.pagePath, tc.entity.Name, panicked, res.OK, stuck)
			}
			if follow, fp := addPageRecovered(t, tools, "/later"); fp != nil || !follow.OK {
				t.Errorf("SECURITY: world wedged after rejected collision: panicked=%v res=%+v", fp, follow)
			}
		})
	}
}

func TestWorldGetSelectorsFailClosed(t *testing.T) {
	tools := newTools(t)
	if res, p := addEntityRecovered(t, tools, simpleEntity("posts")); p != nil || !res.OK {
		t.Fatalf("baseline AddEntity: panicked=%v res=%+v", p, res)
	}
	for _, path := range []string{"entities.nonexistent", "entities.", "pages./../etc", "entities.posts.title", "./entities.posts", "_world", "world", "_plans.extra", "*"} {
		res, panicked := callRecovered(func() protocol.Result {
			return tools.WorldGet(context.Background(), protocol.WorldGetArgs{Path: path})
		})
		if panicked != nil || res.OK {
			t.Errorf("SECURITY: world_get(%q) panicked=%v ok=%v", path, panicked, res.OK)
		}
	}
	for _, okPath := range []string{"entities.posts", ""} {
		if res := tools.WorldGet(context.Background(), protocol.WorldGetArgs{Path: okPath}); !res.OK {
			t.Errorf("world_get(%q) failed: %+v", okPath, res)
		}
	}
}

func TestKilnToolsConcurrentUse(t *testing.T) {
	tools := newTools(t)
	ctx := context.Background()
	const n = 300
	var wg sync.WaitGroup
	var addErrs, getErrs int
	var mu sync.Mutex
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range n {
			if res := tools.AddPage(ctx, protocol.AddPageArgs{Page: &world.Page{Path: fmt.Sprintf("/p%d", i), Tree: world.Node{Kind: "div"}}}); !res.OK {
				mu.Lock()
				addErrs++
				mu.Unlock()
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := range n {
			if res := tools.WorldGet(ctx, protocol.WorldGetArgs{Path: fmt.Sprintf("pages./p%d", i%50)}); !res.OK && res.Kind != "not_found" {
				mu.Lock()
				getErrs++
				mu.Unlock()
			}
		}
	}()
	wg.Wait()
	if addErrs > 0 || getErrs > 0 {
		t.Fatalf("concurrent errors: add=%d get=%d", addErrs, getErrs)
	}
}

type gatedJournal struct {
	journal.Journal
	mu        sync.Mutex
	held      bool
	entered   chan struct{}
	release   chan struct{}
	truncDone chan struct{}
}

func newGatedJournal(inner journal.Journal) *gatedJournal {
	return &gatedJournal{Journal: inner, entered: make(chan struct{}), release: make(chan struct{}), truncDone: make(chan struct{}, 1)}
}

func (g *gatedJournal) hold() { g.mu.Lock(); g.held = true; g.mu.Unlock() }

func (g *gatedJournal) Append(e journal.Entry) (int, error) {
	g.mu.Lock()
	held := g.held
	g.mu.Unlock()
	if held {
		g.entered <- struct{}{}
		<-g.release
	}
	return g.Journal.Append(e)
}

func (g *gatedJournal) TruncateAfter(n int) error {
	err := g.Journal.TruncateAfter(n)
	select {
	case g.truncDone <- struct{}{}:
	default:
	}
	return err
}

func waitRecv(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("setup broken: %s never fired", what)
	}
}

func runSerializedGatedOp(t *testing.T, dbName string, seeds []string, opName string, op func(*protocol.Tools, context.Context) protocol.Result) (*protocol.Tools, *gatedJournal, bool) {
	t.Helper()
	d, cleanup, err := db.EphemeralSQLite(dbName)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	gated := newGatedJournal(journal.NewMemory())
	l, err := live.New(gated, func() *framework.App { return framework.NewApp(framework.WithDB(d)) })
	if err != nil {
		t.Fatal(err)
	}
	tools := protocol.New(l)
	ctx := context.Background()
	for _, name := range seeds {
		if res := tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: simpleEntity(name)}); !res.OK {
			t.Fatalf("seed add_entity %s: %+v", name, res)
		}
	}
	gated.hold()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if res := tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: simpleEntity("racer")}); !res.OK {
			t.Errorf("racer add_entity: %+v", res)
		}
	}()
	waitRecv(t, gated.entered, "racer Append")
	opDone := make(chan struct{})
	go func() {
		defer wg.Done()
		defer close(opDone)
		if res := op(tools, ctx); !res.OK {
			t.Errorf("%s: %+v", opName, res)
		}
	}()
	select {
	case <-opDone:
		t.Errorf("SECURITY: [kiln-undo-reset-outside-funnel] %s returned while Apply was parked under Live mutex", opName)
		close(gated.release)
		wg.Wait()
		return tools, gated, false
	case <-time.After(300 * time.Millisecond):
	}
	close(gated.release)
	wg.Wait()
	waitRecv(t, opDone, opName+" completion")
	return tools, gated, true
}

func TestResetSessionSerializesApply(t *testing.T) {
	tools, gated, ok := runSerializedGatedOp(t, "kiln-reset-serial", []string{"posts"}, "ResetSession", func(tl *protocol.Tools, ctx context.Context) protocol.Result {
		return tl.ResetSession(ctx, protocol.ResetSessionArgs{})
	})
	if !ok {
		return
	}
	if n, err := gated.Len(); err != nil || n != 0 {
		t.Errorf("SECURITY: ResetSession left %d entries (err=%v)", n, err)
	}
	var racerSurvived bool
	tools.Live().ReadSession(func(sess *journal.Session) { _, racerSurvived = sess.World.Entities["racer"] })
	if racerSurvived {
		t.Error("SECURITY: racer survived reset_session")
	}
}

func TestUndoSerializesApply(t *testing.T) {
	tools, gated, ok := runSerializedGatedOp(t, "kiln-undo-serial", []string{"alpha", "beta"}, "Undo", func(tl *protocol.Tools, ctx context.Context) protocol.Result {
		return tl.Undo(ctx, protocol.UndoArgs{})
	})
	if !ok {
		return
	}
	entries, err := gated.Read()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Kind != journal.KindWorldEdit || e.Op != journal.OpAddEntity {
			continue
		}
		var p journal.AddEntityPayload
		if err := e.Decode(&p); err != nil {
			t.Fatal(err)
		}
		if p.Entity != nil && p.Entity.Name == "racer" {
			t.Errorf("SECURITY: racer entry survived Undo")
		}
	}
	if _, ok := tools.Live().Session().World.Entities["racer"]; ok {
		t.Error("SECURITY: racer entity survived Undo")
	}
}

func TestUpdateEntityPlanGate(t *testing.T) {
	tools := newTools(t)
	ctx := context.Background()
	if res := tools.AddEntity(ctx, protocol.AddEntityArgs{Entity: &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}, {Name: "body", Type: "text"}}}}); !res.OK {
		t.Fatalf("add_entity: %+v", res)
	}
	if res := tools.UpdateEntity(ctx, protocol.UpdateEntityArgs{Entity: simpleEntity("posts")}); res.OK || res.Kind != "needs_plan" {
		t.Errorf("SECURITY: ungated update_entity = %+v, want needs_plan", res)
	}
	got := tools.WorldGet(ctx, protocol.WorldGetArgs{Path: "entities.posts"})
	if !got.OK {
		t.Fatalf("world_get: %+v", got)
	}
	if ent, ok := got.Result.(*world.Entity); !ok || len(ent.Fields) != 2 {
		t.Errorf("SECURITY: posts fields changed without plan: %+v", got.Result)
	}
}
