package localfirst

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// jobs is an entity each of whose gates asks for a permission.
func jobs(more func(app *framework.App)) variant {
	return variant{names: []string{"jobs"}, more: func(app *framework.App, browser bool) {
		app.Entity("jobs", framework.EntityConfig{
			Fields: []schema.Field{{Name: "title", Type: schema.String}, states("open", "closed")},
			States: &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{{Key: "close", From: []string{"open"}, To: "closed", Permission: "jobs:close"}}},
			Exposure: &framework.ExposureConfig{Access: framework.AccessControl{Read: "jobs:read", Create: "jobs:create", Update: "jobs:update", Delete: "jobs:delete"},
				ReadScope: &entity.ReadScopeConfig{Unrestricted: "jobs:all", Filter: []entity.RowPredicate{{Field: "status", Value: "nothing"}}}},
		})
		if !browser {
			more(app)
		}
	}}
}

// A change is made in a transaction, and a database with one connection has no
// other for a Decider that looks its answer up.
func TestDeciderThatReadsTheDatabaseHoldsNoSyncUp(t *testing.T) {
	t.Parallel()
	conn := sqliteDB(t)
	conn.SetMaxOpenConns(1)
	v := jobs(func(app *framework.App) {
		app.Use(access.DeciderMiddleware(func(ctx context.Context, _ []string, perm access.Permission, about access.Ref) access.Decision {
			if about.Type != "jobs" {
				return access.DecisionAbstain
			}
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			var n int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM jobs`).Scan(&n); err != nil {
				t.Errorf("%s of %q: %v", perm, about.ID, err)
				return access.DecisionDeny
			}
			return access.DecisionAllow
		}))
	})
	s := startServer(t, conn, v)
	register(t, s, "ana@example.com")
	b := signedIn(t, s, "ana@example.com", v)
	for _, o := range []op{
		{ID: testID(1), New: true, Set: set("title", `"one"`)}, {ID: testID(2), New: true, Set: set("title", `"two"`)},
		{ID: testID(1), Set: set("title", `"1"`, "status", `"closed"`), Moves: []move{{Key: "close", From: "open"}}}, {ID: testID(2), Delete: true},
	} {
		o.Entity = "jobs"
		if no := b.send(o); len(no) != 0 {
			t.Fatalf("%+v: %v", o, no)
		}
	}
	wantRows(t, s, "jobs", "title||' '||status", map[string]string{testID(1): "1 closed"})
}

// What is remembered is a verdict on this person and this change.
func TestSecurity_HookGetsAVerdictOfItsOwnAboutSomethingElse(t *testing.T) {
	t.Parallel()
	other, asked, got := &person{ID: "somebody else"}, atomic.Int64{}, make(chan bool, 8)
	v := jobs(func(app *framework.App) {
		app.Use(access.DeciderMiddleware(func(ctx context.Context, roles []string, may access.Permission, about access.Ref) access.Decision {
			u, _ := handler.GetUser(ctx)
			switch {
			case about.Type != "jobs":
				return access.DecisionAbstain
			case u == other, slices.Contains(roles, "guest"), tenant.GetTenantID(ctx) == "elsewhere", may == "jobs:price" && asked.Add(1) == 1:
				return access.DecisionDeny
			}
			return access.DecisionAllow
		}))
		app.HookRegistry("jobs").RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
			for _, ctx := range []context.Context{ctx, handler.SetUser(ctx, other), access.WithRoles(ctx, []string{"guest"}), tenant.SetTenantID(ctx, "elsewhere")} {
				got <- access.CanResource(ctx, "jobs:update", access.Ref{Type: "jobs", ID: testID(1)})
			}
			for range 2 {
				got <- access.CanResource(ctx, "jobs:price", access.Ref{Type: "jobs", ID: testID(1)})
			}
			return nil
		})
	})
	_, b := anaOn(t, v)
	if no := b.send(op{Entity: "jobs", ID: testID(1), New: true, Set: set("title", `"one"`)},
		op{Entity: "jobs", ID: testID(1), Set: set("title", `"1"`)}); len(no) != 0 {
		t.Fatal(no)
	}
	close(got)
	for i, want := range []bool{true, false, false, false, false, true} {
		if may := <-got; may != want {
			t.Errorf("answer %d is %v, want %v", i+1, may, want)
		}
	}
}

// A hook that shows rows by a header, a cookie or an address goes by the
// request, on the list route and in a sync.
func TestSecurity_ReadHooksGetTheRequestOfASync(t *testing.T) {
	t.Parallel()
	inside := func(r *http.Request) []hook.WhereClause {
		if r.Header.Get("X-CSRF-Token") != "" && strings.HasPrefix(r.RemoteAddr, "127.0.0.1:") && r.URL.Path != "/" {
			return nil
		}
		return []hook.WhereClause{{SQL: "1 = 0"}}
	}
	s, b := anaOn(t, variant{more: func(app *framework.App, browser bool) {
		if browser {
			return
		}
		framework.OnBeforeList(app, "tasks", func(_ context.Context, p *hook.ListPayload) error { p.Where = inside(p.Request); return nil })
		framework.OnBeforeGet(app, "tasks", func(_ context.Context, p *hook.GetPayload) error { p.Where = inside(p.Request); return nil })
	}})
	id := b.create("tasks", map[string]any{"title": "Milk"})
	b.sync()
	b.patch("tasks", id, map[string]any{"title": "Bread"})
	b.sync()
	b.wantUnsent(0, 0)
	for _, h := range []*half{b.copy, s} {
		wantRows(t, h, "tasks", "title", map[string]string{id: "Bread"})
	}
}

// The routes answer 404 for a row whose read hook fails, and go by the state
// that is stored, whatever a hook shows.
func TestReadHooksInTheWayOfAChange(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{more: func(app *framework.App, browser bool) {
		if browser {
			return
		}
		framework.OnBeforeGet(app, "tasks", func(_ context.Context, p *hook.GetPayload) error {
			if p.ID == testID(1) {
				return errors.New("not for everyone")
			}
			return nil
		})
		framework.OnAfterGet(app, "tasks", func(_ context.Context, p *hook.GetPayload) error { p.Result["status"] = "in progress"; return nil })
	}})
	for i := range 2 {
		s.addTask(t, b, testID(i), "x")
	}
	begin := []move{{Key: "begin", From: "todo"}}
	if no := b.send(op{Entity: "tasks", ID: testID(0), Set: set("status", `"doing"`), Moves: begin}); len(no) != 0 {
		t.Errorf("a move past a hook that shows another state: %v", no)
	}
	for name, o := range map[string]op{
		"an edit":            {Set: set("title", `"y"`)},
		"a move":             {Set: set("status", `"doing"`), Moves: begin},
		"a move it is past":  {Set: set("status", `"todo"`), Moves: []move{{Key: "reopen", From: "done"}}},
		"nothing in its set": {},
	} {
		o.Entity, o.ID = "tasks", testID(1)
		if no := b.send(o); len(no) != 1 || no[0].Status != http.StatusNotFound {
			t.Errorf("%s of a row the person may not get: %v, want 404", name, no)
		}
	}
	if no := b.send(op{Entity: "tasks", ID: testID(1), Delete: true}); len(no) != 0 {
		t.Errorf("a delete of it: %v, want the answer for one that is gone", no)
	}
	wantRows(t, s, "tasks", "status", map[string]string{testID(0): "doing", testID(1): "todo"})
}

func TestSecurity_SyncOfARowUnderAHiddenParent(t *testing.T) {
	t.Parallel()
	const seen, hidden, none = 0, 1, 2
	s, b := anaOn(t, variant{names: []string{"projects", "items"}, more: func(app *framework.App, browser bool) {
		public := &framework.ExposureConfig{Access: framework.AccessControl{Create: entity.Anyone, Update: entity.Anyone}}
		app.Entity("projects", framework.EntityConfig{Exposure: public, Fields: []schema.Field{{Name: "name", Type: schema.String}}})
		app.Entity("items", framework.EntityConfig{Exposure: public,
			Fields:    []schema.Field{{Name: "project_id", Type: schema.Relation, To: "projects"}},
			Relations: []entity.Relation{entity.BelongsTo("project", "projects", "project_id")}})
		if !browser {
			framework.OnBeforeGet(app, "projects", func(_ context.Context, p *hook.GetPayload) error {
				p.AddWhere("name <> $1", "hidden")
				return nil
			})
		}
	}})
	for i, name := range []string{"seen", "hidden"} {
		if _, err := s.db.Exec(`INSERT INTO projects (id, name) VALUES ($1, $2)`, testID(i), name); err != nil {
			t.Fatal(err)
		}
	}
	for i, project := range []int{seen, hidden, none} {
		status, _ := b.post("/items", []byte(`{"projectId":"`+testID(project)+`"}`))
		if _, err := s.db.Exec(`DELETE FROM items`); err != nil {
			t.Fatal(err)
		}
		got := http.StatusCreated
		if no := b.send(op{Entity: "items", ID: testID(10 + i), New: true, Set: set("projectId", `"`+testID(project)+`"`)}); len(no) != 0 {
			got = no[0].Status
		}
		if got != status {
			t.Errorf("a new item of project %d: a sync answers %d, POST /items %d", project, got, status)
		}
	}
}

type desk struct{}

func (desk) Name() string                       { return "desk" }
func (desk) Manifest() framework.ModuleManifest { return framework.ModuleManifest{} }
func (desk) Init(app *framework.App) error {
	app.Entity("memos", framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "user_id"},
		Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "text", Type: schema.String}}})
	return nil
}

// turnDesk turns the module of memos on or off.
func (s *half) turnDesk(t *testing.T, on bool) {
	t.Helper()
	turn := s.app.Modules().Disable
	if on {
		turn = s.app.Modules().Enable
	}
	if err := turn(t.Context(), "desk"); err != nil {
		t.Fatal(err)
	}
}

// The routes of a module that is off answer 404.
func TestSecurity_SyncOfADisabledModulesEntity(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{names: []string{"memos"}, more: func(app *framework.App, _ bool) { app.RegisterModule(desk{}) }})
	kept := b.create("memos", map[string]any{"text": "a"})
	b.sync()
	s.turnDesk(t, false)
	for name, o := range map[string]op{
		"a new row": {ID: testID(1), New: true, Set: set("text", `"b"`)},
		"an edit":   {ID: kept, Set: set("text", `"b"`)},
		"a delete":  {ID: kept, Delete: true},
	} {
		o.Entity = "memos"
		if no := b.send(o); len(no) != 1 || no[0].Status != http.StatusNotFound {
			t.Errorf("%s: %v, want 404", name, no)
		}
	}
	b.sync()
	wantRows(t, b.copy, "memos", "text", map[string]string{})
	wantRows(t, s, "memos", "text", map[string]string{kept: "a"})
	s.turnDesk(t, true)
	b.sync()
	wantRows(t, b.copy, "memos", "text", map[string]string{kept: "a"})
}

func TestChangesMadeWhileTheirModuleIsOff(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{names: []string{"memos"}, more: func(app *framework.App, _ bool) { app.RegisterModule(desk{}) }})
	edited, deleted := b.create("memos", map[string]any{"text": "a"}), b.create("memos", map[string]any{"text": "old"})
	b.sync()
	s.turnDesk(t, false)
	b.patch("memos", edited, map[string]any{"text": "b"})
	b.remove("memos", deleted)
	added := b.create("memos", map[string]any{"text": "c"})
	b.sync()
	b.wantUnsent(0, 3)
	if page := b.do(ask{path: "/changes"}).body; !strings.Contains(page, "Memo: old") || !strings.Contains(page, phraseDeleted.Text(t.Context())) {
		t.Errorf("the page does not say that the delete of old was refused:\n%s", page)
	}
	s.turnDesk(t, true)
	b.decide("dismiss", "memos", edited) // its row had left the browser
	b.decide("dismiss", "memos", deleted)
	b.decide("retry", "memos", added)
	b.sync()
	b.wantUnsent(0, 0)
	for _, h := range []*half{s, b.copy} {
		wantRows(t, h, "memos", "text", map[string]string{edited: "a", deleted: "old", added: "c"})
	}
}

// The answer to the first request says that the rows are gone, before the
// others are sent.
func TestMoreDeletesThanARequestHoldsWhileTheirModuleIsOff(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{names: []string{"memos"}, more: func(app *framework.App, _ bool) { app.RegisterModule(desk{}) }})
	const n = maxOps + 20
	if _, err := b.copy.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < $1)
		INSERT INTO memos (id, user_id, text) SELECT printf('00000000-0000-4000-8000-%012d', i), $2, 'x' FROM n`, n, b.id()); err != nil {
		t.Fatal(err)
	}
	b.sync()
	b.wantUnsent(0, 0)
	s.turnDesk(t, false)
	if _, err := b.copy.db.Exec(`DELETE FROM memos`); err != nil {
		t.Fatal(err)
	}
	b.sync()
	b.wantUnsent(0, n)
	if got := s.count(t, "memos"); got != n {
		t.Errorf("the server has %d memos, want all %d", got, n)
	}
}

// Its rows leave the browser whichever of the answers they were to come in.
func TestModuleGoesOffDuringASync(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{names: []string{"memos", "lists"}, more: func(app *framework.App, _ bool) { app.RegisterModule(desk{}) }})
	for i := range 8 {
		if _, err := s.db.Exec(`INSERT INTO memos (id, user_id, text) VALUES ($1, $2, $3)`, testID(i), b.id(), pad(i, 1<<20)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO lists (id, user_id, name) VALUES ($1, $2, 'Home')`, testID(9), b.id()); err != nil {
		t.Fatal(err)
	}
	asked := 0
	b.net.onPost = func([]byte) {
		if asked++; asked == 1 {
			s.turnDesk(t, false)
		}
	}
	b.sync()
	if asked < 2 {
		t.Fatalf("the sync took %d requests, want more", asked)
	}
	wantRows(t, b.copy, "memos", "id", map[string]string{})
	wantRows(t, b.copy, "lists", "name", map[string]string{testID(9): "Home"})
}

// ReadScope filters reads, so a change made before it hid the row is taken, as
// the routes take it.
func TestChangeOfARowReadScopeHides(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{names: []string{"posts"}, more: func(app *framework.App, _ bool) {
		app.Entity("posts", framework.EntityConfig{
			Fields: []schema.Field{{Name: "title", Type: schema.String}, states("draft", "sent", "read")},
			States: &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{
				{Key: "send", From: []string{"draft"}, To: "sent"}, {Key: "read", From: []string{"sent"}, To: "read"}}},
			Exposure: &framework.ExposureConfig{
				Access:    framework.AccessControl{Create: entity.Anyone, Update: entity.Anyone, Delete: entity.Anyone},
				ReadScope: &entity.ReadScopeConfig{Unrestricted: "posts:all", Filter: []entity.RowPredicate{{Field: "status", Value: "draft"}}}},
		})
	}})
	for i := range 4 {
		if _, err := s.db.Exec(`INSERT INTO posts (id, title, status) VALUES ($1, 'x', 'sent')`, testID(i)); err != nil {
			t.Fatal(err)
		}
	}
	for i, o := range []op{
		{Set: set("title", `"y"`)},
		{Set: set("status", `"read"`), Moves: []move{{Key: "read", From: "sent"}}},
		{Set: set("status", `"sent"`), Moves: []move{{Key: "send", From: "draft"}}},
		{Delete: true},
	} {
		o.Entity, o.ID = "posts", testID(i)
		if no := b.send(o); len(no) != 0 {
			t.Errorf("%+v: %v, want it saved", o, no)
		}
	}
	wantRows(t, s, "posts", "title||' '||status", map[string]string{testID(0): "y sent", testID(1): "x read", testID(2): "x sent"})
}

func TestSecurity_NoReceiptForWhatAPersonMayNotDo(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	b := signedUp(t, s, "ana@example.com", "reader")
	if _, err := s.db.Exec(`INSERT INTO tags (id, name) VALUES ($1, 'red')`, testID(1)); err != nil {
		t.Fatal(err)
	}
	for name, o := range map[string]op{
		"a delete of nothing":    {ID: testID(2), Delete: true},
		"an edit of nothing":     {ID: testID(2), Set: set("name", `"blue"`)},
		"an edit with no fields": {ID: testID(1)},
	} {
		o.Entity = "tags"
		if no := b.send(o); len(no) != 1 || no[0].Status != http.StatusForbidden {
			t.Errorf("%s: %v, want 403", name, no)
		}
	}
	if n := s.count(t, receiptTable); n != 0 {
		t.Errorf("%d receipts by somebody who may write nothing", n)
	}
}

// Direct writes may change the state of an Advisory entity, and its moves
// still have hooks and stamps of their own.
func TestMovesOfAnAdvisoryEntity(t *testing.T) {
	t.Parallel()
	v := owned("posts", &entity.StatesConfig{Field: "status", Advisory: true, Transitions: []entity.Transition{
		{Key: "submit", From: []string{"draft"}, To: "review", Stamp: "sent_at"},
		{Key: "publish", From: []string{"review"}, To: "published", System: true},
		{Key: "read", From: []string{"published"}, To: "published", Stamp: "read_at"},
	}}, nil, states("draft", "review", "published"), schema.Field{Name: "sent_at", Type: schema.Timestamp}, schema.Field{Name: "read_at", Type: schema.Timestamp})
	inner := v.more
	moves := make(chan string, 16)
	var edits atomic.Int64
	v.more = func(app *framework.App, browser bool) {
		inner(app, browser)
		if !browser {
			app.HookRegistry("posts").RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
				if m := crud.TransitionFromContext(ctx); m != "" {
					moves <- m
				} else {
					edits.Add(1)
				}
				return nil
			})
		}
	}
	s, b := anaOn(t, v)
	b.offline()
	moved, written, both := b.create("posts", map[string]any{"title": "a"}), b.create("posts", map[string]any{"title": "b"}), b.create("posts", map[string]any{"title": "c"})
	b.transition("posts", moved, "submit")
	b.patch("posts", written, map[string]any{"status": "published"})
	b.transition("posts", both, "submit")
	b.patch("posts", both, map[string]any{"status": "published", "title": "C"})
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "posts", "status", map[string]string{moved: "review", written: "published", both: "published"})
	wantRows(t, s, "posts", "sent_at IS NOT NULL", map[string]string{moved: "1", written: "0", both: "1"})
	wantRows(t, s, "posts", "title", map[string]string{moved: "a", written: "b", both: "C"})
	if len(moves) != 2 || <-moves != "submit" || <-moves != "submit" {
		t.Errorf("the server made %d moves more or less than the two submits", len(moves))
	}
	if no := b.send(op{Entity: "posts", ID: moved, Set: set("status", `"published"`), Moves: []move{{Key: "publish", From: "review"}}}); len(no) != 0 {
		t.Errorf("a move only the app makes, to a state anybody may write: %v", no)
	}
	if len(moves) != 0 {
		t.Error("the person made a move that only the app may make")
	}
	if no := b.send(op{Entity: "posts", ID: both, Set: set("status", `"review"`), Moves: []move{{Key: "withdraw", From: "published"}}}); len(no) != 0 {
		t.Errorf("a move this build does not know, to a state anybody may write: %v", no)
	}

	edits.Store(0)
	b.patch("posts", written, map[string]any{"status": "draft", "title": "B"})
	b.sync()
	if n := edits.Load(); n != 1 {
		t.Errorf("a state and a title written at once became %d writes on the server", n)
	}
	b.transition("posts", written, "submit")
	b.sync()
	if n := edits.Load(); n != 1 {
		t.Error("the stamp of a move was written as an edit")
	}
	b.offline()
	b.patch("posts", both, map[string]any{"status": "draft"})
	b.transition("posts", both, "submit")
	b.patch("posts", both, map[string]any{"readAt": "2026-01-02T03:04:05Z"})
	b.online()
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "posts", "status", map[string]string{moved: "published", written: "review", both: "review"})
	wantRows(t, s, "posts", "read_at IS NOT NULL", map[string]string{moved: "0", written: "0", both: "1"})
}

// A change does not say whether the fields were edited before the moves.
func TestEditAndMovesInEitherOrder(t *testing.T) {
	t.Parallel()
	for name, advisory := range map[string]bool{"enforced": false, "advisory": true} {
		t.Run(name, func(t *testing.T) { t.Parallel(); testEitherOrder(t, advisory) })
	}
}

func testEitherOrder(t *testing.T, advisory bool) {
	v := owned("orders", &entity.StatesConfig{Field: "status", Advisory: advisory, Transitions: []entity.Transition{
		{Key: "close", From: []string{"open"}, To: "closed"}, {Key: "reopen", From: []string{"closed"}, To: "open"}}}, nil, states("open", "closed"))
	v.more = checkOrder(v.more, func(browser bool, move string, order map[string]any) error {
		if move == "" && order["status"] == "closed" {
			return errors.New("a closed order is not edited")
		}
		return nil
	})
	s, b := anaOn(t, v)
	id := b.create("orders", map[string]any{"title": "one"})
	b.sync()
	b.patch("orders", id, map[string]any{"title": "two"})
	b.transition("orders", id, "close")
	b.sync()
	b.wantUnsent(0, 0)
	b.transition("orders", id, "reopen")
	b.patch("orders", id, map[string]any{"title": "three"})
	b.sync()
	b.wantUnsent(0, 0)
	wantRows(t, s, "orders", "title||' '||status", map[string]string{id: "three open"})
	b.transition("orders", id, "close")
	b.sync()
	if no := b.send(op{Entity: "orders", ID: id, Set: set("title", `"four"`, "status", `"closed"`), Moves: []move{{Key: "close", From: "open"}}}); len(no) != 1 || !strings.Contains(no[0].Text, "closed order") {
		t.Errorf("an edit that no order allows: %v, want what the hook says", no)
	}
	wantRows(t, s, "orders", "title||' '||status", map[string]string{id: "three closed"})
}

// checkOrder has check look at the only order there is before each update.
func checkOrder(more func(*framework.App, bool), check func(browser bool, move string, order map[string]any) error) func(*framework.App, bool) {
	return func(app *framework.App, browser bool) {
		more(app, browser)
		app.HookRegistry("orders").RegisterHook(hook.BeforeUpdate, func(ctx context.Context, _ any) error {
			ch, err := app.CrudHandler("orders")
			if err != nil {
				return err
			}
			rows, err := ch.ListAll(ctx, crud.ListOptions{})
			if err != nil {
				return err
			}
			return check(browser, crud.TransitionFromContext(ctx), rows[0])
		})
	}
}

// The server edits the title before it finds that the move has to come first.
func TestOrderThatIsRefusedLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	v := owned("orders", &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{{Key: "close", From: []string{"open"}, To: "closed"}}}, nil, states("open", "closed"))
	more := checkOrder(v.more, func(browser bool, move string, order map[string]any) error {
		if !browser && move != "" && order["title"] != "one" {
			return errors.New("an edited order is not closed")
		}
		return nil
	})
	v.more = func(app *framework.App, browser bool) {
		more(app, browser)
		app.WithAuditLog(framework.AuditConfig{})
	}
	onBothWith(t, v, func(t *testing.T, s *half) {
		register(t, s, "ana@example.com")
		b := signedIn(t, s, "ana@example.com", v)
		id := b.create("orders", map[string]any{"title": "one"})
		b.sync()
		b.offline()
		b.transition("orders", id, "close")
		b.patch("orders", id, map[string]any{"title": "two"})
		b.online()
		b.sync()
		b.wantUnsent(0, 0)
		wantRows(t, s, "orders", "title||' '||status", map[string]string{id: "two closed"})
		if n := s.count(t, "audit_log"); n != 3 {
			t.Errorf("%d audit rows, want one for the create, the move and the edit", n)
		}
	})
}

// A browser that lost the answer comes back when no late send can be on its
// way any more, and after another browser of the person's.
func TestReceiptOfAnUnansweredChangeStays(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	id := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	other := signedIn(t, s, "ana@example.com", variant{})
	b.net.lost.Store(true)
	b.patch("tasks", id, map[string]any{"title": "two"})
	if err := b.copy.b.Sync(t.Context()); err == nil {
		t.Fatal("a sync with no answer passed for one that worked")
	}
	b.net.lost.Store(false)
	if _, err := s.db.Exec(`UPDATE localfirst_applied SET applied_at = $1`, time.Now().Add(-lateLife-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	other.sync()
	for _, title := range []string{"three", "four", "five"} {
		other.patch("tasks", id, map[string]any{"title": title})
		other.sync()
	}
	b.sync()
	wantRows(t, s, "tasks", "title", map[string]string{id: "five"})
}

// The first of two sends of a change can arrive after the changes that came
// later.
func TestRequestThatComesLateChangesNothing(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	id := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	var late []byte
	b.net.onPost = func(sent []byte) {
		if late == nil && strings.Contains(string(sent), `"ops":`) {
			late = append([]byte{}, sent...)
		}
	}
	b.offline()
	b.patch("tasks", id, map[string]any{"title": "two"})
	b.loseAnswer()
	b.online()
	b.sync()
	b.patch("tasks", id, map[string]any{"title": "three"})
	b.sync()
	var req syncRequest
	if err := json.Unmarshal(late, &req); err != nil {
		t.Fatal(err)
	}
	if status, out, body := b.raw(req); status != http.StatusOK || len(out.Refused) != 0 {
		t.Errorf("the late request: %d %s", status, body)
	}
	wantRows(t, s, "tasks", "title", map[string]string{id: "three"})
}

// A browser whose disk lost the last writes gives a number out again.
func TestNumberUsedAgainIsAnotherChange(t *testing.T) {
	t.Parallel()
	s, b := anaOn(t, variant{})
	id := b.create("tasks", map[string]any{"title": "one"})
	b.sync()
	for _, title := range []string{`"two"`, `"three"`} {
		_, out, body := b.raw(syncRequest{User: b.id(), Copy: "c", Ops: []op{{N: 7, Entity: "tasks", ID: id, Set: set("title", title)}}, Have: map[string]held{}})
		if len(out.Refused) != 0 {
			t.Fatal(body)
		}
	}
	wantRows(t, s, "tasks", "title", map[string]string{id: "three"})
}

// Nothing says that the name one person's browser made up is not another's.
func TestSecurity_ReceiptsOfOnePersonStopNobodyElse(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	for _, email := range []string{"ana@example.com", "ben@example.com"} {
		b := signedUp(t, s, email)
		b.raw(syncRequest{User: b.id(), Copy: "same", Ops: []op{{N: 1, Entity: "lists", ID: testID(len(s.rows(t, "lists", "name"))), New: true, Set: set("name", `"mine"`)}}, Have: map[string]held{}})
		b.raw(syncRequest{User: b.id(), Copy: "same", Ops: []op{{N: 2, Entity: "lists", ID: testID(9), Delete: true}}, Have: map[string]held{}})
	}
	if n := s.count(t, "lists"); n != 2 {
		t.Errorf("%d lists, want one of each person's", n)
	}
	if n := s.count(t, receiptTable); n != 4 {
		t.Errorf("%d receipts, want two of each person's", n)
	}
}
