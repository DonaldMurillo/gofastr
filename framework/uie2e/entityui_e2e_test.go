package uie2e

import (
	"context"
	"database/sql"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	uiruntime "github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

type entityUIE2EScreen struct {
	component.ContextOnly
	UI   *entityui.UI
	Mode string
	id   string
}

func (s *entityUIE2EScreen) SetParams(p map[string]string) { s.id = p["id"] }

func (s *entityUIE2EScreen) RenderCtx(ctx context.Context) render.HTML {
	switch s.Mode {
	case "list":
		return s.UI.List("deals").Base("/deals").Duplicate().RenderCtx(ctx)
	case "create":
		return s.UI.Create("deals").Base("/deals").RenderCtx(ctx)
	default:
		return s.UI.Record("deals", s.id).Base("/deals").Duplicate().RenderCtx(ctx)
	}
}

func entityUIE2EApp(t *testing.T, tune func(*entityui.UI) *entityui.UI) (*httptest.Server, *sql.DB) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	fw := framework.NewApp(framework.WithDB(db), framework.WithAPIPrefix("/api"))
	t.Cleanup(func() { _ = fw.Shutdown(context.Background()) })
	fw.Entity("deals", entity.EntityConfig{
		Exposure: &entity.ExposureConfig{Public: true},
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "stage", Type: schema.Enum, Values: []string{"lead", "qualified"}, Default: "lead"},
		},
		Display: &entity.DisplayConfig{TitleFields: []string{"title"}},
		States: &entity.StatesConfig{Field: "stage", Initial: []string{"lead"}, Transitions: []entity.Transition{
			{Key: "qualify", Label: "Qualify", From: []string{"lead"}, To: "qualified"},
		}},
	}.WithTimestamps(false))
	if err := framework.AutoMigrate(db, fw.Registry); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO deals (id, title, stage) VALUES ('d1', 'First deal', 'lead')"); err != nil {
		t.Fatal(err)
	}
	ui := fw.EntityUI(entityui.Extensions{})
	if tune != nil {
		ui = tune(ui)
	}
	site := uiapp.NewApp("Entity UI regression")
	site.Register("/deals", &entityUIE2EScreen{UI: ui, Mode: "list"}, nil)
	site.Register("/deals/new", &entityUIE2EScreen{UI: ui, Mode: "create"}, nil)
	site.Register("/deals/{id}", &entityUIE2EScreen{UI: ui}, nil)
	uihost.New(site).Mount(fw.Router())
	srv := httptest.NewServer(fw.Router())
	t.Cleanup(srv.Close)
	return srv, db
}

// Click the actual entityui button through the runtime and real CRUD route.
// The route requires JSON content type even though this POST takes no body.
func TestEntityUIStateMoveBrowser(t *testing.T) {
	srv, db := entityUIE2EApp(t, nil)
	ctx := newE2EChrome(t, 30*time.Second)
	selector := `[data-cui-rpc="/api/deals/d1/transitions/qualify"]`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/deals/d1"),
		chromedp.WaitVisible(chromedp.CSS(selector)),
		chromedp.Click(chromedp.CSS(selector)),
		chromedp.Poll[chromedp.Void](`document.querySelector('main').textContent.includes('Qualified')`, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatal(err)
	}
	var stage string
	if err := db.QueryRow("SELECT stage FROM deals WHERE id = 'd1'").Scan(&stage); err != nil {
		t.Fatal(err)
	}
	if stage != "qualified" {
		t.Fatalf("stage = %q, want qualified", stage)
	}
}

func TestEntityUICustomCreatePathBrowser(t *testing.T) {
	srv, db := entityUIE2EApp(t, func(ui *entityui.UI) *entityui.UI {
		return ui.WithCreatePath(func(e *entity.Entity) (string, bool) {
			return "/" + e.GetName() + "/new", true
		})
	})
	ctx := newE2EChrome(t, 30*time.Second)
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/deals"),
		chromedp.WaitVisible(chromedp.CSS(`a[href="/deals/new"]`)),
		chromedp.Click(chromedp.CSS(`a[href="/deals/new"]`)),
		chromedp.WaitVisible(chromedp.CSS(`form[data-cui-rpc="/api/deals"]`)),
		chromedp.SendKeys(chromedp.CSS(`input[name="title"]`), "Second deal"),
		chromedp.Click(chromedp.CSS(`button[type="submit"]`)),
		chromedp.Poll[chromedp.Void](`location.pathname === '/deals' && document.querySelector('main').textContent.includes('Second deal')`, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM deals WHERE title = 'Second deal'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("created %d matching deals, want 1", count)
	}
	// Duplicate and Create another use the same route on the record screen.
	var links bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/deals/d1"),
		chromedptest.PollInto(`!!document.querySelector('a[href="/deals/new?duplicate=d1"]') && !!document.querySelector('a[href="/deals/new"]')`, &links, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil || !links {
		t.Fatalf("record create links missed the configured path: %v", err)
	}
}

// Regions, fields and mutations register by name for the process, so
// each fixture names its own.
var liveFixtureSeq atomic.Int64

type liveBoard struct {
	t      *testing.T
	srv    *httptest.Server
	app    *framework.App
	ch     *crud.CrudHandler
	ent    string
	mgr    *auth.AuthManager
	users  map[string]auth.User
	alpha  string
	board  *live.Channel
	region *live.Region
	prio   *live.Field
	set    *live.Mutation
}

func setupLiveBoard(t *testing.T) *liveBoard {
	t.Helper()
	n := liveFixtureSeq.Add(1)
	fx := &liveBoard{t: t, ent: fmt.Sprintf("liveissues%d", n), users: map[string]auth.User{}}
	db := fx.authDB()
	a := framework.NewApp(framework.WithDB(db), framework.WithSecret(strings.Repeat("s", 32)))
	a.RegisterBattery(fx.mgr)
	a.Entity("users", auth.UserEntityConfig())
	a.Entity("sessions", auth.SessionEntityConfig())
	a.Entity(fx.ent, entity.EntityConfig{Table: fx.ent, Fields: []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "priority", Type: schema.String},
	}})
	if err := framework.AutoMigrate(db, a.Registry); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	a.Use(auth.SessionMiddleware(fx.mgr))
	fx.app = a
	ch, err := a.CrudHandler(fx.ent)
	if err != nil {
		t.Fatal(err)
	}
	fx.ch = ch
	fx.defineLive(n)

	ui := uiapp.NewApp(fx.ent)
	ui.RegisterScreen(uiapp.NewScreen("/board", boardScreen{fx}).WithTitle("Board"), nil)
	a.Mount(uihost.New(ui))
	if err := a.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	fx.srv = httptest.NewServer(a.Router())
	t.Cleanup(fx.srv.Close)
	fx.seed(db)
	return fx
}

