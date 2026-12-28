package framework

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type sharedPost struct {
	db        *sql.DB
	id, title string
	views     *atomic.Int64
}

func (p *sharedPost) SetParams(m map[string]string) { p.id = m["id"] }

func (p *sharedPost) Load(ctx context.Context) error {
	p.views.Add(1)
	if err := p.db.QueryRowContext(ctx, "SELECT title FROM posts WHERE id = ?", p.id).Scan(&p.title); err != nil {
		return app.ErrNotFound
	}
	app.TagPage(ctx, "posts:"+p.id)
	return nil
}

func (p *sharedPost) Render() render.HTML {
	return render.HTML("<article><h1>[" + p.title + "]</h1></article>")
}

type sharedList struct {
	db     *sql.DB
	titles []string
}

func (p *sharedList) Load(ctx context.Context) error {
	rows, err := p.db.QueryContext(ctx, "SELECT title FROM posts ORDER BY id")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return err
		}
		p.titles = append(p.titles, t)
	}
	return rows.Err()
}

func (p *sharedList) Render() render.HTML {
	return render.HTML("<ul><li>[" + strings.Join(p.titles, "]</li><li>[") + "]</li></ul>")
}

type sharedSite struct {
	app   *App
	host  *uihost.UIHost
	url   string
	loads atomic.Int64 // renders of the post screen
}

func sharedDSN(t *testing.T) string {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "p.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT NOT NULL, created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO posts (id, title) VALUES ('p1', 'v0'), ('p2', 'other')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return dsn
}

func newSharedSite(t *testing.T, dsn string, fo fanout.Fanout, opts ...uihost.Option) *sharedSite {
	t.Helper()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	appOpts := []AppOption{WithDB(db), WithSecret("shared-pages-secret-shared-pages-0123456789")}
	if fo != nil {
		appOpts = append(appOpts, WithFanout(fo))
	}
	s := &sharedSite{app: NewApp(appOpts...)}
	s.app.Use(middleware.CSRF(middleware.CSRFConfig{SecretKey: []byte("0123456789abcdef0123456789abcdef"), Skip: func(r *http.Request) bool {
		return strings.HasPrefix(r.URL.Path, "/posts")
	}}))
	s.app.Registry.Register(Define("posts", EntityConfig{Table: "posts", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}))
	ch, err := s.app.CrudHandler("posts")
	if err != nil {
		t.Fatal(err)
	}
	RegisterCrudRoutes(s.app.Router(), ch, "/posts")
	site := app.NewApp("shared")
	site.Register("/blog/:id", &sharedPost{db: db, views: &s.loads}, nil, app.Shared(app.SharedPage{Entities: []string{"posts"}}))
	site.Register("/blog", &sharedList{db: db}, nil, app.Shared(app.SharedPage{Entities: []string{"posts"}, Query: []string{"page"}}))
	s.host = uihost.New(site, opts...)
	s.app.Mount(s.host)
	srv := httptest.NewServer(s.app.Router())
	t.Cleanup(srv.Close)
	s.url = srv.URL
	return s
}

func fetch(t *testing.T, url string, header ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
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

func (s *sharedSite) save(t *testing.T, id, title string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, s.url+"/posts/"+id, strings.NewReader(fmt.Sprintf(`{"title":%q}`, title)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if body, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK {
		t.Fatalf("save: %d %s", resp.StatusCode, body)
	}
}

// version returns the number in the first [vN] of a page.
func version(body string) int {
	_, rest, _ := strings.Cut(body, "[v")
	digits, _, _ := strings.Cut(rest, "]")
	n, err := strconv.Atoi(digits)
	if err != nil {
		return -1
	}
	return n
}

func (s *sharedSite) show(t *testing.T, paths []string, n int) {
	t.Helper()
	for _, path := range paths {
		if _, body := fetch(t, s.url+path); version(body) != n {
			t.Fatalf("%s after save %d shows v%d", path, n, version(body))
		}
	}
}

func TestSharedPageIsStaleForNobodyAfterASave(t *testing.T) {
	s := newSharedSite(t, sharedDSN(t), nil)
	paths := []string{"/blog/p1", "/blog"}
	var saved, reads, stale atomic.Int64
	var done atomic.Bool
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for !done.Load() {
				answered := saved.Load()
				_, body := fetch(t, s.url+paths[i%2])
				reads.Add(1)
				if int64(version(body)) < answered {
					stale.Add(1)
				}
			}
		})
	}
	const saves = 200
	for n := 1; n <= saves; n++ {
		s.save(t, "p1", "v"+strconv.Itoa(n))
		saved.Store(int64(n))
		s.show(t, paths, n)
	}
	done.Store(true)
	wg.Wait()
	if stale.Load() > 0 {
		t.Errorf("%d of %d concurrent reads were older than a save already answered", stale.Load(), reads.Load())
	}
	if reads.Load() < saves {
		t.Errorf("only %d concurrent reads: the test raced nothing", reads.Load())
	}
}

