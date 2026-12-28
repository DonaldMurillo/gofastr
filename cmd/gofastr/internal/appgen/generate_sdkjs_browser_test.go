package appgen

import (
	"context"
	"fmt"
	"github.com/chromedp/chromedp"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/file"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// TestGeneratedJSSDK_BrowserRoundTrip executes the generated client.js in a
// real Chrome against a live framework server on the same origin, covering
// both the syntax check (Node is not in CI; the browser is the repo-standard
// JS runtime) and the behavioral contract: camelCase responses and error keys,
// snake_case filter params, presence-faithful PATCH ({views:0}
// must set zero), batch rollback surfaced as a result, and the SSE watch.
func TestGeneratedJSSDK_BrowserRoundTrip(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	decls := []framework.EntityDeclaration{{
		Name:  "posts",
		Table: "posts",
		Fields: []framework.FieldDeclaration{
			{Name: "title", Type: "string", Required: true},
			{Name: "author_name", Type: "string", Required: true},
			{Name: "views", Type: "int"},
			{Name: "published", Type: "bool"},
		},
	}}
	clientJS := renderBrowserClientJS(t, decls)
	base, followed := serveBrowserRoundTrip(t, clientJS)
	r := runBrowserRoundTripScenario(t, base)
	checkBrowserRoundTripRecords(t, r)
	checkBrowserRoundTripErrors(t, r, followed)
}

// renderBrowserClientJS renders the JS SDK for decls and returns its
// client.js.
func renderBrowserClientJS(t *testing.T, decls []framework.EntityDeclaration) string {
	t.Helper()
	opts := SdkOptions{name: "browser", sdkVersion: "0.0.1"}
	spec, err := buildSDKSpec(decls, &opts)
	mustNoErr(t, err)
	files, err := renderSDKFiles(spec, []string{"js"}, false)
	mustNoErr(t, err)
	var clientJS string
	for _, f := range files {
		if f.Name == "js/client.js" {
			clientJS = f.Content
		}
	}
	if clientJS == "" {
		t.Fatal("client.js not rendered")
	}
	return clientJS
}

// serveBrowserRoundTrip serves clientJS, a harness page, a redirect probe
// and the posts app on one origin, and returns that origin and the count
// of requests that followed the redirect.
func serveBrowserRoundTrip(t *testing.T, clientJS string) (string, *atomic.Int32) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	app := framework.NewApp(
		framework.WithDB(db),
		framework.WithoutDefaultMiddleware(),
	)
	// Two declared endpoints refuse outside the CRUD writer: "gated"
	// at the endpoint gate (no session: 401), "typed" from a typed
	// handler's handler.Fail. Both answer in core/handler.WriteError's
	// envelope, which must parse in ApiError exactly like a CRUD refusal.
	typed := handler.HandlerAdapter(func(context.Context, struct{}) (struct{}, error) {
		return struct{}{}, handler.Fail(http.StatusConflict, i18n.StatusPhrase(http.StatusConflict))
	})
	app.Entity("posts", framework.EntityConfig{Table: "posts", Exposure: &framework.ExposureConfig{Public: true}, Fields: []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
		{Name: "author_name", Type: schema.String, Required: true},
		{Name: "views", Type: schema.Int},
		{Name: "published", Type: schema.Bool},
	},
		Endpoints: []framework.Endpoint{
			{Method: "POST", Path: "gated", Handler: typed},
			{Method: "POST", Path: "typed", Handler: typed, Public: true},
		},
	}.WithTimestamps(false))
	mustNoErr(t, framework.AutoMigrate(db, app.Registry))
	mux := http.NewServeMux()
	mux.HandleFunc("/client.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		fmt.Fprint(w, clientJS)
	})
	mux.HandleFunc("/harness", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><html><body>harness</body></html>")
	})
	var followed atomic.Int32
	mux.HandleFunc("/redir/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/followed", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/followed", func(w http.ResponseWriter, _ *http.Request) {
		followed.Add(1)
		fmt.Fprint(w, "{}")
	})
	mux.Handle("/", app.Router())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	mustNoErr(t, err)
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "http://" + ln.Addr().String(), &followed

}

