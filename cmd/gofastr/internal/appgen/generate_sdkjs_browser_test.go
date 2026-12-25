package appgen

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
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
	if err != nil {
		t.Fatal(err)
	}
	files, err := renderSDKFiles(spec, []string{"js"}, false)
	if err != nil {
		t.Fatal(err)
	}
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
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatal(err)
	}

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
	if err != nil {
		t.Fatal(err)
	}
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
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](browserRoundTripScenario)); err != nil {
		t.Fatalf("start scenario: %v", err)
	}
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
