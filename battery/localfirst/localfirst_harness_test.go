package localfirst

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/DonaldMurillo/gofastr/battery/auth"
	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"
)

const (
	ana      = "ana@example.com"
	ben      = "ben@example.com"
	password = "correct horse battery" // not-a-secret: every test person signs up with it
)

var (
	building sync.Mutex
	logout   = ask{method: "POST", path: "/auth/logout", form: url.Values{}}
	note     = ask{method: "POST", path: "/note", fetch: true}
)

func init() { sql.Register("sqlite3-guarded", sqltest.GuardedSQLite()) }

func inBuild(browser bool) func() {
	building.Lock()
	if browser {
		os.Setenv("GOFASTR_WASM_HOST", "browser")
		os.Setenv("GOFASTR_SECRET", "a secret every browser of these tests keeps") // not-a-secret: for tests
	}
	return func() {
		os.Unsetenv("GOFASTR_WASM_HOST")
		os.Unsetenv("GOFASTR_SECRET")
		building.Unlock()
	}
}

func testID(i int) string    { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }
func pad(i, size int) string { return fmt.Sprintf("%06d", i) + strings.Repeat("x", size-6) }
func noErr(t testing.TB, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func try[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T { t.Helper(); noErr(t, err); return v }
}
func req(t testing.TB, ok bool, f string, a ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(f, a...)
	}
}
func chk(t testing.TB, ok bool, f string, a ...any) {
	t.Helper()
	if !ok {
		t.Errorf(f, a...)
	}
}
func kv(args ...any) map[string]any {
	m := make(map[string]any, len(args)/2)
	for i := 0; i+1 < len(args); i += 2 {
		m[args[i].(string)] = args[i+1]
	}
	return m
}
func sm(args ...string) map[string]string {
	m := make(map[string]string, len(args)/2)
	for i := 0; i+1 < len(args); i += 2 {
		m[args[i]] = args[i+1]
	}
	return m
}

type homeScreen struct {
	component.ContextOnly
	b *Battery
}

func (h *homeScreen) RenderCtx(ctx context.Context) render.HTML {
	who := "nobody"
	if u := auth.GetCurrentUser(ctx); u != nil {
		who = u.GetEmail()
	}
	return html.Div(html.DivConfig{}, render.Text("signed in as "+who), h.b.Status(ctx), ui.SignOut(ui.SignOutConfig{Ctx: ctx}))
}

type half struct {
	app     *framework.App
	b       *Battery
	db      *sql.DB
	base    string
	mgr     *auth.AuthManager
	factors auth.TwoFAStore
}

type variant struct {
	fields           []schema.Field
	names            []string
	renames          map[string]string
	maxRows, maxSize int
	prompt           bool
	more             func(*framework.App, bool)
	opts             []framework.AppOption
	signIn           func(*Config, bool)
	session          middleware.Middleware
	csrf             func() middleware.Middleware
	base             string
}

func registerBaseEntities(app *framework.App, v variant) {
	app.Entity("lists", framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "name", Type: schema.String, Required: true}}})
	app.Entity("tasks", framework.EntityConfig{
		Scope: &entity.ScopeConfig{OwnerField: "user_id", SoftDelete: true}, Renames: v.renames,
		Fields: append([]schema.Field{
			{Name: "user_id", Type: schema.String}, {Name: "title", Type: schema.String, Required: true},
			{Name: "notes", Type: schema.Text}, {Name: "slug", Type: schema.String, Unique: true},
			{Name: "rank", Type: schema.Int, Max: new(100.0)}, {Name: "price", Type: schema.Decimal},
			{Name: "due_on", Type: schema.Date}, {Name: "status", Type: schema.Enum, Values: []string{"todo", "doing", "done"}, Default: "todo"},
			{Name: "done_at", Type: schema.Timestamp}, {Name: "list_id", Type: schema.Relation, To: "lists"},
		}, v.fields...),
		Relations: []entity.Relation{entity.BelongsTo("list", "lists", "list_id")},
		States: &entity.StatesConfig{Field: "status", Transitions: []entity.Transition{
			{Key: "begin", From: []string{"todo"}, To: "doing"},
			{Key: "finish", From: []string{"doing"}, To: "done", Stamp: "done_at"},
			{Key: "reopen", From: []string{"done"}, To: "todo"},
		}},
	})
	app.Entity("tags", framework.EntityConfig{
		Fields:   []schema.Field{{Name: "name", Type: schema.String, Required: true}},
		Exposure: &framework.ExposureConfig{Access: framework.AccessControl{Read: "tags:read", Create: "tags:write", Update: "tags:write", Delete: "tags:write"}},
	})
}