// authDB opens the database with the auth tables and builds the auth
// manager on it.
func (fx *liveBoard) authDB() *sql.DB {
	t := fx.t
	db := testdb.Open(t, migrate.DialectSQLite)
	for _, ddl := range []string{
		`CREATE TABLE users (
			id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL,
			password_hash TEXT NOT NULL, roles TEXT, password_set BOOLEAN DEFAULT FALSE,
			created_at TEXT, updated_at TEXT
		)`,
		`CREATE TABLE sessions (
			id TEXT PRIMARY KEY,
			token TEXT NOT NULL UNIQUE, user_id TEXT NOT NULL,
			created_at TEXT, expires_at TEXT,
			two_factor_verified BOOLEAN DEFAULT FALSE,
			pending_two_factor BOOLEAN DEFAULT FALSE
		)`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("ddl: %v", err)
		}
	}
	fx.mgr = auth.New(auth.AuthConfig{
		JWTSecret:     "live-e2e-secret",
		UserStore:     auth.NewEntityUserStore(db, "users"),
		SessionStore:  auth.NewEntitySessionStore(db, "sessions"),
		DevMode:       true,
		SessionTTL:    time.Hour,
		SessionCookie: "ui_session",
	})
	fx.mgr.Use(auth.NewCorePlugin())
	return db
}

// defineLive registers the board channel, the priority field, the board
// region and the set-priority mutation, each under names unique to this
// fixture. Anyone signed in joins the board.
func (fx *liveBoard) defineLive(n int64) {
	ch := fx.ch
	lv := fx.app.Live()
	fx.board = lv.Channel(fmt.Sprintf("board%d", n), func(ctx context.Context, _ live.Params) (live.Audience, error) {
		if _, ok := handler.GetUser(ctx); !ok {
			return live.Deny, nil
		}
		return "member", nil
	}).From(fx.ent)
	fx.prio = lv.Field(fx.ent, "priority", func(_ context.Context, row map[string]any) render.HTML {
		return render.HTML(html.EscapeString(fmt.Sprint(row["priority"])))
	})
	fx.region = lv.Region(fmt.Sprintf("board%d", n), func(ctx context.Context, _ live.Params) (render.HTML, error) {
		rows, err := fx.rows(ctx)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		urgent := 0
		for _, r := range rows {
			if r["priority"] == "urgent" {
				urgent++
			}
			fmt.Fprintf(&b, `<li>%s: %s</li>`, html.EscapeString(fmt.Sprint(r["title"])), fx.prio.Render(ctx, r))
		}
		return render.HTML(fmt.Sprintf(`<p id="sum">urgent: %d</p><ul>%s</ul>`, urgent, b.String())), nil
	}, fx.board)
	fx.set = fx.prio.Mutation(fmt.Sprintf("set-priority%d", n), func(ctx context.Context, c live.Change) error {
		row, err := ch.GetOne(ctx, c.ID, nil)
		if err != nil {
			return err
		}
		if c.Version != "" && c.Version != lv.Version(fx.ent, row) {
			return live.ErrConflict
		}
		_, err = ch.UpdateOne(ctx, c.ID, map[string]any{"priority": c.Value})
		return err
	})
}

// seed makes alice and bob, and the Alpha and Beta issues.
func (fx *liveBoard) seed(db *sql.DB) {
	t := fx.t
	ch := fx.ch
	for _, email := range []string{"alice@example.test", "bob@example.test"} {
		u, err := auth.NewEntityUserStore(db, "users").CreateUserNoPassword(context.Background(), email, nil)
		if err != nil {
			t.Fatalf("create %s: %v", email, err)
		}
		fx.users[email] = u
	}
	row, err := ch.CreateOne(fx.as("alice@example.test"), map[string]any{"title": "Alpha", "priority": "high"})
	if err != nil {
		t.Fatal(err)
	}
	fx.alpha = fmt.Sprint(row["id"])
	if _, err := ch.CreateOne(fx.as("alice@example.test"), map[string]any{"title": "Beta", "priority": "low"}); err != nil {
		t.Fatal(err)
	}
}

func (fx *liveBoard) as(email string) context.Context {
	return handler.SetUser(context.Background(), fx.users[email])
}

func (fx *liveBoard) rows(ctx context.Context) ([]map[string]any, error) {
	rows, err := fx.ch.ListAll(crud.WithReadHooks(ctx), crud.ListOptions{})
	slices.SortFunc(rows, func(a, b map[string]any) int { return strings.Compare(fmt.Sprint(a["title"]), fmt.Sprint(b["title"])) })
	return rows, err
}

// boardScreen is the board region and, outside it, Alpha's priority
// with one write trigger per value.
type boardScreen struct{ fx *liveBoard }

func (s boardScreen) Render() render.HTML { return s.RenderCtx(context.Background()) }

func (s boardScreen) RenderCtx(ctx context.Context) render.HTML {
	fx := s.fx
	row, err := fx.ch.GetOne(crud.WithReadHooks(ctx), fx.alpha, nil)
	if err != nil {
		return render.HTML(`<p id="denied">` + html.EscapeString(err.Error()) + `</p>`)
	}
	var b strings.Builder
	b.WriteString(`<section id="board">`)
	b.WriteString(string(fx.region.Render(ctx, live.Params{})))
	b.WriteString(`</section><form method="post"><p id="alpha">`)
	b.WriteString(string(fx.prio.Render(ctx, row)))
	b.WriteString(`</p>`)
	for _, v := range []string{"low", "high", "urgent"} {
		b.WriteString(`<button id="set-` + v + `"`)
		for k, val := range fx.prio.Option(ctx, row, fx.set, v) {
			b.WriteString(` ` + k + `="` + html.EscapeString(val) + `"`)
		}
		b.WriteString(`>` + v + `</button>`)
	}
	b.WriteString(`</form>`)
	return render.HTML(b.String())
}

