package localfirst

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

const password = "correct horse battery" // not-a-secret: every test person signs up with it

// homeScreen prints who is signed in, the way any page of the app would see it.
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
	app  *framework.App
	b    *Battery
	db   *sql.DB
	base string
}

type variant struct {
	fields  []schema.Field    // more fields on tasks
	names   []string          // Entities, when not the usual two
	renames map[string]string // of tasks
	maxRows int
	maxSize int                                    // MaxBytes
	prompt  bool                                   // the browser syncs by itself after a write, not only when a test says so
	more    func(app *framework.App, browser bool) // before the battery is registered
	opts    []framework.AppOption
}

// tasksApp is one app: lists, their tasks, and tags anyone may read but only
// staff may write.
func tasksApp(conn *sql.DB, dir string, browser bool, v variant) (*half, error) {
	app := framework.NewApp(append([]framework.AppOption{framework.WithDB(conn)}, v.opts...)...)
	owned := func() *entity.ScopeConfig { return &entity.ScopeConfig{OwnerField: "user_id"} }
	app.Entity("lists", framework.EntityConfig{
		Scope:  owned(),
		Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "name", Type: schema.String, Required: true}},
	})
	tasks := owned()
	tasks.SoftDelete = true
	app.Entity("tasks", framework.EntityConfig{
		Scope: tasks, Renames: v.renames,
		Fields: append([]schema.Field{
			{Name: "user_id", Type: schema.String},
			{Name: "title", Type: schema.String, Required: true},
			{Name: "notes", Type: schema.Text},
			{Name: "slug", Type: schema.String, Unique: true},
			{Name: "rank", Type: schema.Int, Max: new(100.0)},
			{Name: "price", Type: schema.Decimal},
			{Name: "due_on", Type: schema.Date},
			{Name: "status", Type: schema.Enum, Values: []string{"todo", "doing", "done"}, Default: "todo"},
			{Name: "done_at", Type: schema.Timestamp},
			{Name: "list_id", Type: schema.Relation, To: "lists"},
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

	mgr := auth.New(auth.AuthConfig{DevMode: true,
		UserStore: auth.NewEntityUserStore(conn, "auth_users"), SessionStore: auth.NewEntitySessionStore(conn, "auth_sessions")})
	mgr.Use(auth.NewCorePlugin())
	if err := mgr.Init(app); err != nil {
		return nil, err
	}
	app.Use(auth.SessionMiddleware(mgr))
	app.Use(auth.CSRF(auth.WithDevCSRFKey(filepath.Join(dir, "csrf.key")), auth.WithCSRFAuthRoutes(mgr)))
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
	b := New(Config{Entities: names, SignInPath: "/sign-in", ChangesPath: "/changes", MaxRows: v.maxRows, MaxBytes: v.maxSize})
	b.inBrowser = browser
	site := uiapp.NewApp("Tasks").WithTheme(theme.Default())
	site.Register("/", &homeScreen{b: b}, nil)
	site.Register("/changes", ChangesScreen(b), nil)
	app.Mount(uihost.New(site))
	if v.more != nil {
		v.more(app, browser)
	}
	app.RegisterBattery(b)
	return &half{app: app, b: b, db: conn}, nil
}

// owned is an app with one entity of a person's own rows, each with a title.
func owned(name string, states *entity.StatesConfig, exposure *framework.ExposureConfig, more ...schema.Field) variant {
	return variant{names: []string{name}, more: func(app *framework.App, _ bool) {
		app.Entity(name, framework.EntityConfig{Scope: &entity.ScopeConfig{OwnerField: "user_id"}, States: states, Exposure: exposure,
			Fields: append([]schema.Field{{Name: "user_id", Type: schema.String}, {Name: "title", Type: schema.String}}, more...)})
	}}
}

// onServer puts f in front of the server's app.
func onServer(f func(w http.ResponseWriter, r *http.Request, next http.Handler)) variant {
	return variant{more: func(app *framework.App, browser bool) {
		if browser {
			return
		}
		app.WrapServer(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f(w, r, next) })
		})
	}}
}