func tasksApp(conn *sql.DB, browser bool, v variant) (*half, error) {
	defer inBuild(browser)()
	app := framework.NewApp(append([]framework.AppOption{framework.WithDB(conn)}, v.opts...)...)
	registerBaseEntities(app, v)
	mgr := auth.New(auth.AuthConfig{DevMode: true, BasePath: v.base, UserStore: auth.NewEntityUserStore(conn, "auth_users"), SessionStore: auth.NewEntitySessionStore(conn, "auth_sessions")})
	factors := auth.NewMemoryTwoFAStore()
	factor := auth.NewTwoFAPlugin(auth.TwoFAConfig{Store: factors})
	mgr.Use(auth.NewCorePlugin().WithTwoFactorURL("/sign-in"))
	mgr.Use(factor)
	if err := mgr.Init(app); err != nil {
		return nil, err
	}
	if v.session == nil {
		v.session = auth.SessionMiddleware(mgr)
	}
	if v.csrf == nil {
		v.csrf = func() middleware.Middleware { return auth.CSRF(auth.WithCSRFAuthRoutes(mgr)) }
	}
	app.Use(v.session)
	app.Use(v.csrf())
	policy := framework.NewRolePolicy()
	policy.Grant("staff", "tags:read", "tags:write")
	policy.Grant("reader", "tags:read")
	app.Use(framework.AccessMiddleware(policy, func(ctx context.Context) []string {
		if u := auth.GetCurrentUser(ctx); u != nil {
			return u.GetRoles()
		}
		return nil
	}))
	names := v.names
	if names == nil {
		names = []string{"lists", "tasks", "tags"}
	}
	cfg := Config{Entities: names, SignInPath: "/sign-in", ChangesPath: "/changes", Auth: mgr, MaxRows: v.maxRows, MaxBytes: v.maxSize, Online: []string{"/online"}}
	if v.signIn != nil {
		v.signIn(&cfg, browser)
	}
	b := New(cfg)
	site := uiapp.NewApp("Tasks").WithTheme(theme.Default())
	site.Register("/", &homeScreen{b: b}, nil)
	site.Register("/changes", ChangesScreen(b), nil)
	app.Mount(uihost.New(site))
	says := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := "nobody"
		if u := auth.GetCurrentUser(r.Context()); u != nil {
			who = u.GetEmail()
		}
		_, _ = io.WriteString(w, who)
	})
	app.Router().Post("/online", says)
	app.Router().Put("/online", says)
	app.Router().Post("/note", says)
	app.Router().Get("/vault", factor.RequireTwoFA()(says))
	if v.more != nil {
		v.more(app, browser)
	}
	app.RegisterBattery(b)
	return &half{app: app, b: b, db: conn, mgr: mgr, factors: factors}, nil
}

func owned(name string, states *entity.StatesConfig, exposure *framework.ExposureConfig, more ...schema.Field) variant {
	return variant{names: []string{name}, more: func(app *framework.App, _ bool) {
		app.Entity(name, framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "user_id"}, States: states, Exposure: exposure,
			Fields: append([]schema.Field{{Name: "user_id", Type: schema.String}, {Name: "title", Type: schema.String}}, more...)})
	}}
}

func onServer(f func(w http.ResponseWriter, r *http.Request, next http.Handler)) variant {
	return variant{more: func(app *framework.App, browser bool) {
		if !browser {
			app.WrapServer(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f(w, r, next) })
			})
		}
	}}
}

func (h *half) serve(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	noErr(t, err)
	ready, served := make(chan struct{}), make(chan error, 1)
	h.app.OnReady(func(string) { close(ready) })
	go func() { served <- h.app.Serve(ln) }()
	select {
	case <-ready:
	case err := <-served:
		t.Fatalf("serve: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the app did not start")
	}
	h.base = "http://" + ln.Addr().String()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = h.app.Shutdown(ctx)
		<-served
	})
}

func sqliteDB(t *testing.T) *sql.DB { return browserDB(t, "") }

func browserDB(t *testing.T, params string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite3-guarded", "file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "app.db"))+params)
	noErr(t, err)
	t.Cleanup(func() { conn.Close() })
	return conn
}

func onBoth(t *testing.T, fn func(*testing.T, *half)) { onBothWith(t, variant{}, fn) }

func onBothWith(t *testing.T, v variant, fn func(*testing.T, *half)) {
	run := func(open func(*testing.T) *sql.DB) func(*testing.T) {
		return func(t *testing.T) { fn(t, startServer(t, open(t), v)) }
	}
	t.Run("sqlite", run(sqliteDB))
	t.Run("postgres", run(pgtest.DB))
}

func pOnBoth(t *testing.T, fn func(*testing.T, *half)) { t.Parallel(); onBoth(t, fn) }
func pOnBothWith(t *testing.T, v variant, fn func(*testing.T, *half)) {
	t.Parallel()
	onBothWith(t, v, fn)
}

func startServer(t *testing.T, conn *sql.DB, v variant) *half {
	t.Helper()
	s, err := tasksApp(conn, false, v)
	noErr(t, err)
	s.serve(t)
	return s
}

type browser struct {
	t            *testing.T
	server, copy *half
	jar          *cookies
	net          *network
	page         string
	pages        int
	tokens       *sync.Map
	sent         int64
}

type cookies struct {
	mu                     sync.Mutex
	server, copies, shared map[string]string
}

func newCookies() *cookies {
	return &cookies{server: map[string]string{}, copies: map[string]string{}, shared: map[string]string{}}
}
func (c *cookies) SetCookies(_ *url.URL, set []*http.Cookie) { c.take(c.server, set) }
func (c *cookies) Cookies(*url.URL) []*http.Cookie           { return c.sent(c.server) }

func (c *cookies) take(own map[string]string, set []*http.Cookie) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range set {
		to := c.shared
		if k.HttpOnly || k.Name == "session_id" {
			to = own
		}
		if to[k.Name] = k.Value; k.MaxAge < 0 || !k.Expires.IsZero() && k.Expires.Before(time.Now()) {
			delete(to, k.Name)
		}
	}
}

func (c *cookies) sent(own map[string]string) (out []*http.Cookie) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for name, value := range c.shared {
		if _, hidden := own[name]; !hidden {
			out = append(out, &http.Cookie{Name: name, Value: value})
		}
	}
	for name, value := range own {
		out = append(out, &http.Cookie{Name: name, Value: value})
	}
	return out
}

type network struct {
	down, lost            atomic.Bool
	posts, calls, changes atomic.Int64
	onPost                func([]byte)
	saw                   func(*http.Response)
}

func (n *network) RoundTrip(r *http.Request) (*http.Response, error) {
	sync := r.Method == http.MethodPost && r.URL.Path == Path
	if sync {
		n.posts.Add(1)
	}
	if r.URL.Path == Path {
		n.calls.Add(1)
	}
	if n.down.Load() {
		return nil, errors.New("no connection")
	}
	var sent []byte
	if sync {
		sent, _ = io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(sent))
		if bytes.Contains(sent, []byte(`"ops":`)) {
			n.changes.Add(1)
		}
	}
	res, err := http.DefaultTransport.RoundTrip(r)
	if sync && n.onPost != nil {
		n.onPost(sent)
	}
	if err == nil && n.saw != nil {
		n.saw(res)
	}
	if err == nil && sync && n.lost.Load() {
		res.Body.Close()
		return nil, errors.New("the answer got lost")
	}
	return res, err
}