// signIn opens a browser context signed in as email, on the board.
func (fx *liveBoard) signIn(email string) context.Context {
	fx.t.Helper()
	sess, _, err := fx.mgr.MintSession(context.Background(), fx.users[email].GetID(), time.Hour)
	if err != nil {
		fx.t.Fatalf("mint session: %v", err)
	}
	ctx := chromedptest.Context(fx.t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(fx.t, ctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			return chromedp.Do(ctx, chromedptest.Send(network.SetCookie, network.SetCookieParams{Name: "ui_session", Value: sess.Token, URL: fx.srv.URL, Path: "/"}))
		}),
		chromedp.Navigate(fx.srv.URL+"/board"),
		chromedp.WaitVisible(chromedp.ID("board")),
	)
	// The field carries its signal and the stream joined the board.
	fx.until(ctx, `!!window.__gofastr?.loadedModules?.['live-write'] && window.__gofastr.sseStatus?.connected && !!document.querySelector('#alpha [data-cui-signal]')`)
	time.Sleep(300 * time.Millisecond)
	chromedptest.MustDo(fx.t, ctx, chromedp.Evaluate[chromedp.Void](`window.__stay = 1`))
	return ctx
}

func (fx *liveBoard) until(ctx context.Context, expr string) {
	fx.t.Helper()
	if err := chromedptest.Poll(ctx, expr, 15*time.Second); err != nil {
		var dump string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelector('main')?.innerHTML || document.body.innerHTML`, &dump))
		fx.t.Fatalf("%v\npage: %s", err, dump)
	}
}

func (fx *liveBoard) eval(ctx context.Context, expr string) string {
	fx.t.Helper()
	var s string
	chromedptest.MustDo(fx.t, ctx, chromedptest.EvalInto(expr, &s))
	return s
}

// alpha is every text Alpha's priority shows on the page, and the
// first element's data-state.
const alpha = `[...document.querySelectorAll('[data-cui-live-field$=".priority"]')].filter(e => e.closest('#alpha') || e.parentElement.textContent.startsWith('Alpha')).map(e => e.textContent).join() + '|' + (document.querySelector('#alpha [data-cui-live-field]').getAttribute('data-state') || '')`

func (fx *liveBoard) stored() string {
	fx.t.Helper()
	row, err := fx.ch.GetOne(fx.as("alice@example.test"), fx.alpha, nil)
	if err != nil {
		fx.t.Fatal(err)
	}
	return fmt.Sprint(row["priority"])
}

func TestLiveE2E_RealServerTwoSessions(t *testing.T) {
	fx := setupLiveBoard(t)
	a := fx.signIn("alice@example.test")
	b := fx.signIn("bob@example.test")
	if got := fx.eval(a, alpha); got != "high,high|" {
		t.Fatalf("alice's first view of Alpha = %q", got)
	}

	// Another session writes through the mutation: alice's region and
	// field follow without a reload.
	chromedptest.MustDo(t, b, chromedp.Evaluate[chromedp.Void](`document.getElementById('set-urgent').click()`))
	fx.until(a, alpha+` === 'urgent,urgent|' && document.getElementById('sum').textContent === 'urgent: 1' && window.__stay === 1`)

	// An optimistic write shows at once, then commits.
	if got := fx.eval(a, `(() => { document.getElementById('set-low').click(); return `+alpha+` })()`); got != "low,low|pending" {
		t.Fatalf("alice right after her click = %q, want the prediction, pending", got)
	}
	fx.until(a, alpha+` === 'low,low|' && document.getElementById('sum').textContent === 'urgent: 0'`)
	if got := fx.stored(); got != "low" {
		t.Fatalf("stored priority = %q after the write committed", got)
	}
	fx.until(b, alpha+` === 'low,low|'`)

	// A write behind alice's back, outside live data: her next write is
	// stale, answers 409 and shows the value that won.
	if _, err := fx.app.DB.Exec(`UPDATE `+fx.ent+` SET priority = ?, updated_at = ? WHERE id = ?`, "medium", time.Now().UTC().Format(schema.TimestampLayout), fx.alpha); err != nil {
		t.Fatal(err)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('set-high').click()`))
	fx.until(a, `document.querySelector('#alpha [data-cui-live-field]').textContent === 'medium' && document.querySelector('#alpha [data-cui-live-field]').getAttribute('data-state') === 'error'`)
	fx.until(a, `document.getElementById('cui-live-status')?.textContent !== ''`)
	if got := fx.stored(); got != "medium" {
		t.Fatalf("stored priority = %q after the refused write, want medium", got)
	}

	// The stream drops; a change lands while alice is away; the stream
	// comes back and the page resyncs without a reload.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`dispatchEvent(new PageTransitionEvent('pagehide', {persisted: true}))`))
	fx.until(a, `!window.__gofastr.sseStatus.connected`)
	if _, err := fx.ch.UpdateOne(fx.as("bob@example.test"), fx.alpha, map[string]any{"priority": "urgent"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if got := fx.eval(a, `document.querySelector('#alpha [data-cui-live-field]').textContent`); got != "medium" {
		t.Fatalf("alice saw %q while her stream was closed", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`dispatchEvent(new PageTransitionEvent('pageshow', {persisted: true}))`))
	fx.until(a, alpha+` === 'urgent,urgent|' && document.getElementById('sum').textContent === 'urgent: 1' && window.__stay === 1`)
	fx.until(b, alpha+` === 'urgent,urgent|'`)
}

// mineScreen shows whose page it is and how often it was read.
type mineScreen struct{ region *live.Region }

func (s mineScreen) Render() render.HTML { return s.RenderCtx(context.Background()) }

func (s mineScreen) RenderCtx(ctx context.Context) render.HTML {
	return s.region.Render(ctx, live.Params{}) + `<a id="next" href="/two">Next</a>`
}

// One person signs in over another without a page load. A tab that then
// moves on inside the app is fed as the new one, though another tab still
// holds the stream of the one before.
func TestLiveE2E_ASignInInsideTheAppLeavesTheSharedStream(t *testing.T) {
	t.Run("fetched on the click", func(t *testing.T) { signInOver(t, `document.getElementById('next').click()`) })
	t.Run("fetched ahead", func(t *testing.T) {
		signInOver(t, `document.getElementById('next').dispatchEvent(new PointerEvent('pointerover', { bubbles: true }));
			setTimeout(() => document.getElementById('next').click(), 700)`)
	})
}

// tabsApp is two pages that each show whose they are, on one channel a
// person joins as themselves.
type tabsApp struct {
	*liveBoard
	db    *sql.DB
	ids   map[string]string
	mine  *live.Channel
	count atomic.Int64
}

func userID(ctx context.Context) string {
	u, _ := handler.GetUser(ctx)
	if u, ok := u.(auth.User); ok {
		return u.GetID()
	}
	return ""
}

func setupTabsApp(t *testing.T) *tabsApp {
	t.Helper()
	n := liveFixtureSeq.Add(1)
	fx := &tabsApp{liveBoard: &liveBoard{t: t}, ids: map[string]string{}}
	fx.db = fx.authDB()
	a := framework.NewApp(framework.WithDB(fx.db), framework.WithSecret(strings.Repeat("s", 32)))
	a.RegisterBattery(fx.mgr)
	a.Entity("users", auth.UserEntityConfig())
	a.Entity("sessions", auth.SessionEntityConfig())
	a.Use(auth.SessionMiddleware(fx.mgr))
	fx.mine = a.Live().Channel(fmt.Sprintf("mine%d", n), func(ctx context.Context, _ live.Params) (live.Audience, error) {
		if userID(ctx) == "" {
			return live.Deny, nil
		}
		return live.Audience(userID(ctx)), nil
	})
	region := a.Live().Region(fmt.Sprintf("mine%d", n), func(ctx context.Context, _ live.Params) (render.HTML, error) {
		return render.HTML(fmt.Sprintf(`<p id="who">%s</p><p id="count">%d</p>`, userID(ctx), fx.count.Load())), nil
	}, fx.mine)
	ui := uiapp.NewApp("tabs")
	ui.RegisterScreen(uiapp.NewScreen("/one", mineScreen{region}).WithTitle("One"), nil)
	two := uiapp.NewScreen("/two", mineScreen{region}).WithTitle("Two")
	two.Preload = uiapp.PreloadHover
	ui.RegisterScreen(two, nil)
	a.Mount(uihost.New(ui))
	if err := a.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	fx.srv = httptest.NewServer(a.Router())
	t.Cleanup(fx.srv.Close)
	return fx
}

// become signs ctx's browser in as email and loads nothing.
func (fx *tabsApp) become(ctx context.Context, email string) {
	fx.t.Helper()
	u, err := auth.NewEntityUserStore(fx.db, "users").CreateUserNoPassword(context.Background(), email, nil)
	if err != nil {
		fx.t.Fatal(err)
	}
	fx.ids[email] = u.GetID()
	sess, _, err := fx.mgr.MintSession(context.Background(), u.GetID(), time.Hour)
	if err != nil {
		fx.t.Fatal(err)
	}
	chromedptest.MustDo(fx.t, ctx, chromedptest.Send(network.SetCookie, network.SetCookieParams{Name: "ui_session", Value: sess.Token, URL: fx.srv.URL, Path: "/"}))
}

func (fx *tabsApp) shows(ctx context.Context, email string) {
	fx.t.Helper()
	fx.until(ctx, fmt.Sprintf(`document.getElementById('who')?.textContent === '%s' && window.__gofastr.sseStatus?.connected`, fx.ids[email]))
}

func (fx *tabsApp) notify(email string) {
	fx.t.Helper()
	fx.count.Add(1)
	if err := fx.mine.NotifyTo(context.Background(), live.Params{}, live.Audience(fx.ids[email])); err != nil {
		fx.t.Fatal(err)
	}
}

func signInOver(t *testing.T, move string) {
	const alice, bob = "alice@example.test", "bob@example.test"
	fx := setupTabsApp(t)
	first := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	second, cancel := chromedp.NewContext(first)
	t.Cleanup(cancel)
	fx.become(first, alice)
	for _, tab := range []context.Context{first, second} {
		chromedptest.MustDo(t, tab, chromedp.Navigate(fx.srv.URL+"/one"))
		fx.shows(tab, alice)
	}
	fx.notify(alice)
	fx.until(first, `document.getElementById('count').textContent === '1'`)
	fx.until(second, `document.getElementById('count').textContent === '1'`)

	fx.become(first, bob)
	chromedptest.MustDo(t, second, chromedp.Evaluate[chromedp.Void](`window.__stay = 1; `+move))
	fx.shows(second, bob)
	time.Sleep(time.Second)
	fx.notify(bob)
	fx.until(second, `document.getElementById('count').textContent === '2' && window.__stay === 1`)
	fx.notify(alice)
	time.Sleep(time.Second)
	if got := fx.eval(second, `document.getElementById('count').textContent`); got != "2" {
		t.Fatalf("SECURITY: bob's tab read again on a change for alice: count %s, want 2", got)
	}
}

// ---- shared test app fixture ----

type uiE2EApp struct {
	srv     *httptest.Server
	app     *framework.App
	mgr     *auth.AuthManager
	db      *sql.DB
	cleanup func()
}

func (a *uiE2EApp) URL() string { return a.srv.URL }

func setupUIE2EApp(t *testing.T) *uiE2EApp {
	t.Helper()
	// file: form, not bare ":memory:?cache=shared". The bare spelling is not
	// parsed as a URI, so cache=shared is silently dropped and EVERY pooled
	// connection gets its own private database: the DDL below lands on one
	// connection and a request served by another reports "no such table:
	// sessions". That is the flake this test produced under load, and a
	// two-connection probe reproduces it from the DSN alone.
	//
	// SetMaxOpenConns(1) stays as well, matching every other in-memory sqlite
	// test here: with cache=shared the database lives only while a connection
	// to it is open, so a pool that drains to zero takes the schema with it.
	db, err := sql.Open("sqlite3", "file:uie2e?mode=memory&cache=shared")
	if err != nil {
		t.Skipf("sqlite3 driver: %v", err)
	}
	db.SetMaxOpenConns(1)

	for _, ddl := range []string{
		`CREATE TABLE users (
			id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL,
			password_hash TEXT NOT NULL, roles TEXT, password_set BOOLEAN DEFAULT FALSE,
			created_at TEXT, updated_at TEXT
		)`,
		`CREATE TABLE sessions (
			id TEXT PRIMARY KEY,
			token TEXT NOT NULL UNIQUE, user_id TEXT NOT NULL,
			created_at TEXT, expires_at TEXT,
			two_factor_verified BOOLEAN DEFAULT FALSE,
			pending_two_factor BOOLEAN DEFAULT FALSE
		)`,
		`CREATE TABLE logs (
			id TEXT PRIMARY KEY, user_id TEXT NOT NULL,
			notes TEXT, created_at TEXT, updated_at TEXT
		)`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("ddl: %v", err)
		}
	}

	userStore := auth.NewEntityUserStore(db, "users")
	sessionStore := auth.NewEntitySessionStore(db, "sessions")
	mgr := auth.New(auth.AuthConfig{
		JWTSecret:     "ui-e2e-secret",
		UserStore:     userStore,
		SessionStore:  sessionStore,
		DevMode:       true,
		SessionTTL:    time.Hour,
		SessionCookie: "ui_session",
	})
	mgr.Use(auth.NewCorePlugin())

	app := framework.NewApp(framework.WithDB(db))
	app.RegisterBattery(mgr)

	// Auto-private auth entities; owner-scoped logs.
	app.Entity("users", auth.UserEntityConfig())
	app.Entity("sessions", auth.SessionEntityConfig())
	// Mount logs CRUD under /api so tests use /api/logs (matches what
	// real apps do via app.Group("/api"); routegroup makes the path
	// explicit instead of /logs at the root).
	api := app.Group("/api")
	app.GroupEntity(api, "logs", entity.EntityConfig{Fields: []schema.Field{
		{Name: "user_id", Type: schema.String, Required: true},
		{Name: "notes", Type: schema.String},
	}, Scope: &entity.ScopeConfig{OwnerField: "user_id"},
	})

	// Mount session middleware so cookie → user in ctx.
	// (router.Middleware is an alias of core/middleware.Middleware, so
	// auth.SessionMiddleware's return value is usable directly; the
	// wrapper below predates the aliasing and is redundant but harmless.)
	sm := auth.SessionMiddleware(mgr)
	app.Use(func(next http.Handler) http.Handler { return sm(next) })

	// Login HTML page (form-encoded, must trigger the runtime's
	// form interceptor → 303 → Location follow).
	app.Router().Get("/login", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		errMsg := r.URL.Query().Get("error")
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html>
<html><head><title>Login</title></head><body>
  <h1 id="login-page">Login</h1>
  %s
  <form id="loginform" action="/auth/login" method="POST" enctype="application/x-www-form-urlencoded">
    <input id="email" name="email" type="email">
    <input id="password" name="password" type="password">
    <input id="next" name="next" type="hidden" value="%s">
    <button id="submit" type="submit">Sign in</button>
  </form>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`,
			conditionalErrorBlock(errMsg),
			html.EscapeString(r.URL.Query().Get("next")))
	}))

	app.Router().Get("/register", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html>
<html><head><title>Register</title></head><body>
  <h1 id="register-page">Register</h1>
  <form id="regform" action="/auth/register" method="POST" enctype="application/x-www-form-urlencoded">
    <input id="email" name="email" type="email">
    <input id="password" name="password" type="password">
    <input id="next" name="next" type="hidden" value="%s">
    <button id="submit" type="submit">Create account</button>
  </form>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`,
			html.EscapeString(r.URL.Query().Get("next")))
	}))

	// Dashboard renders the current user's email + their logs (server-side).
	// Used as the post-login destination so we can assert SessionMiddleware
	// loaded the user and OwnerField scoped the read.
	app.Router().Get("/dashboard", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := auth.GetCurrentUser(r.Context())
		if u == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		rows, err := db.QueryContext(r.Context(),
			`SELECT notes FROM logs WHERE user_id = ? ORDER BY id`, u.GetID())
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer rows.Close()
		var items []string
		for rows.Next() {
			var n string
			rows.Scan(&n)
			items = append(items, n)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate rows: %v", err)
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><body>
  <h1 id="dashboard">Welcome %s</h1>
  <span id="user-email">%s</span>
  <ul id="logs">%s</ul>
  <form id="addlog" action="/api/logs" method="POST" enctype="application/json">
    <input id="notes" name="notes" type="text">
    <button id="addlog-submit" type="submit">Add</button>
  </form>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`,
			html.EscapeString(u.GetEmail()),
			html.EscapeString(u.GetEmail()),
			renderLogList(items))
	}))

	// Serve the runtime bundle.
	rtJS := uiruntime.MustRuntimeJS()
	app.Router().Get("/__gofastr/runtime.js", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(rtJS))
	}))
	// …and the split modules. RPC is demand-loaded, so a form with
	// enctype="application/json" needs /__gofastr/runtime/rpc.js to reach
	// its endpoint. uihost mounts this route for real apps; this fixture
	// hand-rolls its router and has to do the same.
	app.Router().Get("/__gofastr/runtime/{name}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(r.PathValue("name"), ".js")
		src, ok := uiruntime.Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(src))
	}))

	// Fire battery/plugin Init so auth routes (/auth/login etc.) mount.
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}

	srv := httptest.NewServer(app.Router())
	return &uiE2EApp{
		srv: srv, app: app, mgr: mgr, db: db,
		cleanup: func() {
			srv.Close()
			db.Close()
		},
	}
}

func conditionalErrorBlock(msg string) string {
	if msg == "" {
		return ""
	}
	return `<div id="error-block">` + html.EscapeString(msg) + `</div>`
}

func renderLogList(items []string) string {
	var b strings.Builder
	for _, n := range items {
		b.WriteString(`<li class="log">`)
		b.WriteString(html.EscapeString(n))
		b.WriteString(`</li>`)
	}
	return b.String()
}

// ---- chromedp helpers ----

func newE2EChrome(t *testing.T, timeout ...time.Duration) context.Context {
	t.Helper()
	execPath := chromedptest.BrowserPath(t)
	opts := []chromedptest.Option{chromedptest.AllocatorOptions(chromedp.ExecPath(execPath))}
	if len(timeout) > 0 {
		opts = append(opts, chromedptest.Timeout(timeout[0]))
	}
	return chromedptest.Context(t, opts...)
}

// pageLoaded waits until the page that a click opened has loaded. The page
// shows before that, while its script still loads, and Chrome gives its
// nodes new ids once it has parsed all of it. A step that found its node
// before then fails with "No node with given id found". Navigate waits by
// itself. Wait for something that only the new page has first, or this
// sees the old page.
func pageLoaded() chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void](`document.readyState === 'complete'`, chromedp.WithPollingTimeout(10*time.Second))
}

// ---- TESTS ----

// TestUIE2E_OwnerScope_CrossUserIsolation is the headline browser
// assertion: two users register, each creates a log, neither can see
// the other's log via the dashboard. Anonymous /api/logs is rejected.
//
// This proves Groups A (OwnerField + SessionMiddleware) and B
// (form-encoded register/login + cookie + 303-follow) work end-to-end
// the way a real user exercises them.
func TestUIE2E_OwnerScope_CrossUserIsolation(t *testing.T) {
	fx := setupUIE2EApp(t)
	t.Cleanup(fx.cleanup)

	// ---- ALICE: register, add log via dashboard form ----
	alice := newE2EChrome(t)
	var aliceDashboard, aliceLogText string
	if err := chromedp.Do(alice,
		chromedp.Navigate(fx.URL()+"/register?next=/dashboard"),
		chromedp.WaitVisible(chromedp.ID(`register-page`)),
		chromedp.SendKeys(chromedp.ID(`email`), "alice@example.com"),
		chromedp.SendKeys(chromedp.ID(`password`), "hunter22"),
		chromedp.Click(chromedp.ID(`submit`)),
		// Register no longer auto-logs in (uniform anti-enumeration answer,
		// 2026-09-04): the 303 lands on /dashboard, which bounces to /login
		// without a next; sign in with the destination carried explicitly.
		chromedp.WaitVisible(chromedp.ID(`login-page`)),
		chromedp.Navigate(fx.URL()+"/login?next=/dashboard"),
		chromedp.WaitVisible(chromedp.ID(`login-page`)),
		chromedp.SendKeys(chromedp.ID(`email`), "alice@example.com"),
		chromedp.SendKeys(chromedp.ID(`password`), "hunter22"),
		chromedp.Click(chromedp.ID(`submit`)),
		chromedp.WaitVisible(chromedp.ID(`dashboard`)),
		pageLoaded(),
		chromedptest.Into(&aliceDashboard, chromedp.Text(chromedp.ID(`user-email`))),
		chromedp.SendKeys(chromedp.ID(`notes`), "alice-secret-log"),
		// The runtime posts the application/json form to /api/logs with
		// fetch and stays on the page, firing gofastr:formresult when the
		// response lands. Wait for that before reloading: a reload while
		// the POST is in flight cancels it, which a fixed sleep lost to
		// under a loaded pre-commit sweep.
		chromedp.Evaluate[chromedp.Void](`window.__addlog = null; document.addEventListener('gofastr:formresult', (e) => { window.__addlog = e.detail.ok; }, { once: true })`),
		chromedp.Click(chromedp.ID(`addlog-submit`)),
		chromedp.Poll[chromedp.Void](`window.__addlog === true`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Navigate(fx.URL()+"/dashboard"),
		chromedp.WaitVisible(chromedp.ID(`dashboard`)),
		chromedptest.Into(&aliceLogText, chromedp.Text(chromedp.ID(`logs`))),
	); err != nil {
		t.Fatalf("alice flow: %v", err)
	}
	if !strings.Contains(aliceDashboard, "alice@example.com") {
		t.Errorf("alice dashboard email = %q", aliceDashboard)
	}
	if !strings.Contains(aliceLogText, "alice-secret-log") {
		t.Errorf("alice log not visible on her own dashboard: %q", aliceLogText)
	}

	// ---- BOB: register via a separate browser context (fresh cookies) ----
	bob := newE2EChrome(t)
	var bobLogText string
	if err := chromedp.Do(bob,
		chromedp.Navigate(fx.URL()+"/register?next=/dashboard"),
		chromedp.WaitVisible(chromedp.ID(`register-page`)),
		chromedp.SendKeys(chromedp.ID(`email`), "bob@example.com"),
		chromedp.SendKeys(chromedp.ID(`password`), "hunter22"),
		chromedp.Click(chromedp.ID(`submit`)),
		// Register no longer auto-logs in (uniform anti-enumeration answer,
		// 2026-09-04): the 303 lands on /dashboard, which bounces to /login
		// without a next; sign in with the destination carried explicitly.
		chromedp.WaitVisible(chromedp.ID(`login-page`)),
		chromedp.Navigate(fx.URL()+"/login?next=/dashboard"),
		chromedp.WaitVisible(chromedp.ID(`login-page`)),
		chromedp.SendKeys(chromedp.ID(`email`), "bob@example.com"),
		chromedp.SendKeys(chromedp.ID(`password`), "hunter22"),
		chromedp.Click(chromedp.ID(`submit`)),
		chromedp.WaitVisible(chromedp.ID(`dashboard`)),
		pageLoaded(),
		chromedptest.Into(&bobLogText, chromedp.Text(chromedp.ID(`logs`))),
	); err != nil {
		t.Fatalf("bob flow: %v", err)
	}
	if strings.Contains(bobLogText, "alice-secret-log") {
		t.Errorf("CROSS-USER LEAK in browser: bob's dashboard shows alice's log: %q", bobLogText)
	}
}

// TestUIE2E_OwnerScope_AnonymousBypassRejected pins the security P0 fix
// at the browser level: an anonymous (no-cookie) request to a CRUD
// route on an OwnerField entity must 401, never return rows.
func TestUIE2E_OwnerScope_AnonymousBypassRejected(t *testing.T) {
	fx := setupUIE2EApp(t)
	t.Cleanup(fx.cleanup)

	// Seed a log directly so there's something to potentially leak.
	if _, err := fx.db.Exec(
		`INSERT INTO logs (id, user_id, notes) VALUES ('seeded', 'someone', 'secret-bytes')`,
	); err != nil {
		t.Fatal(err)
	}

	ctx := newE2EChrome(t)
	var result struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
	}
	if err := chromedp.Do(ctx,
		// Use fetch from a blank page to hit the JSON endpoint with no cookies.
		chromedp.Navigate(fx.URL()+"/login"), // any same-origin page
		chromedp.WaitVisible(chromedp.ID(`login-page`)),
		chromedptest.EvalInto(`(async () => {
			const r = await fetch('/api/logs', { credentials: 'omit' });
			return { status: r.status, body: await r.text() };
		})()`, &result, chromedp.EvalAwaitPromise),
	); err != nil {
		t.Fatalf("anonymous probe: %v", err)
	}
	if result.Status != http.StatusUnauthorized {
		t.Errorf("anonymous /api/logs status = %d, want 401", result.Status)
	}
	if strings.Contains(result.Body, "secret-bytes") {
		t.Errorf("anonymous response leaked seeded row: %q", result.Body)
	}
}

// TestUIE2E_AuthForm_LoginRedirectFollowed pins the form-encoded auth
// happy path end-to-end through a browser: register a user (303), open
// /login, type credentials, submit (303 → /dashboard), confirm the
// SessionMiddleware loaded the user into ctx by rendering their email.
//
// This is the headline assertion the wtf-do-i-eat feedback was about:
// "page should navigate after form submit, not stay stuck on login."
func TestUIE2E_AuthForm_LoginRedirectFollowed(t *testing.T) {
	fx := setupUIE2EApp(t)
	t.Cleanup(fx.cleanup)

	// Seed the user (form-register also works but is covered by the
	// other test; here we want to test login specifically).
	hash, err := auth.HashPassword("hunter22")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.NewEntityUserStore(fx.db, "users").CreateUser(
		context.Background(), "happy@example.com", hash, []string{"user"},
	); err != nil {
		t.Fatal(err)
	}

	ctx := newE2EChrome(t)
	var afterLogin string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(fx.URL()+"/login?next=/dashboard"),
		chromedp.WaitVisible(chromedp.ID(`login-page`)),
		chromedp.SendKeys(chromedp.ID(`email`), "happy@example.com"),
		chromedp.SendKeys(chromedp.ID(`password`), "hunter22"),
		chromedp.Click(chromedp.ID(`submit`)),
		chromedp.WaitVisible(chromedp.ID(`dashboard`)),
		pageLoaded(),
		chromedptest.Into(&afterLogin, chromedp.Text(chromedp.ID(`user-email`))),
	); err != nil {
		t.Fatalf("login flow: %v (the runtime form interceptor's Location-follow path is broken)", err)
	}
	if !strings.Contains(afterLogin, "happy@example.com") {
		t.Errorf("dashboard didn't show the logged-in user: %q (SessionMiddleware probably didn't load the user from cookie)", afterLogin)
	}
}

// TestUIE2E_AuthForm_LoginFailureShowsError pins the failure-path
// flow: wrong password → server 303s back to /login with ?error=
// → runtime follows the redirect → page renders the error block.
// This is the user-visible counterpart to the unit-tested
// writeFormAuthError logic; chromedp confirms the full chain
// (server emits, runtime follows, page re-renders).
func TestUIE2E_AuthForm_LoginFailureShowsError(t *testing.T) {
	fx := setupUIE2EApp(t)
	t.Cleanup(fx.cleanup)

	// Seed a real user; the test submits the WRONG password.
	hash, err := auth.HashPassword("correct-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.NewEntityUserStore(fx.db, "users").CreateUser(
		context.Background(), "victim@example.com", hash, []string{"user"},
	); err != nil {
		t.Fatal(err)
	}

	ctx := newE2EChrome(t)
	// Direct fetch, same as the runtime's form interceptor would do
	// internally, but we capture the redirect URL explicitly. This
	// proves the SERVER side (writeFormAuthError + safeReferer +
	// loginHandler form path) works end-to-end through a real browser
	// without depending on the runtime's window.location.assign chain
	// (which we already cover in TestUIE2E_AuthForm_LoginRedirectFollowed).
	var probe struct {
		Status     int    `json:"status"`
		FinalURL   string `json:"finalUrl"`
		Redirected bool   `json:"redirected"`
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(fx.URL()+"/login"),
		chromedp.WaitVisible(chromedp.ID(`login-page`)),
		chromedptest.EvalInto(`(async () => {
			const params = new URLSearchParams();
			params.append('email', 'victim@example.com');
			params.append('password', 'wrong-password');
			const r = await fetch('/auth/login', {
				method: 'POST',
				headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
				body: params,
				credentials: 'same-origin',
				redirect: 'follow',
				referrerPolicy: 'no-referrer-when-downgrade', // force include Referer for HTTP same-origin
			});
			return { status: r.status, finalUrl: r.url, redirected: r.redirected };
		})()`, &probe, chromedp.EvalAwaitPromise),
	); err != nil {
		t.Fatalf("login failure probe: %v", err)
	}

	if !probe.Redirected {
		t.Fatalf("expected redirect on bad creds; got status=%d finalUrl=%q", probe.Status, probe.FinalURL)
	}
	if !strings.Contains(probe.FinalURL, "error=invalid_credentials") {
		t.Errorf("redirect URL missing error code: %q", probe.FinalURL)
	}
}

// TestUIE2E_AuthForm_BackslashRedirectBlocked pins the security P1 fix
// at the browser layer: a malicious next=/\evil.example must NOT
// navigate the browser cross-origin. The server's successRedirect
// strips backslash-prefixed targets back to "/", and the test asserts
// the actual URL the browser lands on after login.
func TestUIE2E_AuthForm_BackslashRedirectBlocked(t *testing.T) {
	fx := setupUIE2EApp(t)
	t.Cleanup(fx.cleanup)

	hash, err := auth.HashPassword("hunter22")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.NewEntityUserStore(fx.db, "users").CreateUser(
		context.Background(), "victim@example.com", hash, []string{"user"},
	); err != nil {
		t.Fatal(err)
	}

	ctx := newE2EChrome(t)
	var finalURL string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(fx.URL()+`/login?next=%2F%5Cevil.example%2Fphish`),
		chromedp.WaitVisible(chromedp.ID(`login-page`)),
		chromedp.SendKeys(chromedp.ID(`email`), "victim@example.com"),
		chromedp.SendKeys(chromedp.ID(`password`), "hunter22"),
		chromedp.Click(chromedp.ID(`submit`)),
		// Wait for navigation away from /login, the redirect should
		// land on "/", not on the attacker URL. Sleep is a backstop;
		// the URL check below is what proves the outcome.
		chromedp.Sleep(800*time.Millisecond),
		chromedptest.Into(&finalURL, chromedp.Location()),
	); err != nil {
		t.Fatalf("login: %v", err)
	}

	// Parse the URL to check the HOST, "evil.example" appearing in
	// the query string of a same-origin URL is fine (that's the
	// original ?next= parameter still attached to /login). The bypass
	// would be the HOST being different from the test server's host.
	u, err := url.Parse(finalURL)
	if err != nil {
		t.Fatalf("parse final URL: %v", err)
	}
	srvURL, _ := url.Parse(fx.URL())
	if !strings.EqualFold(u.Host, srvURL.Host) {
		t.Fatalf("CROSS-ORIGIN REDIRECT OCCURRED, open-redirect bypass: host=%q want %q (full URL: %q)",
			u.Host, srvURL.Host, finalURL)
	}
}

// TestUIE2E_CSRF_FormHiddenFieldRoundtrip pins the full hidden-field
// CSRF flow end-to-end in a browser:
//   - GET /csrf-form sets the auth_csrf cookie and renders an HTML form
//     with auth.CSRFInputHTML(r) injected as a hidden _csrf input.
//   - Browser submits the form via the runtime's form interceptor;
//     the CSRF middleware accepts the body-field token + cookie match.
//   - A second test submits with the hidden input stripped → 403.
func TestUIE2E_CSRF_FormHiddenFieldRoundtrip(t *testing.T) {
	fx := setupUIE2EApp(t)
	t.Cleanup(fx.cleanup)

	// Mount a CSRF-protected POST endpoint + an HTML page that embeds
	// the CSRFInputHTML helper.
	csrfMW := auth.CSRF()
	fx.app.Router().Get("/csrf-form", http.HandlerFunc(csrfMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html><body>
  <h1 id="csrf-page">CSRF form</h1>
  <form id="csrfform" action="/csrf-submit" method="POST" enctype="application/x-www-form-urlencoded">
    %s
    <input id="payload" name="payload" type="text" value="ok">
    <button id="submit" type="submit">Send</button>
  </form>
  <span id="result"></span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`, string(auth.CSRFInputHTML(r)))
	})).ServeHTTP))
	fx.app.Router().Post("/csrf-submit", http.HandlerFunc(csrfMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Successful path: redirect back to a confirmation page.
		http.Redirect(w, r, "/csrf-ok", http.StatusSeeOther)
	})).ServeHTTP))
	fx.app.Router().Get("/csrf-ok", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html><body><h1 id="csrf-ok">accepted</h1></body></html>`)
	}))

	// Path 1: legitimate submit with the hidden field, must land on /csrf-ok.
	ctx := newE2EChrome(t)
	if err := chromedp.Do(ctx,
		chromedp.Navigate(fx.URL()+"/csrf-form"),
		chromedp.WaitVisible(chromedp.ID(`csrf-page`)),
		chromedp.Click(chromedp.ID(`submit`)),
		chromedp.WaitVisible(chromedp.ID(`csrf-ok`)),
	); err != nil {
		t.Fatalf("legitimate CSRF form submit failed: %v", err)
	}

	// Path 2: strip the hidden field, submit again, must 403.
	var status int
	if err := chromedp.Do(ctx,
		chromedp.Navigate(fx.URL()+"/csrf-form"),
		chromedp.WaitVisible(chromedp.ID(`csrf-page`)),
		chromedptest.EvalInto(`(async () => {
			const f = document.getElementById('csrfform');
			const hidden = f.querySelector('input[name="_csrf"]');
			if (hidden) hidden.remove();
			const fd = new FormData(f);
			const params = new URLSearchParams();
			fd.forEach((v, k) => params.append(k, v));
			const r = await fetch(f.action, {
				method: 'POST',
				headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
				body: params,
				credentials: 'same-origin',
			});
			return r.status;
		})()`, &status, chromedp.EvalAwaitPromise),
	); err != nil {
		t.Fatalf("stripped CSRF probe: %v", err)
	}
	if status != http.StatusForbidden {
		t.Errorf("CSRF-stripped POST status = %d, want 403", status)
	}
}

// whoseScreen says whose page it is.
type whoseScreen struct{ at string }

func (s whoseScreen) Render() render.HTML { return s.RenderCtx(context.Background()) }

func (s whoseScreen) RenderCtx(ctx context.Context) render.HTML {
	return render.HTML(`<p id="at">` + s.at + `</p><p id="who">` + userID(ctx) + `</p>`)
}

// setupShellsApp is two pages in one shell and one in another. An outlet
// hands navigation to the envelope module.
func setupShellsApp(t *testing.T, outlet bool) *tabsApp {
	t.Helper()
	fx := &tabsApp{liveBoard: &liveBoard{t: t}, ids: map[string]string{}}
	fx.db = fx.authDB()
	a := framework.NewApp(framework.WithDB(fx.db), framework.WithSecret(strings.Repeat("s", 32)))
	a.RegisterBattery(fx.mgr)
	a.Entity("users", auth.UserEntityConfig())
	a.Entity("sessions", auth.SessionEntityConfig())
	a.Use(auth.SessionMiddleware(fx.mgr))
	spec := uiapp.LayoutSpec{}
	aside := uiapp.NewOutlet("aside")
	if outlet {
		spec.Outlets = []*uiapp.Outlet{aside}
	}
	work := uiapp.NewLayout("work", spec, func(_ context.Context, l *uiapp.LayoutTree) render.HTML {
		if outlet {
			return render.Join(l.Primary(), l.Place(aside))
		}
		return l.Primary()
	})
	door := uiapp.NewLayout("door", uiapp.LayoutSpec{}, func(_ context.Context, l *uiapp.LayoutTree) render.HTML { return l.Primary() })
	ui := uiapp.NewApp("shells")
	ui.RegisterScreen(uiapp.NewScreen("/a1", whoseScreen{"/a1"}).WithTitle("A1"), work)
	ui.RegisterScreen(uiapp.NewScreen("/a2", whoseScreen{"/a2"}).WithTitle("A2"), work)
	ui.RegisterScreen(uiapp.NewScreen("/door", whoseScreen{"/door"}).WithTitle("Door"), door)
	a.Mount(uihost.New(ui))
	if err := a.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	fx.srv = httptest.NewServer(a.Router())
	t.Cleanup(fx.srv.Close)
	return fx
}

// One person signs in over another without a page load and moves through a
// page in another shell: no page cached for the one before is shown.
func TestViewerE2E_AShellChangeDropsThePagesOfTheViewerBefore(t *testing.T) {
	for name, outlet := range map[string]bool{"router": false, "envelope": true} {
		t.Run(name, func(t *testing.T) {
			const alice, bob = "alice@example.test", "bob@example.test"
			fx := setupShellsApp(t, outlet)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			visit := func(path, email string) {
				t.Helper()
				chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('`+path+`')`))
				fx.until(ctx, `document.getElementById('at')?.textContent === '`+path+`'`)
				if got := fx.eval(ctx, `document.getElementById('who').textContent`); got != fx.ids[email] {
					t.Fatalf("SECURITY: %s shows the page of %s, want %s's (%s)", path, got, email, fx.ids[email])
				}
			}
			fx.become(ctx, alice)
			chromedptest.MustDo(t, ctx, chromedp.Navigate(fx.srv.URL+"/a1"))
			fx.until(ctx, `!!window.__gofastr?.navigate`)
			visit("/a2", alice)
			visit("/a1", alice)
			if got := fx.eval(ctx, `String(!!window.__gofastr.loadedModules?.envelope)`); got != fmt.Sprint(outlet) {
				t.Fatalf("envelope module loaded: %s, want %v", got, outlet)
			}
			fx.become(ctx, bob)
			visit("/door", bob)
			visit("/a1", bob)
			visit("/a2", bob)
		})
	}
}