// browserRoundTripScenario drives the generated client in the page and
// leaves what it saw in window.__result.
const browserRoundTripScenario = `(async () => {
  const { Client, ApiError, postsFields } = await import('/client.js');
  const api = new Client({ baseURL: location.origin });
  const r = {};

  const created = await api.posts.create({ title: 'hello', authorName: 'ada', views: 5 });
  r.createdTitle = created.title;
  r.createdAuthor = created.authorName; // camelCase response key
  await api.posts.create({ title: 'low', authorName: 'bob', views: 1 });

  const filtered = await api.posts.list({ sort: '-views', filters: { [postsFields.views + '_gte']: 3 } });
  r.filteredTotal = filtered.total;

  const patched = await api.posts.patch(created.id, { views: 0 });
  r.patchedViews = patched.views;
  r.patchedTitle = patched.title; // untouched field must survive

  try {
    await api.posts.create({ title: 'no author' });
    r.valFields = 'no-error';
  } catch (e) {
    r.valIsApiError = e instanceof ApiError;
    r.valStatus = e.status;
    r.valFields = e.fields ? Object.keys(e.fields).join(',') : 'none';
    r.valReason = e.reason;
    r.valFieldReasons = e.fieldReasons ? (e.fieldReasons.authorName || []).join(',') : 'none';
  }

  for (const [key, path] of [['gate', '/posts/gated'], ['typed', '/posts/typed']]) {
    try {
      await api.do('POST', path, {});
      r[key] = 'no-error';
    } catch (e) {
      r[key] = { isApiError: e instanceof ApiError, status: e.status, code: e.code, reason: e.reason, message: e.message };
    }
  }

  r.redirect = await new Client({ baseURL: location.origin + '/redir', token: 'tok-1' }).posts.list()
    .then(() => 'followed', (e) => [e instanceof ApiError, e.status]);

  const rb = await api.posts.batchCreate([{ title: 'ok', authorName: 'c' }, {}]);
  r.rbCommitted = rb.committed;
  r.rbLen = rb.results.length;
  const rbBad = rb.results.find((x) => x.index === 1) || {};
  r.rbFieldReasons = rbBad.field_reasons ? (rbBad.field_reasons.authorName || []).join(',') : 'none';

  let resolveEvt;
  const evtP = new Promise((res) => { resolveEvt = res; });
  const ctrl = new AbortController();
  api.posts.watch((event) => resolveEvt(event), { signal: ctrl.signal }).catch(() => {});
  let evt = null;
  for (let i = 0; i < 40 && !evt; i++) {
    await api.posts.create({ title: 'sse' + i, authorName: 'w' });
    evt = await Promise.race([evtP, new Promise((res) => setTimeout(() => res(null), 250))]);
  }
  ctrl.abort();
  r.watchEvent = evt;

  await api.posts.remove(created.id);
  r.getAfterDelete = await api.posts.get(created.id).then(() => 'found', (e) => e.status);
  window.__result = r;
})().catch((e) => { window.__result = { fatal: String((e && e.stack) || e) }; });
true`

