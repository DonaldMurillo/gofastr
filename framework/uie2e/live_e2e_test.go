package uie2e

// The live data client (core-ui/live) against the real server
// (framework/live) in a browser: a uihost page with a live region, a
// live field and write triggers, two people signed in through
// battery/auth, and every write going through the real mutation and
// sync endpoints. core-ui/live's own browser tests run against a fake
// server; this one proves the two halves agree.

import (
	"context"
	"database/sql"
	"fmt"
	"html"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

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