func (b *browser) offline() { b.net.down.Store(true) }
func (b *browser) online()  { b.net.down.Store(false) }

func openBrowser(t *testing.T, s *half) *browser {
	return openBrowserWith(t, s, sqliteDB(t), variant{})
}

func openBrowserWith(t *testing.T, s *half, conn *sql.DB, v variant) *browser {
	t.Helper()
	c, err := tasksApp(conn, true, v)
	noErr(t, err)
	b := &browser{t: t, server: s, copy: c, jar: newCookies(), net: &network{}, tokens: &sync.Map{}}
	c.app.InitPlugins()
	c.b.device.server, c.b.device.client = s.base, b.client()
	if !v.prompt {
		c.b.device.delay = time.Hour
	}
	c.serve(t)
	return b
}

func (b *browser) client() *http.Client {
	return &http.Client{Jar: b.jar, Transport: b.net, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
func (b *browser) sender(a ask) *http.Client {
	c := b.client()
	if a.fetch {
		c.CheckRedirect = nil
	}
	return c
}

func (b *browser) tell(path string, answered bool) {
	b.t.Helper()
	if path == "" {
		return
	}
	r, err := http.NewRequest(http.MethodPost, b.copy.base+path, nil)
	noErr(b.t, err)
	r.Header.Set(answeredHeader, map[bool]string{true: "yes", false: "no"}[answered])
	res, err := http.DefaultClient.Do(r)
	noErr(b.t, err)
	res.Body.Close()
	req(b.t, res.StatusCode == http.StatusNoContent, "tell: %d", res.StatusCode)
}

type answer struct {
	status      int
	body        string
	location    string
	fromNetwork bool
}

type ask struct {
	method, path, csrf, page, dest, header string
	form                                   url.Values
	json                                   any
	fetch, partial, crossSite              bool
	between                                func()
}

func (a ask) request(t *testing.T, base string) *http.Request {
	t.Helper()
	header := sm("Sec-Fetch-Site", "same-origin", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", a.dest, "X-CSRF-Token", a.csrf)
	var raw []byte
	switch {
	case a.form != nil:
		raw, header["Content-Type"] = []byte(a.form.Encode()), "application/x-www-form-urlencoded"
	case a.json != nil:
		raw, _ = json.Marshal(a.json)
		header["Content-Type"] = "application/json"
	}
	if a.crossSite {
		header["Sec-Fetch-Site"] = "cross-site"
	}
	if a.fetch {
		header["Sec-Fetch-Mode"] = "cors"
	}
	if a.partial {
		header["X-Gofastr-Navigate"] = "1"
	}
	if name, value, ok := strings.Cut(a.header, "="); ok {
		header[name] = value
	}
	r, err := http.NewRequest(a.method, base+a.path, bytes.NewReader(raw))
	noErr(t, err)
	for name, v := range header {
		if v != "" {
			r.Header.Set(name, v)
		}
	}
	return r
}

func (b *browser) do(a ask) answer {
	b.t.Helper()
	if a.method == "" {
		a.method = http.MethodGet
	}
	page := a.page
	if page == "" {
		page = b.page
	}
	token, _ := b.tokens.Load(page)
	a = a.withToken(token)
	r := a.request(b.t, b.copy.base)
	for _, c := range b.jar.sent(b.jar.copies) {
		r.AddCookie(c)
	}
	if !a.fetch {
		b.pages++
		page = fmt.Sprintf("%p-%d", b, b.pages)
		b.page = page
	}
	r.Header.Set(pageHeader, page)
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(r)
	noErr(b.t, err)
	res, fromNetwork := b.passOn(a, res)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	noErr(b.t, err)
	if !fromNetwork {
		b.jar.take(b.jar.copies, res.Cookies())
	}
	b.keepToken(a, page, token, res.StatusCode, string(body))
	return answer{status: res.StatusCode, body: string(body), location: res.Header.Get("Location"), fromNetwork: fromNetwork}
}

func (b *browser) passOn(a ask, res *http.Response) (_ *http.Response, fromNetwork bool) {
	if res.Header.Get(answerHeader) != "network" {
		return res, false
	}
	if a.between != nil {
		a.between()
	}
	on := a.request(b.t, b.server.base)
	if token := res.Header.Get(csrfHeader); token != "" {
		on.Header.Set("X-CSRF-Token", token)
	}
	tell := res.Header.Get(tellHeader)
	if sent, err := b.sender(a).Do(on); err == nil {
		res.Body.Close()
		res, fromNetwork = sent, true
	}
	b.tell(tell, fromNetwork || a.fetch)
	return res, fromNetwork
}

func (b *browser) keepToken(a ask, page string, before any, status int, body string) {
	if own := csrfMeta(body); own != "" && (!a.fetch || a.partial) {
		b.tokens.Store(page, own)
	} else if !a.fetch && status == http.StatusSeeOther {
		b.tokens.Store(page, before)
	}
}

func (a ask) withToken(held any) ask {
	token, _ := held.(string)
	switch {
	case a.method == http.MethodGet || a.csrf != "" || token == "" || a.crossSite:
	case a.fetch:
		a.csrf = token
	default:
		form := url.Values{"_csrf": {token}}
		maps.Copy(form, a.form)
		a.form = form
	}
	return a
}

func csrfMeta(page string) string {
	_, after, _ := strings.Cut(page, `name="csrf-token" content="`)
	token, _, _ := strings.Cut(after, `"`)
	return token
}

func (b *browser) serverToken() string {
	b.t.Helper()
	a := b.do(ask{path: "/", fetch: true, page: "a page of the server"})
	token := csrfMeta(a.body)
	req(b.t, token != "" && a.fromNetwork, "no server token: %d %s", a.status, a.body)
	return token
}

func (b *browser) land(path string) answer {
	b.t.Helper()
	for range 5 {
		if a := b.do(ask{path: path}); a.status != http.StatusSeeOther {
			return a
		} else {
			path = a.location
		}
	}
	b.t.Fatalf("too many redirects, last %s", path)
	return answer{}
}

func (b *browser) signIn(email string) { b.signInWhile(email, nil) }

func (b *browser) signInUnheard(email string) {
	base, err := url.Parse(b.server.base)
	noErr(b.t, err)
	b.jar.SetCookies(base, cookiesOf(b.t, b.server, email))
}

func (b *browser) signInWhile(email string, between func()) {
	b.t.Helper()
	a := b.do(ask{method: "POST", path: b.server.mgr.Config().BasePath + "/login", fetch: true, csrf: b.serverToken(), between: between, json: sm("email", email, "password", password)})
	req(b.t, a.status == http.StatusOK && a.fromNetwork, "sign in %s: %d %s net=%v", email, a.status, a.body, a.fromNetwork)
}

func pRun(t *testing.T, name string, fn func(*testing.T)) {
	t.Run(name, func(t *testing.T) { t.Parallel(); fn(t) })
}
func pServer(t *testing.T, vs ...variant) *half {
	t.Helper()
	t.Parallel()
	var v variant
	if len(vs) > 0 {
		v = vs[0]
	}
	return startServer(t, sqliteDB(t), v)
}
func pBothAna(t *testing.T, v variant, fn func(*testing.T, *half, *browser)) {
	t.Parallel()
	onBothWith(t, v, func(t *testing.T, s *half) { register(t, s, ana); fn(t, s, signedIn(t, s, ana, v)) })
}
func pAnaPair(t *testing.T, sv, bv variant) (*half, *browser) {
	t.Helper()
	t.Parallel()
	s := startServer(t, sqliteDB(t), sv)
	register(t, s, ana)
	return s, signedIn(t, s, ana, bv)
}
func (b *browser) offDel(e, id string) { b.t.Helper(); b.offline(); b.remove(e, id) }
func (b *browser) offDo(a ask) answer  { b.t.Helper(); b.offline(); return b.do(a) }
func (b *browser) offMove(e, id string, m ...string) {
	b.t.Helper()
	b.offline()
	b.transition(e, id, m...)
}
func (b *browser) sync()                         { b.t.Helper(); noErr(b.t, b.copy.b.Sync(b.t.Context())) }
func (b *browser) syncErr() error                { return b.copy.b.Sync(b.t.Context()) }
func (b *browser) syncOK()                       { b.t.Helper(); b.sync(); b.wantUnsent(0, 0) }
func (b *browser) syncRefused(n int)             { b.t.Helper(); b.sync(); b.wantUnsent(0, n) }
func (b *browser) onSync()                       { b.t.Helper(); b.online(); b.sync() }
func (b *browser) onSyncOK()                     { b.t.Helper(); b.online(); b.syncOK() }
func (b *browser) inSync(email string)           { b.t.Helper(); b.signIn(email); b.sync() }
func (b *browser) enter(email string)            { b.t.Helper(); b.signIn(email); b.sync(); b.visit() }
func (b *browser) home() answer                  { b.t.Helper(); return b.do(ask{path: "/"}) }
func (b *browser) changes() string               { b.t.Helper(); return b.do(ask{path: "/changes"}).body }
func (b *browser) add(e string, a ...any) string { b.t.Helper(); return b.create(e, kv(a...)) }
func (b *browser) addSync(e string, a ...any) string {
	b.t.Helper()
	id := b.create(e, kv(a...))
	b.sync()
	return id
}
func (b *browser) offAdd(e string, a ...any) string {
	b.t.Helper()
	b.offline()
	return b.create(e, kv(a...))
}
func (b *browser) mod(e, id string, a ...any)     { b.t.Helper(); b.patch(e, id, kv(a...)) }
func (b *browser) offMod(e, id string, a ...any)  { b.t.Helper(); b.offline(); b.patch(e, id, kv(a...)) }
func (b *browser) modSync(e, id string, a ...any) { b.t.Helper(); b.patch(e, id, kv(a...)); b.sync() }
func (b *browser) moveSync(e, id string, m ...string) {
	b.t.Helper()
	b.transition(e, id, m...)
	b.sync()
}
func (b *browser) wantBoth(s *half, table, col string, want map[string]string) {
	b.t.Helper()
	wantRows(b.t, b.copy, table, col, want)
	wantRows(b.t, s, table, col, want)
}
func (b *browser) upgrade(s *half, v variant) *browser {
	b.t.Helper()
	n := b.becomes(s, v)
	n.onSync()
	return n
}
func (b *browser) upgradeOK(s *half, v variant) *browser {
	b.t.Helper()
	n := b.becomes(s, v)
	n.onSyncOK()
	return n
}

func (b *browser) api(method, path string, body any) (int, map[string]any) {
	b.t.Helper()
	a := b.do(ask{method: method, path: path, fetch: true, json: body})
	var out map[string]any
	_ = json.Unmarshal([]byte(a.body), &out)
	if row, ok := out["data"].(map[string]any); ok {
		out = row
	}
	return a.status, out
}

func (b *browser) create(entity string, body map[string]any) string {
	b.t.Helper()
	status, row := b.api("POST", "/"+entity, body)
	req(b.t, status == http.StatusCreated, "create %s %v: %d %v", entity, body, status, row)
	return row["id"].(string)
}

func (b *browser) patch(entity, id string, body map[string]any) {
	b.t.Helper()
	status, row := b.api("PATCH", "/"+entity+"/"+id, body)
	req(b.t, status == http.StatusOK, "patch %s %s: %d %v", entity, id, status, row)
}

func (b *browser) remove(entity, id string) {
	b.t.Helper()
	status, row := b.api("DELETE", "/"+entity+"/"+id, nil)
	req(b.t, status == http.StatusNoContent || status == http.StatusOK, "delete %s %s: %d %v", entity, id, status, row)
}

func signedUp(t *testing.T, s *half, email string, roles ...string) *browser {
	t.Helper()
	register(t, s, email, roles...)
	return signedIn(t, s, email, variant{})
}

func signedIn(t *testing.T, s *half, email string, v variant) *browser {
	t.Helper()
	b := openBrowserWith(t, s, sqliteDB(t), v)
	b.enter(email)
	return b
}

func anaOn(t *testing.T, v variant) (*half, *browser) {
	t.Helper()
	s := startServer(t, sqliteDB(t), v)
	register(t, s, ana)
	return s, signedIn(t, s, ana, v)
}

func anaAndBen(t *testing.T, v variant) (*half, *browser) {
	t.Helper()
	s, b := anaOn(t, v)
	register(t, s, ben)
	return s, b
}

func pAna(t *testing.T, vs ...variant) (*half, *browser) {
	t.Helper()
	t.Parallel()
	var v variant
	if len(vs) > 0 {
		v = vs[0]
	}
	return anaOn(t, v)
}

func pAnaBen(t *testing.T, vs ...variant) (*half, *browser) {
	t.Helper()
	t.Parallel()
	var v variant
	if len(vs) > 0 {
		v = vs[0]
	}
	return anaAndBen(t, v)
}

func (b *browser) visit() {
	b.t.Helper()
	a := b.home()
	req(b.t, a.status == http.StatusOK && !a.fromNetwork, "not from copy: %d net=%v\n%s", a.status, a.fromNetwork, a.body)
}

func register(t *testing.T, s *half, email string, roles ...string) {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	page, err := c.Get(s.base + "/")
	noErr(t, err)
	raw, _ := io.ReadAll(page.Body)
	page.Body.Close()
	body, _ := json.Marshal(sm("email", email, "password", password))
	r, _ := http.NewRequest("POST", s.base+s.mgr.Config().BasePath+"/register", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", csrfMeta(string(raw)))
	res, err := c.Do(r)
	noErr(t, err)
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("register %s: %d %s", email, res.StatusCode, raw)
	}
	if len(roles) > 0 {
		s.setRoles(t, email, roles...)
	}
}

func (h *half) exec(t *testing.T, stmt string, args ...any) {
	t.Helper()
	_, err := h.db.Exec(stmt, args...)
	noErr(t, err)
}

func (h *half) setRoles(t *testing.T, email string, roles ...string) {
	t.Helper()
	raw, _ := json.Marshal(roles)
	h.exec(t, `UPDATE auth_users SET roles = $1 WHERE email = $2`, string(raw), email)
}

func (h *half) count(t *testing.T, tables ...string) (total int) {
	t.Helper()
	for _, table := range tables {
		var n int
		noErr(t, h.db.QueryRow(`SELECT count(*) FROM `+table).Scan(&n))
		total += n
	}
	return total
}

func (h *half) rows(t *testing.T, table, column string) map[string]string {
	t.Helper()
	where := ""
	if table == "tasks" {
		where = " WHERE deleted_at IS NULL"
	}
	rs, err := h.db.Query(fmt.Sprintf("SELECT id, %s FROM %s%s", column, table, where))
	noErr(t, err)
	defer rs.Close()
	out := map[string]string{}
	for rs.Next() {
		var id string
		var v any
		noErr(t, rs.Scan(&id, &v))
		if raw, ok := v.([]byte); ok {
			v = string(raw)
		}
		out[id] = fmt.Sprint(v)
	}
	noErr(t, rs.Err())
	return out
}

func wantRows(t *testing.T, h *half, table, column string, want map[string]string) {
	t.Helper()
	got := h.rows(t, table, column)
	chk(t, reflect.DeepEqual(got, want), "%s.%s = %v, want %v", table, column, got, want)
}

func (b *browser) loseAnswer() {
	b.t.Helper()
	b.online()
	before := b.net.changes.Load()
	b.net.lost.Store(true)
	req(b.t, b.syncErr() != nil && b.net.changes.Load() == before+1, "change not sent or answer arrived")
	b.offline()
	b.net.lost.Store(false)
}

func (old *browser) becomes(s *half, v variant) *browser {
	old.t.Helper()
	old.copy.b.device.stop()
	b := openBrowserWith(old.t, s, old.copy.db, v)
	b.jar, b.page, b.tokens = old.jar, old.page, old.tokens
	b.copy.b.device.client = b.client()
	b.offline()
	b.visit()
	return b
}

func (b *browser) decide(do, entity, id string) {
	b.t.Helper()
	list, err := b.copy.b.device.refusedChanges(b.t.Context())
	i := slices.IndexFunc(list, func(c refusedChange) bool { return c.Entity == entity && c.ID == id })
	req(b.t, err == nil && i >= 0, "%s %s missing: %v %v", entity, id, list, err)
	b.press(do, entity, id, max(list[i].last, list[i].lost))
}

func (b *browser) press(do, entity, id string, n int64) {
	b.t.Helper()
	form := url.Values{"entity": {entity}, "id": {id}, "do": {do}, "n": {strconv.FormatInt(n, 10)}}
	a := b.do(ask{method: "POST", path: Path + "/changes", form: form})
	req(b.t, a.status == http.StatusSeeOther && a.location == "/changes", "%s: %d to %q %s", do, a.status, a.location, a.body)
}

func (b *browser) mark() string {
	b.t.Helper()
	u, err := findUnsent(b.t.Context(), b.copy.db)
	noErr(b.t, err)
	return u.mark
}

func (b *browser) logoutForGood() answer {
	b.t.Helper()
	return b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{"discard": {b.mark()}}})
}

func (b *browser) transition(entity, id string, moves ...string) {
	b.t.Helper()
	for _, move := range moves {
		status, row := b.api("POST", "/"+entity+"/"+id+"/transitions/"+move, kv())
		req(b.t, status == http.StatusOK, "%s %s %s: %d %v", move, entity, id, status, row)
	}
}

func (b *browser) unsent() (int, int) {
	b.t.Helper()
	w, r, err := b.copy.b.device.unsent(b.t.Context())
	noErr(b.t, err)
	return w, r
}

func (b *browser) wantUnsent(waiting, refused int) {
	b.t.Helper()
	w, r := b.unsent()
	chk(b.t, w == waiting && r == refused, "unsent = %d/%d, want %d/%d", w, r, waiting, refused)
}

func contains(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		chk(t, strings.Contains(body, p), "%q not in:\n%s", p, body)
	}
}