// runBrowserRoundTripScenario runs browserRoundTripScenario in Chrome
// against base and returns window.__result.
func runBrowserRoundTripScenario(t *testing.T, base string) map[string]any {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/harness"),
		chromedp.WaitReady(chromedp.CSS("body")),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	mustNoErr(t, chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](browserRoundTripScenario)), "start scenario")
	deadline := time.Now().Add(60 * time.Second)
	for {
		var done bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`!!window.__result`, &done)); err != nil {
			t.Fatal(err)
		}
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("scenario did not finish")
		}
		time.Sleep(200 * time.Millisecond)
	}
	var r map[string]any
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.__result`, &r)); err != nil {
		t.Fatal(err)
	}
	if fatal, ok := r["fatal"]; ok {
		t.Fatalf("scenario failed in browser: %v", fatal)
	}
	return r
}

// checkBrowserRoundTripRecords checks the record round trip: camelCase
// responses, snake_case filter params, presence-faithful PATCH, batch
// rollback surfaced as a result, the SSE watch, and delete.
func checkBrowserRoundTripRecords(t *testing.T, r map[string]any) {
	t.Helper()
	if r["createdTitle"] != "hello" || r["createdAuthor"] != "ada" {
		t.Errorf("create/camelCase response broken: %+v", r)
	}
	if r["filteredTotal"] != float64(1) {
		t.Errorf("snake_case filter param broken: filteredTotal=%v", r["filteredTotal"])
	}
	if r["patchedViews"] != float64(0) || r["patchedTitle"] != "hello" {
		t.Errorf("presence-faithful patch broken: %+v", r)
	}
	if r["rbFieldReasons"] != "required" {
		t.Errorf("batch result must carry field_reasons: %v", r["rbFieldReasons"])
	}
	if r["rbCommitted"] != false || r["rbLen"] != float64(2) {
		t.Errorf("batch rollback must surface as an uncommitted result: %+v", r)
	}
	if r["watchEvent"] != "entity.created" {
		t.Errorf("watch/SSE broken: %v", r["watchEvent"])
	}
	if r["getAfterDelete"] != float64(404) {
		t.Errorf("delete/get-after broken: %v", r["getAfterDelete"])
	}
}

// checkBrowserRoundTripErrors checks that a validation failure, a 3xx and
// a declared endpoint's refusal each reach the caller as an ApiError.
func checkBrowserRoundTripErrors(t *testing.T, r map[string]any, followed *atomic.Int32) {
	t.Helper()
	if r["valIsApiError"] != true || r["valStatus"] != float64(400) {
		t.Errorf("validation error shape broken: %+v", r)
	}
	if fields, _ := r["valFields"].(string); !strings.Contains(fields, "authorName") {
		t.Errorf("validation fields must use wire keys, got %v", r["valFields"])
	}
	if r["valReason"] != "validation_failed" || r["valFieldReasons"] != "required" {
		t.Errorf("ApiError must carry the codes: reason=%v fieldReasons=%v", r["valReason"], r["valFieldReasons"])
	}
	// The token rides every request, so a 3xx is an ApiError, never followed.
	if red, _ := r["redirect"].([]any); len(red) != 2 || red[0] != true || red[1] != float64(0) || followed.Load() != 0 {
		t.Errorf("a redirect answered %v and was followed %d times, want ApiError status 0 and none", r["redirect"], followed.Load())
	}
	// The gate's and a typed handler's refusals parse like a CRUD one:
	// a nested {"error": {...}} read as "api: 401: [object Object]" with
	// no reason.
	for key, want := range map[string]struct {
		status float64
		reason string
		text   string
	}{
		"gate":  {401, "authentication_required", "authentication required"},
		"typed": {409, "conflict", "conflict"},
	} {
		got, _ := r[key].(map[string]any)
		if got == nil || got["isApiError"] != true || got["status"] != want.status || got["code"] != want.status ||
			got["reason"] != want.reason || got["message"] != fmt.Sprintf("api: %d: %s", int(want.status), want.text) {
			t.Errorf("%s refusal parsed as %v, want status/code %v, reason %q, message %q", key, r[key], want.status, want.reason, want.text)
		}
	}
}

func renderJSSDKPair(t *testing.T, name string, decls []framework.EntityDeclaration) (clientJS, clientDTS string) {
	t.Helper()
	spec, err := buildSDKSpec(decls, &SdkOptions{name: name, sdkVersion: "0.0.1"})
	mustNoErr(t, err)
	files, err := renderSDKFiles(spec, []string{"js"}, false)
	mustNoErr(t, err)
	byName := filesByName(files)
	return byName["js/client.js"], byName["js/client.d.ts"]
}

func serveJSHarness(t *testing.T, clientJS string, extra func(*http.ServeMux)) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/client.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		fmt.Fprint(w, clientJS)
	})
	mux.HandleFunc("/harness", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, "<!doctype html><html><body>harness</body></html>")
	})
	if extra != nil {
		extra(mux)
	} else {
		mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, "<!doctype html><title>harness</title><body>harness</body>")
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestJSSDKKeepsBigIntegers(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	clientJS, _ := renderJSSDKPair(t, "bigint", []framework.EntityDeclaration{{
		Name: "posts", Table: "posts",
		Fields: []framework.FieldDeclaration{{Name: "views", Type: "int"}},
	}})
	base := serveJSHarness(t, clientJS, nil)
	const body = `{"id":9007199254740993,"views":42,"neg":-9007199254740993,"edge":9007199254740991,` +
		`"f":1.5,"e":1e21,"z":-0,"big":12345678901234567890,` +
		`"s":"x 9007199254740993 \"q\\\" 1","t":"a\"9007199254740993","arr":[9007199254740993, 1,{"k":18446744073709551615}]}`
	ctx := chromedptest.Context(t)
	var got string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedp.Evaluate[chromedp.Void](`(async () => {
			const { Client } = await import('/client.js');
			window.fetch = async () => new Response(`+fmt.Sprintf("%q", body)+`, { status: 200, headers: { 'Content-Type': 'application/json' } });
			const api = new Client({ baseURL: location.origin });
			const r = await api.posts.get('1');
			window.__result = JSON.stringify([
				r.id, r.views, r.neg, r.edge, r.f, r.e, Object.is(r.z, -0), r.big, r.s, r.t, r.arr[0], r.arr[1], r.arr[2].k,
			].map((v) => typeof v + ':' + String(v)));
		})().catch((e) => { window.__result = 'fatal: ' + String(e); }); true`),
		chromedp.Poll[chromedp.Void](`!!window.__result`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`window.__result`, &got),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	want := `["string:9007199254740993","number:42","string:-9007199254740993","number:9007199254740991",` +
		`"number:1.5","number:1e+21","boolean:true","string:12345678901234567890",` +
		`"string:x 9007199254740993 \"q\\\" 1","string:a\"9007199254740993","string:9007199254740993","number:1","string:18446744073709551615"]`
	if got != want {
		t.Fatalf("parsed values\n got %s\nwant %s", got, want)
	}
}

func TestJSSDKRefusesCommaInList(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	clientJS, _ := renderJSSDKPair(t, "commas", []framework.EntityDeclaration{{
		Name: "posts", Table: "posts",
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	}})
	base := serveJSHarness(t, clientJS, nil)
	ctx := chromedptest.Context(t)
	var got struct {
		Joined  string `json:"joined"`
		Refused string `json:"refused"`
		Sent    int    `json:"sent"`
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedp.Evaluate[chromedp.Void](`(async () => {
			const { Client } = await import('/client.js');
			const r = { joined: '', refused: '', sent: 0 };
			window.fetch = async (url) => {
				r.sent++;
				r.joined = new URL(String(url)).searchParams.get('title_in') || '';
				return new Response('{"data":[],"total":0}', { status: 200, headers: { 'Content-Type': 'application/json' } });
			};
			const api = new Client({ baseURL: location.origin });
			await api.posts.list({ filters: { title_in: ['Doe', 'Jane'] } });
			try { await api.posts.list({ filters: { title_in: ['Doe, Jane'] } }); } catch (e) { r.refused = String(e.message); }
			window.__result = r;
		})().catch((e) => { window.__result = { refused: 'fatal: ' + String(e) }; }); true`),
		chromedp.Poll[chromedp.Void](`!!window.__result`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`window.__result`, &got),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if got.Joined != "Doe,Jane" {
		t.Errorf("title_in went as %q, want Doe,Jane", got.Joined)
	}
	assertContains(t, got.Refused, "comma")
	if strings.HasPrefix(got.Refused, "fatal: ") {
		t.Errorf("unexpected fatal error: %q", got.Refused)
	}
	if got.Sent != 1 {
		t.Errorf("sent = %d, want 1", got.Sent)
	}
}

func TestJSSDKRefusesArrayOnBareKey(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	clientJS, _ := renderJSSDKPair(t, "barekey", []framework.EntityDeclaration{{
		Name: "posts", Table: "posts",
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}, {Name: "check_in", Type: "string"}},
	}})
	base := serveJSHarness(t, clientJS, nil)
	ctx := chromedptest.Context(t)
	var got struct {
		Queries []string `json:"queries"`
		Refused []string `json:"refused"`
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedp.Evaluate[chromedp.Void](`(async () => {
			const { Client } = await import('/client.js');
			const r = { queries: [], refused: [] };
			window.fetch = async (url) => {
				r.queries.push(decodeURIComponent(new URL(String(url)).search));
				return new Response('{"data":[],"total":0}', { status: 200, headers: { 'Content-Type': 'application/json' } });
			};
			const api = new Client({ baseURL: location.origin });
			await api.posts.list({ sort: ['title', '-id'], filters: { title_in: ['a', 'b'] } });
			await api.posts.list({ filters: { created_at_in: ['x', 'y'] } });
			for (const filters of [{ title: ['a', 'b'] }, { check_in: ['a', 'b'] }]) {
				try { await api.posts.list({ filters }); r.refused.push(''); } catch (e) { r.refused.push(String(e.message)); }
			}
			window.__result = r;
		})().catch((e) => { window.__result = { refused: ['fatal: ' + String(e)] }; }); true`),
		chromedp.Poll[chromedp.Void](`!!window.__result`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`window.__result`, &got),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if want := []string{"?sort=title,-id&title_in=a,b", "?created_at_in=x,y"}; !slices.Equal(got.Queries, want) {
		t.Errorf("queries = %q, want %q", got.Queries, want)
	}
	if len(got.Refused) != 2 {
		t.Fatalf("refusals = %q, want 2", got.Refused)
	}
	assertContains(t, got.Refused[0], "title_in")
	assertContains(t, got.Refused[1], "check_in_in")
}

func TestJSSDKCompositeKeys(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	states := &framework.StatesConfig{
		Field: "status", Initial: []string{"enrolled"},
		Transitions: []framework.Transition{{Key: "finish", From: []string{"enrolled"}, To: "done"}},
	}
	tsOff := false
	clientJS, _ := renderJSSDKPair(t, "keys", []framework.EntityDeclaration{{
		Name: "enrollments", Table: "enrollments", PrimaryKey: []string{"student_id", "course_id"}, Timestamps: &tsOff,
		Fields: []framework.FieldDeclaration{
			{Name: "student_id", Type: "string", Required: true},
			{Name: "course_id", Type: "string", Required: true},
			{Name: "grade", Type: "string"},
			{Name: "status", Type: "enum", Values: []string{"enrolled", "done"}, Default: "enrolled"},
		},
		States: states,
	}, {
		Name: "widgets", Table: "widgets", PrimaryKey: []string{"code"}, Timestamps: &tsOff,
		Fields: []framework.FieldDeclaration{{Name: "code", Type: "int", Required: true}},
	}})
	db := sqltest.OpenMemory(t)
	fwApp := framework.NewApp(framework.WithDB(db), framework.WithoutDefaultMiddleware())
	fwApp.Entity("enrollments", framework.EntityConfig{
		Table: "enrollments", PrimaryKey: []string{"student_id", "course_id"}, Exposure: &framework.ExposureConfig{Public: true},
		Fields: []schema.Field{
			{Name: "student_id", Type: schema.String, Required: true},
			{Name: "course_id", Type: schema.String, Required: true},
			{Name: "grade", Type: schema.String},
			{Name: "status", Type: schema.Enum, Values: []string{"enrolled", "done"}, Default: "enrolled"},
		},
		States: states,
	}.WithTimestamps(false))
	fwApp.Entity("widgets", framework.EntityConfig{
		Table: "widgets", PrimaryKey: []string{"code"}, Exposure: &framework.ExposureConfig{Public: true},
		Fields: []schema.Field{{Name: "code", Type: schema.Int, Required: true}},
	}.WithTimestamps(false))
	mustNoErr(t, framework.AutoMigrate(db, fwApp.Registry))
	base := serveJSHarness(t, clientJS, func(mux *http.ServeMux) { mux.Handle("/", fwApp.Router()) })
	scenario := `(async () => {
  const { Client } = await import('/client.js');
  const api = new Client({ baseURL: location.origin });
  let ascii = '';
  for (let c = 0x20; c < 0x7f; c++) ascii += String.fromCharCode(c);
  const s = ascii + 'é漢', c = 'c/1';
  const r = {};
  await api.enrollments.create({ studentId: s, courseId: c, grade: 'A' });
  r.get = (await api.enrollments.get([s, c])).studentId === s;
  r.patch = (await api.enrollments.patch([s, c], { grade: 'B' })).grade;
  r.move = (await api.enrollments.finish([s, c])).status;
  r.batchUpdate = (await api.enrollments.batchUpdate([{ studentId: s, courseId: c, grade: 'C' }])).committed;
  r.afterBatch = (await api.enrollments.get([s, c])).grade;
  r.batchDelete = (await api.enrollments.batchDelete([[s, c]])).committed;
  try { await api.enrollments.get([s, c]); r.gone = 'still there'; } catch (e) { r.gone = e.status; }
  await api.enrollments.create({ studentId: 'x', courseId: c });
  await api.enrollments.remove(['x', c]);
  r.removed = (await api.enrollments.list()).total;
  await api.widgets.create({ code: 7 });
  r.numberDelete = (await api.widgets.batchDelete([7])).committed;
  r.widgets = (await api.widgets.list()).total;
  window.__result = r;
})().catch((e) => { window.__result = { fatal: String((e && e.stack) || e) }; });
true`
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	var r map[string]any
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/harness"),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedp.Evaluate[chromedp.Void](scenario),
		chromedptest.PollInto(`window.__result`, &r, chromedp.WithPollingTimeout(60*time.Second)),
	); err != nil {
		t.Fatalf("browser: %v", err)
	}
	if fatal, ok := r["fatal"]; ok {
		t.Fatalf("scenario failed in browser: %v", fatal)
	}
	for key, want := range map[string]any{
		"get": true, "patch": "B", "move": "done", "batchUpdate": true,
		"afterBatch": "C", "batchDelete": true, "gone": float64(404), "removed": float64(0),
		"numberDelete": true, "widgets": float64(0),
	} {
		if r[key] != want {
			t.Errorf("%s = %v, want %v", key, r[key], want)
		}
	}
}

func scanJSClassMembers(t *testing.T, js, classHeader string, closed bool, required ...string) []string {
	t.Helper()
	start := strings.Index(js, classHeader)
	if start < 0 {
		t.Fatalf("client.js lacks %q", classHeader)
	}
	body := js[start:]
	if closed {
		end := strings.Index(body[1:], "\n}\n")
		if end < 0 {
			t.Fatalf("class %q has no closing brace", classHeader)
		}
		body = body[:1+end]
	}
	seen := map[string]bool{}
	var names []string
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`(?m)^  (?:async )?([A-Za-z_$][\w$]*)\(`),
		regexp.MustCompile(`this\.([A-Za-z_$][\w$]*) =`),
	} {
		for _, m := range re.FindAllStringSubmatch(body, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				names = append(names, m[1])
			}
		}
	}
	for _, req := range required {
		if !seen[req] {
			t.Fatalf("member scan found %v; missing %q", names, req)
		}
	}
	return names
}

func sampleJSClientSource() string {
	decl := framework.EntityDeclaration{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}
	spec := sdkSpec{
		App: "app", SDKVersion: "0.0.0", GofastrVersion: "dev", Module: "local/app-sdk",
		Decls: []framework.EntityDeclaration{decl}, Entities: []cliEntity{buildEntityModel(decl, cliVerbs)},
	}
	return filesByName(renderSDKJSFiles(spec))["client.js"]
}

func TestJSResourceMembersReserved(t *testing.T) {
	for _, m := range scanJSClassMembers(t, sampleJSClientSource(), "\nclass Resource {", true, "list", "columns") {
		if strings.HasPrefix(m, "_") {
			continue
		}
		decl := endpointDecls(framework.Endpoint{Name: "x", Method: "GET", Path: "x"})[0]
		if err := checkEndpointName(decl, appspec.ToSnakeCase(m)); err == nil {
			t.Errorf("endpoint name %q binds over Resource.%s", appspec.ToSnakeCase(m), m)
		}
		if strings.ToLower(m) != m {
			continue
		}
		decl.States.Transitions[0].Key = m
		assertErrContains(t, validateDeclarationStates(decl), m, "is reserved")
	}
}

func TestJSClientMembersReserved(t *testing.T) {
	members := scanJSClassMembers(t, sampleJSClientSource(), "\nexport class Client {", false, "token", "do")
	for _, m := range append(members, jsObjectMembers...) {
		if strings.HasPrefix(m, "_") {
			continue
		}
		_, err := buildSDKSpec([]framework.EntityDeclaration{sdkDecl(m, m)}, &SdkOptions{name: "app"})
		assertErrContains(t, err, m, "is reserved")
	}
	if _, err := buildSDKSpec([]framework.EntityDeclaration{sdkDecl("tokens", "tokens")}, &SdkOptions{name: "app"}); err != nil {
		t.Errorf("tokens: %v", err)
	}
}

func extractGoStructFields(t *testing.T, src, typeName string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "client.go", src, parser.SkipObjectResolution)
	mustNoErr(t, err)
	var fields []string
	ast.Inspect(file, func(n ast.Node) bool {
		if ts, ok := n.(*ast.TypeSpec); ok && ts.Name.Name == typeName {
			for _, f := range ts.Type.(*ast.StructType).Fields.List {
				for _, name := range f.Names {
					fields = append(fields, name.Name)
				}
			}
		}
		return true
	})
	return fields
}

func camelToSnakeLetters(s string) string {
	var b strings.Builder
	for i, r := range s {
		if i > 0 && unicode.IsUpper(r) {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func TestGoClientFieldsReserved(t *testing.T) {
	fields := extractGoStructFields(t, renderClient([]framework.EntityDeclaration{sdkDecl("posts", "posts")}), "Client")
	if !slices.Contains(fields, "Token") {
		t.Fatalf("Client fields %v; struct shape changed", fields)
	}
	decl := endpointDecls(framework.Endpoint{Name: "x", Method: "GET", Path: "x"})[0]
	for _, f := range fields {
		assertErrContains(t, checkEndpointName(decl, camelToSnakeLetters(f)), f, "Go client")
	}
}

func dtsSection(t *testing.T, dts, open string) string {
	t.Helper()
	i := strings.Index(dts, open)
	if i < 0 {
		t.Fatalf("client.d.ts lacks %q", open)
	}
	j := strings.Index(dts[i:], "\n}\n")
	return dts[i : i+j]
}

func TestDTSOptionalFieldsTakeNull(t *testing.T) {
	t.Parallel()
	_, dts := renderJSSDKPair(t, "nulls", []framework.EntityDeclaration{{
		Name: "posts", Table: "posts",
		Fields: []framework.FieldDeclaration{
			{Name: "title", Type: "string", Required: true},
			{Name: "subtitle", Type: "string"},
			{Name: "views", Type: "int"},
			{Name: "status", Type: "enum", Values: []string{"draft", "live"}},
			{Name: "slug", Type: "string", AutoGenerate: "uuid"},
		},
	}})
	read := dtsSection(t, dts, "export interface Posts {")
	input := dtsSection(t, dts, "export interface PostsInput {")
	wants := []string{"  subtitle?: string | null;", "  views?: number | string | null;", `  status?: "draft" | "live" | null;`}
	refuses := []string{"  title?: string | null", "  title: string | null", "  slug?: string | null", "  id: string | null"}
	assertContains(t, read, wants...)
	assertContains(t, input, wants...)
	assertNotContains(t, read, refuses...)
	assertNotContains(t, input, refuses...)
}

func TestDTSTrashedIsTheValueTheServerReads(t *testing.T) {
	t.Parallel()
	decl := sdkDecl("posts", "posts")
	dts := filesByName(renderSDKJSFiles(sdkSpec{Decls: []framework.EntityDeclaration{decl}, Entities: []cliEntity{buildEntityModel(decl, nil)}}))["client.d.ts"]
	m := regexp.MustCompile(`(?s)/\*\*((?:[^*]|\*[^/])*)\*/\s*trashed\?: ([^;]+);`).FindStringSubmatch(dts)
	if m == nil {
		t.Fatal("client.d.ts declares no documented ListParams.trashed")
	}
	if m[2] != "boolean" {
		t.Errorf("trashed is typed %q, want boolean", m[2])
	}
	assertNotContains(t, m[1], `"only"`, `"with"`)
}

type uploadStub struct {
	mu    sync.Mutex
	hits  int
	parts map[string]string
}

func (s *uploadStub) customers(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hits++
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for {
		p, err := mr.NextPart()
		if err != nil {
			break
		}
		body, _ := io.ReadAll(p)
		s.parts[p.FormName()] = string(body)
		if len(body) > 64 {
			s.parts[p.FormName()] = fmt.Sprintf("<%d bytes>", len(body))
		}
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"data":{"id":"c1","name":"Acme"}}`)
}