func TestSharedPageIsKeptUntilItsOwnRecordChanges(t *testing.T) {
	s := newSharedSite(t, sharedDSN(t), nil)
	fetch(t, s.url+"/blog/p1")
	fetch(t, s.url+"/blog/p1?utm_source=mail")
	if n := s.loads.Load(); n != 1 {
		t.Fatalf("two visits rendered the page %d times", n)
	}
	s.save(t, "p2", "changed")
	fetch(t, s.url+"/blog/p1")
	if n := s.loads.Load(); n != 1 {
		t.Errorf("a save to another post rendered the page again (%d renders)", n)
	}
	if err := s.host.BustPages(context.Background(), "posts"); err != nil {
		t.Fatal(err)
	}
	fetch(t, s.url+"/blog/p1")
	if n := s.loads.Load(); n != 2 {
		t.Errorf("BustPages(posts) left a record page in place (%d renders)", n)
	}
	if err := s.host.BustPages(context.Background(), "post"); err == nil {
		t.Error("BustPages took a name no screen lists")
	}
}

func TestSharedPageBustWaitsForTheCommit(t *testing.T) {
	s := newSharedSite(t, sharedDSN(t), nil)
	fetch(t, s.url+"/blog/p1")
	boom := fmt.Errorf("boom")
	err := s.app.InTx(context.Background(), func(ctx context.Context, _ *sql.Tx) error {
		if err := s.host.BustPages(ctx, "posts:p1"); err != nil {
			t.Error(err)
		}
		return boom
	})
	if err == nil {
		t.Fatal("the transaction did not roll back")
	}
	fetch(t, s.url+"/blog/p1")
	if n := s.loads.Load(); n != 1 {
		t.Errorf("a rolled back transaction dropped the page (%d renders)", n)
	}
}

func TestSharedPageHoldsNothingOfAVisitor(t *testing.T) {
	s := newSharedSite(t, sharedDSN(t), nil)
	first, one := fetch(t, s.url+"/blog/p1", "Cookie", "session=ana; __Host-gofastr-session=x", "Authorization", "Bearer ana", "X-Forwarded-For", "10.9.8.7")
	second, two := fetch(t, s.url+"/blog/p1")
	if one != two {
		t.Error("two visitors got different bytes")
	}
	for _, resp := range []*http.Response{first, second} {
		if c := resp.Header.Values("Set-Cookie"); len(c) > 0 {
			t.Errorf("the page set %q", c)
		}
	}
	if strings.Contains(one, "csrf-token") || !strings.Contains(one, `<meta name="gofastr-sse" content="">`) || strings.Contains(one, "ana") {
		t.Error("the page holds a token, a stream address or the first visitor's credentials")
	}
	if !strings.Contains(first.Header.Get("Content-Security-Policy"), "'sha256-") || first.Header.Get("Content-Security-Policy") != second.Header.Get("Content-Security-Policy") {
		t.Errorf("CSP %q then %q", first.Header.Get("Content-Security-Policy"), second.Header.Get("Content-Security-Policy"))
	}
	again, body := fetch(t, s.url+"/blog/p1", "If-None-Match", first.Header.Get("ETag"))
	if again.StatusCode != http.StatusNotModified || body != "" {
		t.Errorf("If-None-Match got %d with %d bytes", again.StatusCode, len(body))
	}
	if cc := first.Header.Get("Cache-Control"); cc != "private, no-cache" {
		t.Errorf("without a CDN Cache-Control = %q", cc)
	}
	if missing, _ := fetch(t, s.url+"/blog/none"); missing.StatusCode != 404 || missing.Header.Get("ETag") != "" {
		t.Errorf("a missing post got %d with ETag %q", missing.StatusCode, missing.Header.Get("ETag"))
	}
}

func TestSharedPageDropsOnTheOtherServer(t *testing.T) {
	dsn, fo := sharedDSN(t), fanout.NewInProcess()
	writer, reader := newSharedSite(t, dsn, fo), newSharedSite(t, dsn, fo)
	fetch(t, reader.url+"/blog/p1") // the reader has busted nothing itself yet
	writer.save(t, "p1", "v1")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, body := fetch(t, reader.url+"/blog/p1"); version(body) == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the other server still shows the old page")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSharedScreenListsARegisteredEntity(t *testing.T) {
	db, err := sql.Open("sqlite", sharedDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	a := NewApp(WithDB(db), WithSecret("shared-pages-secret-shared-pages-0123456789"))
	site := app.NewApp("shared")
	site.Register("/blog", &sharedList{db: db}, nil, app.Shared(app.SharedPage{Entities: []string{"post"}}))
	a.Mount(uihost.New(site))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		<-ctx.Done()
		_ = a.Shutdown(context.Background())
	}()
	if err := a.Start("127.0.0.1:0"); err == nil || !strings.Contains(err.Error(), `"post"`) {
		t.Errorf("Start = %v, want a refusal that names the entity", err)
	}
}