// --- Battery setup & config tests ---

func TestConfigThatCannotWorkPanics(t *testing.T) {
	good := func() Config {
		return Config{Entities: []string{"tasks"}, SignInPath: "/sign-in", ChangesPath: "/changes"}
	}
	New(good())
	for want, change := range map[string]func(*Config){
		"Entities is empty":         func(c *Config) { c.Entities = nil },
		`names "tasks" twice`:       func(c *Config) { c.Entities = []string{"tasks", "tasks"} },
		"SignInPath":                func(c *Config) { c.SignInPath = "" },
		"ChangesPath":               func(c *Config) { c.ChangesPath = "changes" },
		"SignOutPath":               func(c *Config) { c.SignOutPath = "//elsewhere.example" },
		`Online path "/"`:           func(c *Config) { c.Online = []string{"/"} },
		"Every 1s is under 5s":      func(c *Config) { c.Every = time.Second },
		"MaxRows -1":                func(c *Config) { c.MaxRows = -1 },
		"MaxBytes -1":               func(c *Config) { c.MaxBytes = -1 },
		`Online path "admin" must`:  func(c *Config) { c.Online = []string{"admin"} },
		"Every -1s is under 5s":     func(c *Config) { c.Every = -time.Second },
		`SignInPath "https://a.b" `: func(c *Config) { c.SignInPath = "https://a.b" },
	} {
		cfg := good()
		change(&cfg)
		func() {
			defer func() {
				got, _ := recover().(string)
				chk(t, strings.Contains(got, want), "panic=%q want %q", got, want)
			}()
			New(cfg)
		}()
	}
}