func (h *half) serve(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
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

func sqliteDB(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite3", "file:"+filepath.ToSlash(filepath.Join(t.TempDir(), "app.db")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// onBoth runs fn against a server on each engine. A browser is always SQLite.
func onBoth(t *testing.T, fn func(t *testing.T, s *half)) { onBothWith(t, variant{}, fn) }

func onBothWith(t *testing.T, v variant, fn func(t *testing.T, s *half)) {
	run := func(open func(*testing.T) *sql.DB) func(t *testing.T) {
		return func(t *testing.T) { fn(t, startServer(t, open(t), v)) }
	}
	t.Run("sqlite", run(sqliteDB))
	t.Run("postgres", run(pgtest.DB))
}

func startServer(t *testing.T, conn *sql.DB, v variant) *half {
	t.Helper()
	s, err := tasksApp(conn, t.TempDir(), false, v)
	if err != nil {
		t.Fatal(err)
	}
	s.serve(t)
	return s
}

// browser is a visitor's browser: the server's cookies, this copy of the app,
// and sw.js between the page and both.
type browser struct {
	t      *testing.T
	server *half
	copy   *half
	jar    http.CookieJar
	net    *network
	page   string // the open page, "" for none
	pages  int
	sent   int64 // the changes made by hand, see raw
}

// network is the way to the server. down makes every request fail before it
// is sent, and lost makes a sync fail once the server has answered it.
type network struct {
	down, lost atomic.Bool
	posts      atomic.Int64      // syncs tried, sent or not
	calls      atomic.Int64      // the same and each time the copy asked who is signed in
	changes    atomic.Int64      // syncs sent with something to change
	onPost     func(sent []byte) // runs once the server has a sync, before its answer is back
	saw        func(*http.Response)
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
	t.Helper()
	return openBrowserWith(t, s, sqliteDB(t), variant{})
}

func openBrowserWith(t *testing.T, s *half, conn *sql.DB, v variant) *browser {
	t.Helper()
	c, err := tasksApp(conn, t.TempDir(), true, v)
	if err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	b := &browser{t: t, server: s, copy: c, jar: jar, net: &network{}}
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

// sender carries a request the copy passes on: a script's follows redirects.
func (b *browser) sender(a ask) *http.Client {
	c := b.client()
	if a.fetch {
		c.CheckRedirect = nil
	}
	return c
}

// tell says to the copy how a request it passed on ended, if it asked to know,
// as gofastrTell in internal/wasmhost/js/browser.js does.
func (b *browser) tell(path string, answered bool) {
	b.t.Helper()
	if path == "" {
		return
	}
	r, err := http.NewRequest(http.MethodPost, b.copy.base+path, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	r.Header.Set(answeredHeader, map[bool]string{true: "yes", false: "no"}[answered])
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	if res.Body.Close(); res.StatusCode != http.StatusNoContent {
		b.t.Fatalf("telling the copy how a request ended: %d", res.StatusCode)
	}
}

type answer struct {
	status      int
	body        string
	location    string
	fromNetwork bool
}

type ask struct {
	method, path string
	form         url.Values
	json         any
	fetch        bool   // a script's request, not a page visit
	csrf         string // sent as X-CSRF-Token
	page         string // a page id other than the open one
	crossSite    bool
	dest         string // Sec-Fetch-Dest
	between      func() // runs once the copy has passed the request on, before the server has it
}

func (a ask) request(t *testing.T, base string) *http.Request {
	t.Helper()
	header := map[string]string{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": a.dest, "X-CSRF-Token": a.csrf}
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
	r, err := http.NewRequest(a.method, base+a.path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range header {
		if v != "" {
			r.Header.Set(name, v)
		}
	}
	return r
}

// do is a request of the page as sw.js carries it.
func (b *browser) do(a ask) answer {
	b.t.Helper()
	if a.method == "" {
		a.method = http.MethodGet
	}
	r := a.request(b.t, b.copy.base)
	page := a.page
	if page == "" {
		page = b.page
	}
	if !a.fetch {
		b.pages++
		page = fmt.Sprintf("%p-%d", b, b.pages)
		b.page = page
	}
	r.Header.Set(pageHeader, page)
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := noFollow.Do(r)
	if err != nil {
		b.t.Fatal(err)
	}
	fromNetwork := false
	if res.Header.Get(answerHeader) == "network" {
		if a.between != nil {
			a.between()
		}
		tell := res.Header.Get(tellHeader)
		if sent, err := b.sender(a).Do(a.request(b.t, b.server.base)); err == nil {
			res.Body.Close()
			res, fromNetwork = sent, true
		}
		b.tell(tell, fromNetwork || a.fetch)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return answer{status: res.StatusCode, body: string(body), location: res.Header.Get("Location"), fromNetwork: fromNetwork}
}

// serverToken is the CSRF token a page the server rendered would hold.
func (b *browser) serverToken() string {
	b.t.Helper()
	a := b.do(ask{path: "/", fetch: true, page: "a page of the server"})
	_, after, ok := strings.Cut(a.body, `name="csrf-token" content="`)
	token, _, _ := strings.Cut(after, `"`)
	if !ok || !a.fromNetwork {
		b.t.Fatalf("no token on the server's page: %d %s", a.status, a.body)
	}
	return token
}

// land opens path and follows redirects, as a browser does.
func (b *browser) land(path string) answer {
	b.t.Helper()
	for range 5 {
		a := b.do(ask{path: path})
		if a.status != http.StatusSeeOther {
			return a
		}
		path = a.location
	}
	b.t.Fatalf("too many redirects, the last to %s", path)
	return answer{}
}

func (b *browser) signIn(email string) { b.signInWhile(email, nil) }

func (b *browser) signInWhile(email string, between func()) {
	b.t.Helper()
	a := b.do(ask{method: "POST", path: "/auth/login", fetch: true, csrf: b.serverToken(), between: between,
		json: map[string]string{"email": email, "password": password}})
	if a.status != http.StatusOK || !a.fromNetwork {
		b.t.Fatalf("sign in as %s: %d %s (from the server: %v)", email, a.status, a.body, a.fromNetwork)
	}
}

func (b *browser) sync() {
	b.t.Helper()
	if err := b.copy.b.Sync(b.t.Context()); err != nil {
		b.t.Fatalf("sync: %v", err)
	}
}

// api is a request of a script on the open page to the app's own JSON API.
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
	if status != http.StatusCreated {
		b.t.Fatalf("create %s %v: %d %v", entity, body, status, row)
	}
	return row["id"].(string)
}

func (b *browser) patch(entity, id string, body map[string]any) {
	b.t.Helper()
	if status, row := b.api("PATCH", "/"+entity+"/"+id, body); status != http.StatusOK {
		b.t.Fatalf("change %s %s to %v: %d %v", entity, id, body, status, row)
	}
}

func (b *browser) remove(entity, id string) {
	b.t.Helper()
	if status, row := b.api("DELETE", "/"+entity+"/"+id, nil); status != http.StatusNoContent && status != http.StatusOK {
		b.t.Fatalf("delete %s %s: %d %v", entity, id, status, row)
	}
}

// signedUp is a browser of someone new who has the first copy and an open page.
func signedUp(t *testing.T, s *half, email string, roles ...string) *browser {
	t.Helper()
	register(t, s, email, roles...)
	return signedIn(t, s, email, variant{})
}

func signedIn(t *testing.T, s *half, email string, v variant) *browser {
	t.Helper()
	b := openBrowserWith(t, s, sqliteDB(t), v)
	b.signIn(email)
	b.sync()
	b.visit()
	return b
}

// anaOn is ana's browser on a server of its own, both of v.
func anaOn(t *testing.T, v variant) (*half, *browser) {
	t.Helper()
	s := startServer(t, sqliteDB(t), v)
	register(t, s, "ana@example.com")
	return s, signedIn(t, s, "ana@example.com", v)
}

func (b *browser) visit() {
	b.t.Helper()
	if a := b.do(ask{path: "/"}); a.status != http.StatusOK || a.fromNetwork {
		b.t.Fatalf("the page did not come from the browser's copy: %d, from the server: %v\n%s", a.status, a.fromNetwork, a.body)
	}
}

func register(t *testing.T, s *half, email string, roles ...string) {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	page, err := c.Get(s.base + "/")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(page.Body)
	page.Body.Close()
	_, after, _ := strings.Cut(string(raw), `name="csrf-token" content="`)
	token, _, _ := strings.Cut(after, `"`)
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	r, _ := http.NewRequest("POST", s.base+"/auth/register", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", token)
	res, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("register %s: %d %s", email, res.StatusCode, raw)
	}
	if len(roles) > 0 {
		s.setRoles(t, email, roles...)
	}
}

func (h *half) setRoles(t *testing.T, email string, roles ...string) {
	t.Helper()
	raw, _ := json.Marshal(roles)
	if _, err := h.db.Exec(`UPDATE auth_users SET roles = $1 WHERE email = $2`, string(raw), email); err != nil {
		t.Fatal(err)
	}
}

// rows is a table's column by id, read past the app.
func (h *half) rows(t *testing.T, table, column string) map[string]string {
	t.Helper()
	where := ""
	if table == "tasks" {
		where = " WHERE deleted_at IS NULL"
	}
	rs, err := h.db.Query(fmt.Sprintf("SELECT id, %s FROM %s%s", column, table, where))
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	out := map[string]string{}
	for rs.Next() {
		var id string
		var v any
		if err := rs.Scan(&id, &v); err != nil {
			t.Fatal(err)
		}
		if raw, ok := v.([]byte); ok {
			v = string(raw)
		}
		out[id] = fmt.Sprint(v)
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func wantRows(t *testing.T, h *half, table, column string, want map[string]string) {
	t.Helper()
	if got := h.rows(t, table, column); !reflect.DeepEqual(got, want) {
		t.Errorf("%s.%s = %v, want %v", table, column, got, want)
	}
}

// loseAnswer has the server apply what waits here, with no answer back.
func (b *browser) loseAnswer() {
	b.t.Helper()
	b.online()
	before := b.net.changes.Load()
	b.net.lost.Store(true)
	if b.copy.b.Sync(b.t.Context()) == nil || b.net.changes.Load() != before+1 {
		b.t.Fatal("the change was not sent, or its answer arrived")
	}
	b.offline()
	b.net.lost.Store(false)
}

// becomes is old's browser after a release: the same storage, another build.
func (old *browser) becomes(s *half, v variant) *browser {
	old.t.Helper()
	old.copy.b.device.stop()
	b := openBrowserWith(old.t, s, old.copy.db, v)
	b.jar, b.page = old.jar, old.page
	b.copy.b.device.client = b.client()
	b.offline()
	b.visit()
	return b
}

// decide presses a button of the changes page.
func (b *browser) decide(do, entity, id string) {
	b.t.Helper()
	list, err := b.copy.b.device.refusedChanges(b.t.Context())
	i := slices.IndexFunc(list, func(c refusedChange) bool { return c.Entity == entity && c.ID == id })
	if err != nil || i < 0 {
		b.t.Fatalf("%s %s is not on the changes page: %v, %v", entity, id, list, err)
	}
	b.press(do, entity, id, max(list[i].last, list[i].lost))
}

func (b *browser) press(do, entity, id string, n int64) {
	b.t.Helper()
	form := url.Values{"entity": {entity}, "id": {id}, "do": {do}, "n": {strconv.FormatInt(n, 10)}}
	if a := b.do(ask{method: "POST", path: Path + "/changes", form: form}); a.status != http.StatusSeeOther || a.location != "/changes" {
		b.t.Fatalf("%s: %d to %q %s", do, a.status, a.location, a.body)
	}
}

var logout = ask{method: "POST", path: "/auth/logout", form: url.Values{}}

// mark is what a page that tells of the unsent changes posts to delete them.
func (b *browser) mark() string {
	b.t.Helper()
	unsent, err := findUnsent(b.t.Context(), b.copy.db)
	if err != nil {
		b.t.Fatal(err)
	}
	return unsent.mark
}

func (b *browser) logoutForGood() answer {
	b.t.Helper()
	return b.do(ask{method: "POST", path: "/auth/logout", form: url.Values{"discard": {b.mark()}}})
}

func (b *browser) transition(entity, id string, moves ...string) {
	b.t.Helper()
	for _, move := range moves {
		if status, row := b.api("POST", "/"+entity+"/"+id+"/transitions/"+move, map[string]any{}); status != http.StatusOK {
			b.t.Fatalf("%s of %s %s: %d %v", move, entity, id, status, row)
		}
	}
}

func (b *browser) unsent() (waiting, refused int) {
	b.t.Helper()
	waiting, refused, err := b.copy.b.device.unsent(b.t.Context())
	if err != nil {
		b.t.Fatal(err)
	}
	return waiting, refused
}

func (b *browser) wantUnsent(waiting, refused int) {
	b.t.Helper()
	if w, r := b.unsent(); w != waiting || r != refused {
		b.t.Errorf("unsent = %d waiting and %d refused, want %d and %d", w, r, waiting, refused)
	}
}

func contains(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(body, p) {
			t.Errorf("%q is not in:\n%s", p, body)
		}
	}
}
