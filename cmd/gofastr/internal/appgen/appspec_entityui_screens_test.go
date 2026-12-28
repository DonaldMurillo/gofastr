package appgen

import (
	"context"
	"fmt"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The entityui screens replaced the resource engine's island model: a list
// is a query-param page. The security property the island tests pinned —
// no second route onto the rows a screen shows, bypassing that screen's
// gate — is pinned here against the entityui output: the list's only route
// is the page's own, whose policy the mount statement carries, and the
// reads themselves run through the entity's read gates inside the render.

// TestGeneratedListMountsNoSecondRoute: a generated entity_list must not
// mount any endpoint beside its screen. Sort, page and filter ride the
// page's own URL as query params (Hard rule 1), so nothing may hand out a
// table refresh route the page's gate never sees.
func TestGeneratedListMountsNoSecondRoute(t *testing.T) {
	files := mustRenderAppSpecFiles(t, postsListAppSpec(t))
	for _, f := range files {
		if strings.HasPrefix(f.Name, "screen_") || f.Name == "app.go" || f.Name == "main.go" {
			assertNotContains(t, f.Content, "TableHandler", "WithIsland", `HandleFunc("GET"`)
		}
		assertNotContains(t, f.Content, "gofastr-entity-list", "gofastr-entity-detail", `"detail-field"`, `"detail-label"`, `"detail-value"`)
	}
	assertContains(t, fileContent(files, "screen_posts_crud.go"), `appUI.List("posts")`)
}

// The list's read gate is the screen's own policy: an admin-gated list and
// an auth-only list each register with their policy, and no island
// expression exists to carry a weaker copy of it.
func TestGeneratedListReadsThroughScreenGate(t *testing.T) {
	t.Parallel()
	crud := generatedPostsCrudFile(t)
	if !strings.Contains(crud, `WithPolicy(authPolicy("/login", "admin"))`) {
		t.Errorf("the admin-gated screen must register its policy:\n%s", crud)
	}
	if !strings.Contains(crud, `WithPolicy(authPolicy("/login", ""))`) {
		t.Errorf("the auth-only screen must still require sign-in:\n%s", crud)
	}
	assertNotContains(t, crud, "WithIslandPolicy", "PublicIsland")
}

// Two screens showing the same entity keep their own refinements: each
// screen's render call carries its own Columns chain, and nothing is shared
// that a sort click on one could rewrite under the other.
func TestGeneratedListsKeepPerScreenRefinements(t *testing.T) {
	t.Parallel()
	crud := generatedPostsCrudFile(t)
	if !strings.Contains(crud, `appUI.List("posts").Columns("title")`) {
		t.Errorf("the posts screen must render its own columns:\n%s", crud)
	}
	if !strings.Contains(crud, `appUI.List("posts").Columns("title", "status")`) {
		t.Errorf("the board screen must render its own columns:\n%s", crud)
	}
}

// A list on a public screen stays public: the screen registers with no
// policy at all, and an anonymous visitor's sort click is just another GET
// of a page they can already read.
func TestGeneratedPublicListNeedsNoPolicy(t *testing.T) {
	t.Parallel()
	files := mustRenderAppSpecFiles(t, postsListAppSpec(t))
	crud := fileContent(files, "screen_posts_crud.go")
	if !strings.Contains(crud, `site.Register("/posts", &PostsScreen{`) {
		t.Errorf("an ungated list screen registers with no policy:\n%s", crud)
	}
	if strings.Contains(crud, "authPolicy(") {
		t.Errorf("an ungated list screen must not grow a policy:\n%s", crud)
	}
}

// postsListAppSpec is the minimal public list fixture.
func postsListAppSpec(t *testing.T) appspec.AppSpec {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.yml")
	mustWriteFile(t, path, `app:
  name: List
  module: example.com/list
entities:
  - name: posts
    crud: true
    fields:
      - name: title
        type: string
        required: true
screens:
  - name: posts
    route: /posts
    body:
      - kind: entity_list
        entity: posts
        fields: [title]
`)
	bp, err := appspec.LoadAppSpec(path)
	mustNoErr(t, err, "loadAppSpec")
	return bp
}

// generatedPostsCrudFile renders an app spec whose entity appears on two
// screens with different access and different columns.
func generatedPostsCrudFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.yml")
	mustWriteFile(t, path, `app:
  name: Screens
  module: example.com/screens
  auth:
    enabled: true
entities:
  - name: posts
    crud: true
    fields:
      - name: title
        type: string
        required: true
      - name: status
        type: enum
        values: [open, done]
screens:
  - name: posts
    route: /posts
    access:
      auth: true
      role: admin
    body:
      - kind: entity_list
        entity: posts
        fields: [title]
  - name: board
    route: /board
    access:
      auth: true
    body:
      - kind: entity_list
        entity: posts
        fields: [title, status]
`)
	bp, err := appspec.LoadAppSpec(path)
	mustNoErr(t, err, "loadAppSpec")
	return fileContent(mustRenderAppSpecFiles(t, bp), "screen_posts_crud.go")
}