func (s *uploadStub) check(t *testing.T, r map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hits != 1 {
		t.Errorf("server saw %d writes, want 1", s.hits)
	}
	if r["createdID"] != "c1" {
		t.Errorf("create returned %v", r["createdID"])
	}
	want := map[string]string{"name": "Acme", "plan_tier": "pro", "logo": "PNG"}
	if len(s.parts) != len(want) {
		t.Errorf("parts = %v, want %v", s.parts, want)
	}
	for k, v := range want {
		if s.parts[k] != v {
			t.Errorf("part %s = %q, want %q", k, s.parts[k], v)
		}
	}
}

func TestJSSDKUploadGuards(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	clientJS, clientDTS := renderJSSDKPair(t, "uploads", []framework.EntityDeclaration{uploadDecl()})
	assertContains(t, clientDTS, "batchCreate(items: Array<NoBlob<TInput>>)", "batchUpdate(items: Array<NoBlob<TPatch> & TItemKey>)")
	stub := &uploadStub{parts: map[string]string{}}
	base := serveJSHarness(t, clientJS, func(mux *http.ServeMux) { mux.HandleFunc("/customers", stub.customers) })
	scenario := fmt.Sprintf(`(async () => {
  const { Client } = await import('/client.js');
  const api = new Client({ baseURL: location.origin });
  const max = %d, body = %d;
  const blob = (n) => new File([new Uint8Array(n)], 'logo.png');
  const refused = (p) => p.then(() => 'sent', (e) => String(e.message));
  const r = {
    tooBig: await refused(api.customers.create({ name: 'a', logo: blob(max + 1) })),
    bodyTooBig: await refused(api.customers.create({ name: 'a', logo: blob(max), contract: blob(body - max - 100) })),
    nullValue: await refused(api.customers.create({ name: null, logo: blob(3) })),
    unknown: await refused(api.customers.create({ nope: 1, logo: blob(3) })),
    batch: await refused(api.customers.batchCreate([{ name: 'a', logo: blob(3) }])),
  };
  r.createdID = (await api.customers.create({ name: 'Acme', planTier: 'pro', logo: new File(['PNG'], 'a.png') })).id;
  window.__result = r;
})().catch((e) => { window.__result = { fatal: String((e && e.stack) || e) }; });
true`, file.MaxProcessFileSize, crud.MaxMultipartBodyBytes)

	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	var r map[string]any
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/harness"),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedp.Evaluate[chromedp.Void](scenario),
		chromedptest.PollInto(`window.__result`, &r, chromedp.WithPollingTimeout(60*time.Second)),
	); err != nil {
		t.Fatalf("browser: %v", err)
	}
	if fatal, ok := r["fatal"]; ok {
		t.Fatalf("scenario failed in browser: %v", fatal)
	}
	for key, want := range map[string]string{
		"tooBig": "over the server's limit of 32 MiB per file", "bodyTooBig": "request is over the server's limit of 64 MiB",
		"nullValue": "is null", "unknown": "has no column", "batch": "a batch sends JSON",
	} {
		got, _ := r[key].(string)
		assertContains(t, got, want)
	}
	stub.check(t, r)
}