func start(t *testing.T, cfg Config, prepare func(*framework.App), opts ...uihost.Option) (*framework.App, error) {
	t.Helper()
	app := framework.NewApp(framework.WithDB(sqliteDB(t)))
	prepare(app)
	app.Mount(uihost.New(uiapp.NewApp("Notes").WithTheme(theme.Default()), opts...))
	cfg.SignInPath, cfg.ChangesPath = "/sign-in", "/changes"
	return app, New(cfg).Init(app)
}

func TestEntityABrowserCannotCopyIsRefused(t *testing.T) {
	title := schema.Field{Name: "title", Type: schema.String}
	reg := func(cfg framework.EntityConfig) func(*framework.App) {
		return func(app *framework.App) { app.Entity("notes", cfg) }
	}
	with := func(fields ...schema.Field) func(*framework.App) {
		return reg(framework.EntityConfig{Fields: append(fields, title)})
	}
	token := schema.Field{Name: "token", Type: schema.String, Required: true, Hidden: true}
	unique := token
	unique.Unique = true
	number := schema.Field{Name: "number", Type: schema.String, Mask: func(context.Context, any) any { return "****" }}
	masked := number
	masked.Unique = true
	for want, prepare := range map[string]func(*framework.App){
		`"notes"`:             func(*framework.App) {},
		"CRUD routes are off": reg(framework.EntityConfig{Fields: []schema.Field{title}, Exposure: &framework.ExposureConfig{CRUD: new(false)}}),
		`route group "/admin"`: func(app *framework.App) {
			app.GroupEntity(app.Group("/admin"), "notes", framework.EntityConfig{Fields: []schema.Field{title}})
		},
		"Unmanaged":                   reg(framework.EntityConfig{Unmanaged: true, Fields: []schema.Field{{Name: "id", Type: schema.String}, title}}),
		`"main.notes" names a schema`: reg(framework.EntityConfig{Table: "main.notes", Fields: []schema.Field{title}}),
		`"archive.logs" names a schema`: func(app *framework.App) {
			app.Entity("logs", framework.EntityConfig{Table: "archive.logs", Fields: []schema.Field{title}})
			with()(app)
		},
		"the database numbers":                 with(schema.Field{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}),
		"has 2 columns":                        reg(framework.EntityConfig{PrimaryKey: []string{"book", "page"}, Fields: []schema.Field{{Name: "book", Type: schema.String, Required: true}, {Name: "page", Type: schema.String, Required: true}, title}}),
		"token is hidden, required and unique": with(unique),
		"hidden, required and unique":          reg(framework.EntityConfig{Fields: []schema.Field{token, title}, Indices: []entity.Index{{Columns: []string{"token"}, Unique: true}}}),
		"number is masked and unique":          with(masked),
		"masked and unique":                    reg(framework.EntityConfig{Fields: []schema.Field{number, title}, Indices: []entity.Index{{Columns: []string{"title", "number"}, Unique: true}}}),
		`labels points at "labels"`: func(app *framework.App) {
			app.Entity("labels", framework.EntityConfig{Fields: []schema.Field{title}})
			with(schema.Field{Name: "labels", Type: schema.Relation, To: "labels", Many: true})(app)
		},
		`the table "note_labels"`: func(app *framework.App) {
			app.Entity("labels", framework.EntityConfig{Fields: []schema.Field{title}})
			app.Entity("notes", framework.EntityConfig{Fields: []schema.Field{title}, Relations: []entity.Relation{entity.ManyToMany("labels", "labels", "note_labels", "note_id", "label_id")}})
		},
		"a database view": func(app *framework.App) {
			app.Entity("drafts", framework.EntityConfig{Fields: []schema.Field{title}})
			app.View(migrate.View{Name: "notes", Select: "SELECT id, title FROM drafts", Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "title", Type: schema.String}}})
		},
		`add "folders" to Entit`: func(app *framework.App) {
			app.Entity("folders", framework.EntityConfig{Fields: []schema.Field{title}})
			app.Entity("notes", framework.EntityConfig{Fields: []schema.Field{title, {Name: "folder_id", Type: schema.Relation, To: "folders"}}, Relations: []entity.Relation{entity.BelongsTo("folder", "folders", "folder_id")}})
		},
	} {
		_, err := start(t, Config{Entities: []string{"notes"}}, prepare)
		chk(t, err != nil && strings.Contains(err.Error(), want), "Init=%v want %q", err, want)
	}
}