// A list whose entity has no record screen draws its rows without record
// links: entityui links each row (and its row menu's View) to
// <list route>/<id>, and with no entity_detail screen there that path is a
// 404 on every row. A list with a detail screen keeps its links. Caught
// live on the ecommerce example, where every Categories and Reviews row
// linked to a page that did not exist.
func TestGeneratedListWithoutRecordScreenDrawsNoLinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.yml")
	mustWriteFile(t, path, `app:
  name: Links
  module: example.com/links
entities:
  - name: posts
    crud: true
    fields:
      - name: title
        type: string
        required: true
  - name: tags
    crud: true
    fields:
      - name: label
        type: string
        required: true
screens:
  - name: posts
    route: /posts
    body:
      - kind: entity_list
        entity: posts
        fields: [title]
  - name: post_detail
    route: /posts/{id}
    body:
      - kind: entity_detail
        entity: posts
  - name: tags
    route: /tags
    body:
      - kind: entity_list
        entity: tags
        fields: [label]
  - name: home
    route: /
    body:
      - kind: entity_list
        entity: tags
        fields: [label]
      - kind: entity_list
        entity: posts
        fields: [title]
`)
	bp, err := appspec.LoadAppSpec(path)
	mustNoErr(t, err, "loadAppSpec")
	files := mustRenderAppSpecFiles(t, bp)
	tags := fileContent(files, "screen_tags_crud.go")
	if !strings.Contains(tags, `appUI.List("tags").Columns("label").NoCreate().NoLinks()`) {
		t.Errorf("a list with no record screen must draw no record links:\n%s", tags)
	}
	posts := fileContent(files, "screen_posts_crud.go")
	assertNotContains(t, posts, "NoLinks()")
	var home string
	for _, f := range files {
		if strings.Contains(f.Content, "type HomeScreen struct") {
			home = f.Content
		}
	}
	if !strings.Contains(home, `appUI.List("tags").Key("tags").Columns("label").NoCreate().NoLinks()`) {
		t.Errorf("an off-home list of an entity with no record screen draws no links either:\n%s", home)
	}
	if !strings.Contains(home, `appUI.List("posts").Key("posts").Columns("title").NoCreate().Base("/posts").RenderCtx(ctx)`) {
		t.Errorf("an off-home list of an entity with a record screen links to its home:\n%s", home)
	}
}

// A writable list with no record screen keeps New and still draws its
// rows without links: NoLinks no longer takes New away, so the
// generator need not choose between a working New and rows that link
// to a 404.
func TestGeneratedWritableListWithoutRecordScreen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "gofastr.yml")
	mustWriteFile(t, path, `app:
  name: Links
  module: example.com/links
entities:
  - name: tags
    crud: true
    fields:
      - name: label
        type: string
        required: true
screens:
  - name: tags
    route: /tags
    body:
      - kind: entity_list
        entity: tags
        fields: [label]
        create: true
  - name: board
    route: /board
    body:
      - kind: entity_list
        entity: tags
        fields: [label]
        create: true
`)
	bp, err := appspec.LoadAppSpec(path)
	mustNoErr(t, err, "loadAppSpec")
	tags := fileContent(mustRenderAppSpecFiles(t, bp), "screen_tags_crud.go")
	if !strings.Contains(tags, `appUI.List("tags").Columns("label").NoLinks()`) {
		t.Errorf("a writable list with no record screen must draw no record links:\n%s", tags)
	}
	assertNotContains(t, tags, "NoCreate()")
	// Off the home screen, New must reach the create screen the home
	// list mounts: Base moves New (and record links, here none) there.
	var board string
	for _, f := range mustRenderAppSpecFiles(t, bp) {
		if strings.Contains(f.Content, "\"/board\"") && strings.Contains(f.Content, `appUI.List("tags")`) {
			board = f.Content
		}
	}
	if !strings.Contains(board, `.NoLinks().Base("/tags")`) {
		t.Errorf("an off-home writable list must take the home list's base for New:\n%s", board)
	}
}

