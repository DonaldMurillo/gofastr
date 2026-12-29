package cdn_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/battery/cdn"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"

	_ "modernc.org/sqlite"
)

// edge is a CDN: it keeps an answer that s-maxage and no cookie let it keep, by URL alone, and drops
// it through a Cloudflare-shaped purge API.
type edge struct {
	origin http.Handler

	mu     sync.Mutex
	kept   map[string]edgeCopy
	seen   map[string]int // requests that reached the origin, by path
	refuse int            // purges to refuse before the next one that works
	purges [][]string
}

type edgeCopy struct {
	header http.Header
	body   []byte
	tags   []string
	until  time.Time
}

var sMaxAge = regexp.MustCompile(`s-maxage=(\d+)`)

func (e *edge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := r.URL.RequestURI()
	partial := r.Header.Get("X-Gofastr-Navigate") != "" || r.Header.Get("X-Gofastr-Part") != ""
	e.mu.Lock()
	hit, ok := e.kept[key]
	e.mu.Unlock()
	if ok && r.Method == http.MethodGet && time.Now().Before(hit.until) {
		for name, vals := range hit.header {
			w.Header()[name] = vals
		}
		w.Header().Set("X-Edge", "hit")
		_, _ = w.Write(hit.body)
		return
	}
	e.mu.Lock()
	e.seen[r.URL.Path]++
	e.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/__gofastr/sse") {
		e.origin.ServeHTTP(w, r)
		return
	}
	rec := httptest.NewRecorder()
	e.origin.ServeHTTP(rec, r)
	h := rec.Header()
	tags := strings.Split(h.Get("Cache-Tag"), ",")
	h.Del("Cache-Tag")
	age := sMaxAge.FindStringSubmatch(h.Get("Cache-Control"))
	if r.Method == http.MethodGet && rec.Code == 200 && age != nil && len(h.Values("Set-Cookie")) == 0 {
		if partial {
			panic("an answer to the runtime's own fetch lets a CDN keep it")
		}
		n, _ := strconv.Atoi(age[1])
		e.mu.Lock()
		e.kept[key] = edgeCopy{h.Clone(), rec.Body.Bytes(), tags, time.Now().Add(time.Duration(n) * time.Second)}
		e.mu.Unlock()
	}
	for name, vals := range h {
		w.Header()[name] = vals
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

func (e *edge) purge(w http.ResponseWriter, r *http.Request) {
	var body struct{ Tags []string }
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Header.Get("Authorization") != "Bearer tok" {
		http.Error(w, "bad purge", http.StatusBadRequest)
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.refuse > 0 {
		e.refuse--
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	e.purges = append(e.purges, body.Tags)
	for key, c := range e.kept {
		for _, t := range body.Tags {
			if strings.Contains(","+strings.Join(c.tags, ",")+",", ","+t+",") {
				delete(e.kept, key)
			}
		}
	}
	_, _ = io.WriteString(w, `{"success":true,"errors":[]}`)
}

func (e *edge) count(path string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.seen[path]
}

type screen struct {
	db    *sql.DB
	html  string
	title string
}

func (s *screen) Load(ctx context.Context) error {
	return s.db.QueryRowContext(ctx, "SELECT title FROM posts WHERE id = 'p1'").Scan(&s.title)
}

func (s *screen) Render() render.HTML {
	return render.HTML(`<h1 id="title">` + s.title + `</h1>` + s.html)
}

type site struct {
	edge *edge
	host *uihost.UIHost
	url  string
}

func newSite(t *testing.T) *site {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "p.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, q := range []string{
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO posts (id, title) VALUES ('p1', 'first')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s := &site{edge: &edge{kept: map[string]edgeCopy{}, seen: map[string]int{}}}
	api := httptest.NewServer(http.HandlerFunc(s.edge.purge))
	t.Cleanup(api.Close)

	a := framework.NewApp(framework.WithDB(db), framework.WithSecret("shared-pages-secret-shared-pages-0123456789"))
	a.Use(middleware.CSRF(middleware.CSRFConfig{SecretKey: []byte("0123456789abcdef0123456789abcdef"), Skip: func(r *http.Request) bool {
		return strings.HasPrefix(r.URL.Path, "/posts/")
	}}))
	a.Registry.Register(framework.Define("posts", framework.EntityConfig{
		Table: "posts", Exposure: &entity.ExposureConfig{Public: true},
		Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}},
	}))
	ch, err := a.CrudHandler("posts")
	if err != nil {
		t.Fatal(err)
	}
	framework.RegisterCrudRoutes(a.Router(), ch, "/posts")
	bumps := 0
	a.Router().Post("/bump", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		bumps++
		_, _ = fmt.Fprintf(w, "bumped %d", bumps)
	}))
	a.Router().Post("/sign", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `<!DOCTYPE html><p id="signed">signed by %s with %s</p>`, r.FormValue("name"), r.FormValue("how"))
	}))

	ui := app.NewApp("edge")
	shared := app.Shared(app.SharedPage{Entities: []string{"posts"}})
	ui.Register("/plain", &screen{db: db, html: `<a id="to-act" href="/act">act</a>`}, nil, shared)
	ui.Register("/act", &screen{db: db, html: `<button id="bump" data-cui-rpc="/bump" data-cui-rpc-method="POST" data-cui-rpc-signal="n">bump</button><span id="n" data-cui-signal="n"></span>` +
		`<form id="sign" method="post" action="/sign"><input name="name" value="ana" required><button id="send" name="how" value="ink">sign</button></form>`}, nil, shared)
	ui.Register("/push", &screen{db: db, html: `<div id="news" data-island="news" data-cui-push>old news</div>`}, nil, shared)
	s.host = uihost.New(ui, uihost.WithPageCDN(uihost.PageCDNConfig{CDN: cdn.Cloudflare("z", "tok", cdn.WithBaseURL(api.URL))}))
	a.Mount(s.host)
	s.host.ValidateBoot() // as App.Start does: it registers the toast stack
	t.Cleanup(func() { _ = s.host.StopPageCDN(context.Background()) })
	s.edge.origin = a.Router()
	srv := httptest.NewServer(s.edge)
	t.Cleanup(srv.Close)
	s.url = srv.URL
	return s
}