func TestOwnerAndTenantNeedNotBeCopied(t *testing.T) {
	for column, scope := range map[string]*entity.ScopeConfig{"user_id": {OwnerField: "user_id"}, "tenant_id": {MultiTenant: true}} {
		_, err := start(t, Config{Entities: []string{"notes"}}, func(app *framework.App) {
			app.Entity("people", framework.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}})
			cfg := framework.EntityConfig{Scope: scope, Fields: []schema.Field{{Name: column, Type: schema.String, Hidden: true, Required: true}, {Name: "title", Type: schema.String}}, Indices: []entity.Index{{Columns: []string{column, "title"}, Unique: true}}}
			if scope.OwnerField != "" {
				cfg.Relations = []entity.Relation{entity.BelongsTo("user", "people", column)}
			}
			app.Entity("notes", cfg)
		})
		chk(t, err == nil, "%s: %v", column, err)
	}
}

func notes(app *framework.App) {
	app.Entity("notes", framework.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}})
}

func testBuild() fstest.MapFS {
	build := fstest.MapFS{}
	for _, n := range []string{"index.html", "404.html", "sw.js", "app-1a2b.wasmz"} {
		build[n] = &fstest.MapFile{Data: []byte("this is " + n)}
	}
	return build
}

func TestServerOffersTheBrowserBuild(t *testing.T) {
	app, err := start(t, Config{Entities: []string{"notes"}, Build: testBuild()}, notes)
	noErr(t, err)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		app.Router().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	for path, want := range map[string]struct{ cache, policy string }{
		"/sw.js":          {"no-cache", workerPolicy},
		"/app-1a2b.wasmz": {"public, max-age=31536000, immutable", ""},
	} {
		w := get(path)
		chk(t, w.Code == http.StatusOK && w.Body.String() == "this is "+path[1:] && w.Header().Get("Cache-Control") == want.cache && (want.policy == "" || w.Header().Get("Content-Security-Policy") == want.policy), "%s: %d", path, w.Code)
	}
	for _, path := range []string{"/index.html", "/404.html"} {
		chk(t, !strings.Contains(get(path).Body.String(), "this is"), "%s served", path)
	}
}