const freshnessSpec = `app:
  name: Freshness
  module: example.com/freshness
  db:
    driver: sqlite
    url: file:freshness.db
entities:
  - name: notes
    table: memos
    crud: true
    public: true
    fields:
      - name: title
        type: string
        required: true
screens:
  - name: home
    route: /
    title: Notes
    body:
      - type: link
        text: New note
        href: /notes/new
      - type: entity_list
        entity: notes
        fields: [title]
  - name: mirror
    route: /mirror
    body:
      - kind: section
        children:
          - kind: entity_list
            entity: notes
            fields: [title]
  - name: note_new
    route: /notes/new
    body:
      - kind: entity_form
        entity: notes
`

func freshnessAppSpec(t *testing.T) appspec.AppSpec {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	mustWriteFile(t, path, freshnessSpec)
	bp, err := appspec.LoadAppSpec(path)
	mustNoErr(t, err)
	return bp
}

func TestGeneratedEntityFormInvalidatesScreens(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("builds and boots a generated app in Chrome")
	}
	dir, bin := buildFreshnessApp(t)
	base := startFreshnessApp(t, dir, bin)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	waitFreshnessAppReady(t, dir, base)
	rejectedCreateKeepsTheCache(t, ctx, base)
	for i := 1; i <= 2; i++ {
		authoredCreateRefreshesScreens(t, ctx, fmt.Sprintf("fresh-row-%d", i))
	}
	var sameDocument bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.__freshnessDocument === true`, &sameDocument)); err != nil || !sameDocument {
		t.Fatalf("create caused a full reload: sameDocument=%v, err=%v", sameDocument, err)
	}
}

// buildFreshnessApp generates the freshness app into a temp dir against
// this repo and builds it.
func buildFreshnessApp(t *testing.T) (dir, bin string) {
	repo, err := filepath.Abs("../../../..")
	mustNoErr(t, err)
	dir = t.TempDir()
	version, err := clitest.RepoGoVersion(repo)
	mustNoErr(t, err)
	mustWriteFile(t, filepath.Join(dir, "go.mod"), "module example.com/freshness\n\ngo "+version+"\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\nreplace github.com/DonaldMurillo/gofastr => "+repo+"\n")
	mustNoErr(t, clitest.CopyGoSum(repo, dir))
	for _, f := range mustRenderAppSpecFiles(t, freshnessAppSpec(t)) {
		clitest.WriteFileAll(t, filepath.Join(dir, f.Name), f.Content)
	}
	bin = clitest.TestExecutablePath(filepath.Join(dir, "app"))
	build := exec.Command("go", "build", "-mod=mod", "-o", bin, ".")
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build generated app: %v\n%s", err, out)
	}
	return dir, bin
}

// startFreshnessApp runs bin on a free port, logging to server.log, and
// returns its base URL.
func startFreshnessApp(t *testing.T, dir, bin string) string {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	mustNoErr(t, err)
	addr := listener.Addr().String()
	listener.Close()
	server := exec.Command(bin)
	server.Dir = dir
	server.Env = append(os.Environ(), "PORT="+addr, "DATABASE_URL=file:"+filepath.Join(dir, "test.db"))
	log, err := os.Create(filepath.Join(dir, "server.log"))
	mustNoErr(t, err)
	t.Cleanup(func() { _ = log.Close() })
	server.Stdout, server.Stderr = log, log
	mustNoErr(t, server.Start())
	t.Cleanup(func() { _ = server.Process.Kill(); _, _ = server.Process.Wait() })
	base := "http://" + addr
	return base
}

// waitFreshnessAppReady waits up to 15s for the app to answer its home
// page, failing with its log.
func waitFreshnessAppReady(t *testing.T, dir, base string) {
	client := &http.Client{Timeout: time.Second}
	ready := false
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
		r, err := client.Get(base + "/")
		if err == nil {
			r.Body.Close()
			ready = r.StatusCode == http.StatusOK
			if ready {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ready {
		out, _ := os.ReadFile(filepath.Join(dir, "server.log"))
		t.Fatalf("app not ready: %s", out)
	}
}

// rejectedCreateKeepsTheCache submits an invalid create, which the server
// refuses, and checks no cached screen was evicted.
func rejectedCreateKeepsTheCache(t *testing.T, ctx context.Context, base string) {
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`!!window.__gofastr?.navigate`), chromedp.Evaluate[chromedp.Void](`window.__freshnessDocument = true`)); err != nil {
		t.Fatal(err)
	}
	var evictions int
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.CSS(`a[href="/notes/new"]`)),
		chromedp.WaitVisible(chromedp.CSS(`input[name="title"]`)),
		chromedp.Evaluate[chromedp.Void](`(() => {
			window.__freshnessEvictions = [];
			const invalidate = __gofastr.invalidate.bind(__gofastr);
			__gofastr.invalidate = (...paths) => { __freshnessEvictions.push(paths); invalidate(...paths); };
			const fetch = __gofastr.fetch.bind(__gofastr);
			__gofastr.fetch = (...args) => fetch(...args).then(r => { if (r.status >= 400) window.__freshnessRejected = r.status; return r; });
			document.querySelector('form[data-entity-form="notes"]').noValidate = true;
			document.querySelector('input[name="title"]').removeAttribute('required');
		})()`),
		chromedp.Click(chromedp.CSS(`form[data-entity-form="notes"] button[type="submit"]`)),
		chromedp.Poll[chromedp.Void](`window.__freshnessRejected >= 400 && document.querySelector('form[data-entity-form="notes"]').getAttribute('aria-busy') !== 'true'`),
		chromedptest.EvalInto(`__freshnessEvictions.length`, &evictions),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.WaitVisible(chromedp.CSS(`a[href="/notes/new"]`)),
	); err != nil {
		t.Fatal(err)
	}
	if evictions != 0 {
		t.Fatalf("rejected create evicted %d cache entries", evictions)
	}
}

// authoredCreateRefreshesScreens creates a row named name with both
// screens cached, and checks both show it.
func authoredCreateRefreshesScreens(t *testing.T, ctx context.Context, name string) {
	err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('/mirror')`),
		chromedp.Poll[chromedp.Void](`location.pathname === '/mirror' && !document.documentElement.hasAttribute('aria-busy')`),
		chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('/')`),
		chromedp.WaitVisible(chromedp.CSS(`a[href="/notes/new"]`)),
		chromedp.Click(chromedp.CSS(`a[href="/notes/new"]`)),
		chromedp.WaitVisible(chromedp.CSS(`input[name="title"]`)),
		chromedp.SendKeys(chromedp.CSS(`input[name="title"]`), name),
		chromedp.Click(chromedp.CSS(`form[data-entity-form="notes"] button[type="submit"]`)),
		chromedp.Poll[chromedp.Void](`document.querySelector('input[name="title"]')?.value === '' && !document.querySelector('form[aria-busy="true"]')`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.WaitVisible(chromedp.CSS(`a[href="/notes/new"]`)),
	)
	mustNoErr(t, err)
	var text string
	mustNoErr(t, chromedp.Do(ctx, chromedptest.Into(&text, chromedp.Text("main"))))
	assertContains(t, text, name)
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('/mirror')`), chromedp.Poll[chromedp.Void](`location.pathname === '/mirror' && document.querySelector('main').textContent.includes(`+fmt.Sprintf("%q", name)+`)`)); err != nil {
		t.Fatalf("second cached screen stayed stale: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`__gofastr.navigate('/')`), chromedp.WaitVisible(chromedp.CSS(`a[href="/notes/new"]`))); err != nil {
		t.Fatal(err)
	}
}