func get(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

func (s *site) save(t *testing.T, title string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, s.url+"/posts/p1", strings.NewReader(`{"title":"`+title+`"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("save: %d", resp.StatusCode)
	}
}

func (s *site) shows(t *testing.T, path, title string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		if _, body := get(t, s.url+path); strings.Contains(body, `<h1 id="title">`+title+`</h1>`) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s does not show %q within %v of the save", path, title, within)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestEdgeKeepsAPageUntilItsDataChanges(t *testing.T) {
	s := newSite(t)
	if resp, _ := get(t, s.url+"/plain"); resp.Header.Get("X-Edge") != "" || !strings.Contains(resp.Header.Get("Cache-Control"), "s-maxage=3600") {
		t.Fatalf("first visit: edge %q, Cache-Control %q", resp.Header.Get("X-Edge"), resp.Header.Get("Cache-Control"))
	}
	if resp, _ := get(t, s.url+"/plain"); resp.Header.Get("X-Edge") != "hit" {
		t.Fatal("the edge did not keep the page")
	}
	s.save(t, "second")
	s.shows(t, "/plain", "second", 5*time.Second)

	s.edge.mu.Lock()
	s.edge.refuse = 1
	s.edge.mu.Unlock()
	s.save(t, "third")
	s.shows(t, "/plain", "third", 10*time.Second)
}

// pushNews pushes the news until stop runs, since a push nobody is connected for is lost.
func (s *site) pushNews(session string) (stop func()) {
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(50 * time.Millisecond):
				s.host.PushUpdate("news", `<b>new news</b>`, session)
			}
		}
	}()
	return func() { close(done) }
}

func TestE2E_SharedPagesWorkFromTheEdge(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	execPath := chromedptest.BrowserPath(t)
	s := newSite(t)
	for _, path := range []string{"/plain", "/act", "/push"} {
		get(t, s.url+path)
	}
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.AllocatorOptions(chromedp.ExecPath(execPath)))
	do := func(what string, steps ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		if err := chromedp.Do(ctx, steps...); err != nil {
			var state string
			_ = chromedp.Do(ctx, chromedptest.EvalInto(`location.href + ' ' + document.body.innerText + ' ' + JSON.stringify(window.__bad || [])`, &state))
			t.Fatalf("%s: %v\n%s", what, err, state)
		}
	}
	until := func(expr string) chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void](expr, chromedp.WithPollingTimeout(10*time.Second))
	}
	booted := until(`!!window.__gofastr`)

	var styled bool
	do("a page to read", chromedp.Navigate(s.url+"/plain"), booted, chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`(s => s.length > 0 && s.every(e => e.sheet))([...document.querySelectorAll('style')])`, &styled))
	if !styled {
		t.Error("the replayed Content-Security-Policy blocks a style the page inlines")
	}
	if n := s.edge.count("/__gofastr/visitor") + s.edge.count("/__gofastr/widgets") + s.edge.count("/__gofastr/sse"); n != 0 {
		t.Errorf("a page with nothing to act on made %d requests for its visitor", n)
	}

	do("the widgets the page came with", until(`!!(window.__gofastr._widgetCatalog || {})['gofastr-toasts']`))
	var toast string
	do("a toast on a page to read", chromedp.Evaluate[chromedp.Void](`window.__gofastr.toast({title: 'Hello', ttl: 0})`),
		until(`(e => !!e && getComputedStyle(e).position === 'fixed')(document.querySelector('[data-cui-widget="gofastr-toasts"]'))`),
		chromedptest.EvalInto(`document.querySelector('[data-cui-widget="gofastr-toasts"]').innerText`, &toast))
	if !strings.Contains(toast, "Hello") {
		t.Errorf("the toast stack shows %q", toast)
	}
	if n := s.edge.count("/__gofastr/widgets"); n != 0 {
		t.Errorf("a toast asked for the widget catalog %d times", n)
	}

	do("mark the document", chromedp.Evaluate[chromedp.Void](`window.__kept = true`))
	do("a click right after a soft navigation", chromedp.Click(chromedp.ID(`to-act`)), chromedp.WaitVisible(chromedp.ID(`bump`)),
		chromedp.Click(chromedp.ID(`bump`)), until(`document.getElementById('n').textContent === 'bumped 1'`),
		until(`window.__kept === true && location.pathname === '/act'`))

	do("a click on a page from the edge", chromedp.Navigate(s.url+"/act"), chromedp.WaitVisible(chromedp.ID(`bump`)),
		chromedp.Click(chromedp.ID(`bump`)), until(`document.getElementById('n').textContent === 'bumped 2'`),
		chromedp.Click(chromedp.ID(`bump`)), until(`document.getElementById('n').textContent === 'bumped 3'`))

	before := s.edge.count("/__gofastr/visitor")
	var signed string
	do("a native form", chromedp.Navigate(s.url+"/act"), booted, chromedp.Click(chromedp.ID(`send`)),
		chromedp.WaitVisible(chromedp.ID(`signed`)), chromedptest.EvalInto(`document.getElementById('signed').textContent`, &signed))
	if signed != "signed by ana with ink" {
		t.Errorf("the form posted %q", signed)
	}
	if n := s.edge.count("/__gofastr/visitor") - before; n != 1 {
		t.Errorf("the form asked for its visitor %d times", n)
	}

	var address string
	do("a page that takes pushes", chromedp.Navigate(s.url+"/push"), booted,
		until(`!!document.querySelector('meta[name="gofastr-sse"]').content`),
		chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]').content`, &address))
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	defer s.pushNews(u.Query().Get("session"))()
	do("the push", until(`document.getElementById('news').textContent.includes('new news')`))
}