func TestBuildThatCannotBeOfferedStopsBoot(t *testing.T) {
	_, err := start(t, Config{Entities: []string{"notes"}, Build: fs.FS(fstest.MapFS{})}, notes)
	chk(t, err != nil && strings.Contains(err.Error(), "no sw.js"), "empty build: %v", err)
	_, err = start(t, Config{Entities: []string{"notes"}, Build: testBuild()}, notes, uihost.WithPWA(uihost.PWAConfig{}))
	chk(t, err != nil && strings.Contains(err.Error(), "WithPWA"), "WithPWA: %v", err)
}

func TestSignOutSparesTheCopyOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	register(t, s, ana)
	b := openBrowser(t, s)
	for _, tc := range []struct{ keep, want string }{{"", `"cache", "storage"`}, {"1", `"cache"`}} {
		b.signIn(ana)
		r, _ := http.NewRequest("POST", s.base+"/auth/logout", nil)
		r.Header.Set("X-CSRF-Token", b.serverToken())
		if tc.keep != "" {
			r.Header.Set(keepHeader, tc.keep)
		}
		res, err := b.client().Do(r)
		noErr(t, err)
		res.Body.Close()
		chk(t, res.StatusCode < 400 && res.Header.Get("Clear-Site-Data") == tc.want, "keep=%q: %d %q", tc.keep, res.StatusCode, res.Header.Get("Clear-Site-Data"))
	}
}

// --- Gate tests ---

type testGate struct {
	gate
	*testing.T
}

func (g *testGate) in() (context.Context, func()) {
	ctx, leave, err := g.enter(g.Context())
	noErr(g.T, err)
	return ctx, leave
}

func (g *testGate) shutNow(ctx context.Context) (func(), time.Duration, error) {
	start := time.Now()
	reopen, err := g.shut(ctx, gateGrace, gateLimit)
	return reopen, time.Since(start), err
}

func TestGateWaitsThenCancelsThenGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &testGate{T: t}
		_, leave := g.in()
		time.AfterFunc(time.Second, leave)
		reopen, took, err := g.shutNow(t.Context())
		chk(t, err == nil && took == time.Second, "ended: %v %v", err, took)
		entered := make(chan time.Time, 1)
		go func() { _, l := g.in(); entered <- time.Now(); l() }()
		opens := time.Now().Add(time.Second)
		time.Sleep(time.Second)
		reopen()
		chk(t, !(<-entered).Before(opens), "entered while shut")
		ctx, leave := g.in()
		context.AfterFunc(ctx, leave)
		reopen, took, err = g.shutNow(t.Context())
		chk(t, err == nil && took == gateGrace, "cancelled: %v %v", err, took)
		reopen()
		_, leave = g.in()
		_, took, err = g.shutNow(t.Context())
		chk(t, errors.Is(err, errBusy) && took == gateGrace+gateLimit, "stuck: %v %v", err, took)
		leave()
		g.in()
	})
}

func TestARequestCanShutTheGateItIsIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &testGate{T: t}
		own, leave := g.in()
		reopen, took, err := g.shutNow(own)
		chk(t, err == nil && took == 0, "own: %v %v", err, took)
		endOwn(own)
		chk(t, own.Err() != nil, "not cancelled")
		leave()
		waiting, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, _, err = g.enter(waiting)
		chk(t, errors.Is(err, context.DeadlineExceeded), "waiting: %v", err)
		reopen()
	})
}

// --- Device routing & lifecycle tests ---

func TestPagesComeFromTheServerUntilTheCopyIsReady(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	register(t, s, ana)
	b := openBrowser(t, s)
	a := b.home()
	req(t, a.fromNetwork && strings.Contains(a.body, "signed in as nobody"), "signed-out: net=%v", a.fromNetwork)
	b.signIn(ana)
	req(t, b.home().fromNetwork, "came from unready copy")
	serverPage := b.page
	b.sync()
	chk(t, b.do(ask{path: "/lists", fetch: true, page: serverPage}).fromNetwork, "server page went to copy")
	a = b.home()
	req(t, !a.fromNetwork && a.status == http.StatusOK, "net=%v status=%d", a.fromNetwork, a.status)
	contains(t, a.body, "signed in as "+ana, "All changes saved")
	chk(t, !b.do(ask{path: "/lists", fetch: true}).fromNetwork, "copy page went to server")
	a = b.do(ask{path: "/auth/me", fetch: true})
	chk(t, a.fromNetwork && a.status == http.StatusOK, "online path: net=%v %d", a.fromNetwork, a.status)
	b.offline()
	chk(t, b.home().status == http.StatusOK, "offline home")
	a = b.do(ask{path: "/sign-in"})
	chk(t, a.status == http.StatusServiceUnavailable && strings.Contains(a.body, "You are offline"), "offline sign-in: %d", a.status)
	b.visit()
}

func TestSecurity_CrossSiteWriteDoesNotReachTheCopy(t *testing.T) {
	_, b := pAna(t)
	for _, down := range []bool{false, true} {
		b.net.down.Store(down)
		for _, path := range []string{"/tasks", "/auth/logout", Path + "/sync", Path + "/changes"} {
			chk(t, b.do(ask{method: "POST", path: path, form: url.Values{"title": {"forged"}, "discard": {b.mark()}}, crossSite: true}).status >= 400, "cross-site %s", path)
		}
	}
	wantRows(t, b.copy, "tasks", "title", sm())
	chk(t, b.copy.b.device.now().User != nil, "signed out")
}

func TestTheCopySurvivesARestart(t *testing.T) {
	t.Parallel()
	s, conn := startServer(t, sqliteDB(t), variant{}), sqliteDB(t)
	register(t, s, ana)
	before := openBrowserWith(t, s, conn, variant{})
	before.enter(ana)
	id := before.offAdd("tasks", "title", "Milk")
	after := openBrowserWith(t, s, conn, variant{})
	after.jar, after.page, after.tokens = before.jar, before.page, before.tokens
	after.copy.b.device.client = after.client()
	after.offline()
	st, row := after.api("GET", "/tasks/"+id, nil)
	req(t, st == http.StatusOK && row["title"] == "Milk", "after restart: %d %v", st, row)
	after.visit()
	after.wantUnsent(1, 0)
	after.onSync()
	wantRows(t, s, "tasks", "title", sm(id, "Milk"))
}

func TestStylesAndScriptsAreServedWhileSignedOut(t *testing.T) {
	_, b := pAnaBen(t)
	runtime := ask{path: "/__gofastr/runtime.js", fetch: true, dest: "script"}
	open := runtime
	open.page = b.page
	b.offAdd("tasks", "title", "Milk")
	b.online()
	b.signIn(ben)
	req(t, b.home().status == http.StatusConflict, "expected 409")
	b.offline()
	for _, part := range []ask{runtime, open} {
		chk(t, b.do(part).status == http.StatusOK, "runtime %q", part.page)
	}
	req(t, b.do(logout).status == http.StatusServiceUnavailable, "offline logout")
	b.online()
	b.inSync(ana)
	b.offline()
	req(t, b.do(logout).status == http.StatusSeeOther, "sign out")
	a := b.do(runtime)
	chk(t, a.status == http.StatusOK && !a.fromNetwork, "offline runtime")
	chk(t, b.do(ask{path: "/tasks", fetch: true}).status == http.StatusServiceUnavailable, "tasks after logout")
	b.online()
	a = b.do(runtime)
	chk(t, a.status == http.StatusOK && a.fromNetwork, "online runtime")
}

func TestAnOpenPageHasTheCopySync(t *testing.T) {
	s, b := pAna(t)
	tick := ask{method: "POST", path: Path + "/sync", fetch: true}
	posts := b.net.posts.Load()
	req(t, b.do(tick).status == http.StatusNoContent && b.net.posts.Load() == posts, "idle tick")
	id := b.offAdd("tasks", "title", "Milk")
	b.online()
	req(t, b.do(tick).status == http.StatusNoContent, "tick after write")
	wantRows(t, s, "tasks", "title", sm(id, "Milk"))
	b.copy.b.device.synced.Store(nil)
	posts = b.net.posts.Load()
	b.do(tick)
	chk(t, b.net.posts.Load() > posts, "did not sync after reset")
}

func TestRowsFollowThePersonsRoles(t *testing.T) {
	t.Parallel()
	s := startServer(t, sqliteDB(t), variant{})
	tag := testID(1)
	s.exec(t, `INSERT INTO tags (id, name) VALUES ($1, 'red')`, tag)
	b := signedUp(t, s, ana)
	wantRows(t, b.copy, "tags", "name", sm())
	s.setRoles(t, ana, "reader")
	b.sync()
	wantRows(t, b.copy, "tags", "name", sm(tag, "red"))
	st, _ := b.api("GET", "/tags/"+tag, nil)
	chk(t, st == http.StatusOK, "GET tag: %d", st)
	s.setRoles(t, ana, "guest")
	b.sync()
	wantRows(t, b.copy, "tags", "name", sm())
}
