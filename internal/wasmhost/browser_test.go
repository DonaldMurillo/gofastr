package wasmhost_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost/wasmtest"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// openTestApp serves a browser build of jshost's test app, beside server when
// it is not nil, and returns a tab the app has answered in.
func openTestApp(t *testing.T, server http.HandlerFunc) (context.Context, *httptest.Server) {
	t.Helper()
	files, err := wasmhost.Browser(wasmtest.Build(t, "../../framework/internal/jshost/testdata/app"), map[string]string{"GOFASTR_WASM_HOST": "mine"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", wasmtest.StaticHost(files))
	if server != nil {
		mux.Handle("/passed", server)
	}
	host := httptest.NewServer(mux)
	t.Cleanup(host.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(2*time.Minute))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL+"/env"))
	if err := settles(ctx, `!document.getElementById("status")`, time.Minute); err != nil {
		t.Fatalf("the app did not start: %v", err)
	}
	return ctx, host
}

// lines runs an async function's body in the page and returns its array.
func lines(t *testing.T, ctx context.Context, body string) []string {
	t.Helper()
	var got []string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(async () => {`+body+`})()`, &got,
		func(p *runtime.EvaluateParams) { p.AwaitPromise = new(true) }))
	return got
}

// TestASecondCopyOfTheAppStopsTheFirst takes the epoch the way a newer worker
// does when it starts, and expects the older one to save nothing more.
//
//gofastr:test-reads framework/internal/jshost/
func TestASecondCopyOfTheAppStopsTheFirst(t *testing.T) {
	ctx, _ := openTestApp(t, nil)
	got := lines(t, ctx, `
		const save = async (body) => String((await fetch("/save", {method: "POST", body})).status);
		const load = async () => (await fetch("/load")).text();
		const out = [await save("mine"), await load()];
		const db = await new Promise((resolve) => {
			indexedDB.open("gofastr").onsuccess = ({target}) => resolve(target.result);
		});
		const tx = db.transaction("meta", "readwrite");
		tx.objectStore("meta").put(1000, "epoch");
		await new Promise((resolve) => (tx.oncomplete = resolve));
		db.close();
		return [...out, await save("from the old copy"), await load()];`)
	want := []string{"200", "mine <nil>", "500", "mine <nil>"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestTheAppIsToldWhichPageAsks loads two pages and has each ask again under a
// made up id.
//
//gofastr:test-reads framework/internal/jshost/
func TestTheAppIsToldWhichPageAsks(t *testing.T) {
	ctx, host := openTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%q", r.Header["X-Gofastr-Page"])
	})
	var seen []string
	for range 2 {
		chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL+"/echo"))
		got := lines(t, ctx, `
			const again = await (await fetch("/echo", {headers: {"X-Gofastr-Page": "made up"}})).json();
			return [JSON.parse(document.body.innerText).page, again.page, await (await fetch("/passed")).text()];`)
		if got[0] == "" || got[1] != got[0] || got[2] != "[]" {
			t.Errorf("the page, its request and the server have %q", got)
		}
		seen = append(seen, got[0])
	}
	if seen[0] == seen[1] {
		t.Errorf("two pages have the id %s", seen[0])
	}
}

const fetched = `await (async () => {
	const answer = await fetch("/passed", {method: "POST", body: "hi", headers: {"X-Gofastr-Page": "made up"}});
	return [answer.headers.get("x-gofastr-answer"), await answer.text(), /\bapp=1/.test(document.cookie)].join(", ");
})()`

// TestAHardReloadReachesTheApp reloads as Shift+Reload does, which the running
// worker does not answer.
//
//gofastr:test-reads framework/internal/jshost/
func TestAHardReloadReachesTheApp(t *testing.T) {
	boot, err := os.ReadFile("js/boot.html")
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	ctx, host := openTestApp(t, func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		_, _ = w.Write(boot)
	})
	chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL+"/passed"))
	asked.Store(0)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.before = true`),
		chromedptest.Send(page.Reload, page.ReloadParams{IgnoreCache: new(true)}))
	if err := settles(ctx, `!window.before && !!navigator.serviceWorker.controller`, 20*time.Second); err != nil || asked.Load() == 0 {
		t.Errorf("after a hard reload no worker answers the page: %v, the server was asked %d times", err, asked.Load())
	}
}

// settles polls expr through a navigation, whose half-made page has no body
// and may go away under the question.
func settles(ctx context.Context, expr string, timeout time.Duration) error {
	for deadline := time.Now().Add(timeout); ; time.Sleep(50 * time.Millisecond) {
		err := chromedptest.Poll(ctx, expr, time.Until(deadline))
		if err == nil || ctx.Err() != nil || time.Now().After(deadline) {
			return err
		}
	}
}

// TestTheAppIsToldWhereAVisitComesFrom arrives from another site with and
// without a referrer, by address and by form.
//
//gofastr:test-reads framework/internal/jshost/
func TestTheAppIsToldWhereAVisitComesFrom(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/hidden" {
			w.Header().Set("Referrer-Policy", "no-referrer")
		}
		_, _ = io.WriteString(w, "another site")
	}))
	defer other.Close()
	ctx, host := openTestApp(t, nil)
	lines(t, ctx, `
		await fetch("/set?cookie=" + encodeURIComponent("strict=1; HttpOnly; Path=/; SameSite=Strict"));
		await fetch("/set?cookie=" + encodeURIComponent("lax=1; HttpOnly; Path=/"));
		await fetch("/set?cookie=" + encodeURIComponent("open=1; Path=/echo"));
		await fetch("/echo");
		return [];`)
	visit := func(from, how string) {
		t.Helper()
		chromedptest.MustDo(t, ctx, chromedp.Navigate(from), chromedp.Evaluate[chromedp.Void](how))
	}
	link := func(path string) string {
		return fmt.Sprintf(`setTimeout(() => (location.href = %q))`, host.URL+path)
	}
	check := func(what, want string) {
		t.Helper()
		got := `(() => {
			if (location.pathname !== "/echo") return "";
			const {method, site, cookie, origins} = JSON.parse(document.body.innerText);
			return [method, site, cookie, origins].join(" ");
		})()`
		if err := settles(ctx, `document.readyState === "complete" && `+got+` === `+strconv.Quote(want), 10*time.Second); err != nil {
			t.Errorf("%s: %q, want %q (%v)", what, lines(t, ctx, `return [location.href, `+got+`]`), want, err)
		}
	}
	const all = "open=1; strict=1; lax=1; a=1; b=2"

	chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL+"/echo"))
	check("the address bar", "GET none "+all+" ")
	visit(host.URL+"/echo", link("/echo?own"))
	check("the app's own link", "GET same-origin "+all+" ")
	visit(host.URL+"/echo", `setTimeout(() => {
		const a = document.createElement("a");
		a.href = "/echo?left-out";
		a.rel = "noreferrer";
		document.body.append(a);
		a.click();
	})`)
	check("the app's own link without a referrer", "GET same-origin "+all+" ")
	visit(host.URL+"/echo", post("/echo"))
	check("the app's own form", "POST same-origin "+all+" "+host.URL)
	for path, origin := range map[string]string{"/plain": other.URL, "/hidden": "null"} {
		visit(other.URL+path, link("/echo"))
		check("a link from another site's "+path, "GET cross-site open=1; lax=1; a=1; b=2 ")
		visit(other.URL+path, post(host.URL+"/echo"))
		check("a form of another site's "+path, "POST cross-site  "+origin)

		visit(other.URL+path, link("/members"))
		if err := settles(ctx, `document.body.innerText.startsWith("members ")`, 10*time.Second); err != nil {
			t.Errorf("a link from another site's %s to a page for members ends at %q (%v)", path, lines(t, ctx, `return [location.href, document.body.innerText]`), err)
		}
	}
}

// workerParts opens a blank page and returns an expression there that is an
// object with functions of sw.js, given as an object literal. No worker runs.
func workerParts(t *testing.T, parts string) (context.Context, string) {
	t.Helper()
	files, err := wasmhost.Browser(wasmhost.App{WasmExec: []byte("globalThis.Go = class {};")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	script, err := json.Marshal(string(files["sw.js"]) + "\nreturn " + parts)
	if err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(host.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(time.Minute))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL))
	return ctx, fmt.Sprintf("new Function(%s)()", script)
}

// TestTheBrowserStoreHoldsWhatTheDiskDoes runs the disk over IndexedDB in a
// page, where the test sees the transactions and can refuse one.
func TestTheBrowserStoreHoldsWhatTheDiskDoes(t *testing.T) {
	ctx, parts := workerParts(t, `{disk: gofastrDisk, open: gofastrOpenDB, store: gofastrBrowserStore}`)
	got := lines(t, ctx, "const {disk, open, store} = "+parts+";\n"+testdata(t, "store.js"))
	want := []string{
		"2 files, sectors 0 1 2 0", "1 files, sectors 0", "/a 10 bytes", "durability strict",
		"both refused", "1 files, sectors 0", "/a 10 bytes", "another copy of the app took over its files",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestARequestWithoutAReferrer covers a browser that does not say which page a
// visit replaces, and a form whose page a sandbox left without an origin.
func TestARequestWithoutAReferrer(t *testing.T) {
	ctx, parts := workerParts(t, `{answer: gofastrAnswer, run: (app) => (gofastrRunning = app)}`)
	got := lines(t, ctx, "const {answer, run} = "+parts+`;
		const seen = [];
		run({
			cookies: {header: async () => "", take() {}},
			handle: async ({url, headers}) => {
				const all = new Headers(headers), origin = all.get("origin");
				seen.push(all.get("sec-fetch-site") + " " + (origin === location.origin ? "own" : origin));
				return {status: 200, headers: url.endsWith("?go") ? [["refresh", "0;url=/next?a=1"]] : [], body: null};
			},
		});
		const ask = (path, more) => answer({mode: "navigate", method: "GET", url: location.origin + path, headers: new Headers(),
			referrer: "", referrerPolicy: "no-referrer", clone() { return this; }, arrayBuffer: async () => new ArrayBuffer(0), ...more}, "new", "");
		for (const path of ["/next?a=1", "/hop?go", "/next?a=1", "/next?a=1"]) await ask(path);
		await ask("/form", {method: "POST", referrerPolicy: "strict-origin-when-cross-origin"});
		await ask("/call", {method: "POST", mode: "cors"});
		return seen;`)
	want := []string{"cross-site null", "cross-site null", "same-origin null", "cross-site null", "cross-site null", "same-origin own"}
	if !slices.Equal(got, want) {
		t.Errorf("the site and origin the app sees are %q, want %q", got, want)
	}
}

// TestTheAppHearsHowARequestItPassedOnEnded covers a sign-in that worked though
// its answer never reached the page: the server sets a cookie, redirects, and
// drops the second connection.
//
//gofastr:test-reads framework/internal/jshost/
func TestTheAppHearsHowARequestItPassedOnEnded(t *testing.T) {
	ctx, host := openTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RawQuery {
		case "hop":
			w.Header().Set("Set-Cookie", "session=s; Path=/; HttpOnly")
			http.Redirect(w, r, "/passed?drop", http.StatusSeeOther)
		case "drop":
			panic(http.ErrAbortHandler)
		}
		_, _ = fmt.Fprintf(w, "server: %q", r.Header["X-Gofastr-Answered"])
	})
	got := lines(t, ctx, `
		const forged = {headers: {"X-Gofastr-Answered": "no"}};
		const out = [await (await fetch("/passed?script", forged)).text()];
		await fetch("/told?forged", {method: "POST", ...forged});
		out.push(await fetch("/passed?hop").then(() => "answered", () => "failed"));
		return out;`)
	if want := []string{"server: []", "the app's own answer"}; got[0] != want[0] || got[1] == "failed" {
		t.Errorf("got %q, want %q and the app's own answer", got, want)
	}
	for _, path := range []string{"/passed?visit", "/passed?hop"} {
		chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL+path))
	}
	got = lines(t, ctx, `return await (await fetch("/told")).json()`)
	want := []string{"script yes", "forged ", "hop yes", "visit yes", "hop yes", "drop no"}
	if !slices.Equal(got, want) {
		t.Errorf("the app heard %q, want %q", got, want)
	}
}

// TestThePageWaitsUntilTheAppHasHeard also covers a visit somebody stopped,
// which can have signed them in, and an app that cannot be told.
func TestThePageWaitsUntilTheAppHasHeard(t *testing.T) {
	ctx, parts := workerParts(t, `{answer: gofastrAnswer, run: (app) => (gofastrRunning = app)}`)
	got := lines(t, ctx, "const {answer, run} = "+parts+`;
		const out = [];
		let stopped = false;
		run({
			cookies: {header: async () => "", take() {}},
			handle: async ({method, url, headers}) => {
				if (method !== "POST") return {status: 503, headers: [], body: null, passOn: true, tell: "/told?id=1"};
				await new Promise((resolve) => setTimeout(resolve, 50));
				if (stopped) throw new Error("stopped");
				out.push(url.replace(location.origin, "") + " " + new Headers(headers).get("x-gofastr-answered"));
				return {status: 204, headers: [], body: null};
			},
		});
		const ask = async (init) => out.push(String((await answer(new Request("/", {redirect: "manual", ...init}), "new", "")).status));
		await ask();
		await ask({signal: AbortSignal.abort()});
		stopped = true;
		await ask();
		return out;`)
	want := []string{"/told?id=1 yes", "404", "/told?id=1 yes", "503", "404"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestTheAppThatRunsHearsHowARequestEnded covers one that asked and stopped
// before the server answered, so that its successor is the one to tell.
func TestTheAppThatRunsHearsHowARequestEnded(t *testing.T) {
	ctx, parts := workerParts(t, `{answer: gofastrAnswer, run: (app) => (gofastrRunning = app)}`)
	got := lines(t, ctx, "const {answer, run} = "+parts+`;
		const out = [];
		const app = (name, next) => ({
			cookies: {header: async () => "", take() {}},
			handle: async ({method}) => {
				out.push(name + " " + method);
				if (method === "POST") return {status: 204, headers: [], body: null};
				run(next);
				return {status: 503, headers: [], body: null, passOn: true, tell: "/told?id=1"};
			},
		});
		run(app("first", app("second")));
		await answer(new Request("/"), "new", "");
		return out;`)
	if want := []string{"first GET", "second POST"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// post is a script that has the page post a form to url.
func post(url string) string {
	return fmt.Sprintf(`setTimeout(() => {
		const form = document.createElement("form");
		form.method = "post";
		form.action = %q;
		document.body.append(form);
		form.submit();
	})`, url)
}

// TestTheServerGetsTheTokenTheAppNames covers a page the app drew, whose own
// token the server does not take: its script, its beacon, and its form, which a
// page sends without headers.
//
//gofastr:test-reads framework/internal/jshost/
func TestTheServerGetsTheTokenTheAppNames(t *testing.T) {
	ctx, host := openTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.PostFormValue("then") != "" {
			http.Redirect(w, r, "/passed?token&then", http.StatusSeeOther)
			return
		}
		body, _ := io.ReadAll(r.Body)
		_, _ = fmt.Fprintf(w, "server: %s %q %q %q %s", r.Method, r.PostForm["a"], body, r.Header["X-Csrf-Token"], r.Header.Get("Sec-Fetch-Site"))
	})
	got := lines(t, ctx, `
		const send = async (path) => {
			const answer = await fetch(path, {method: "POST", body: "hi", headers: {"X-CSRF-Token": "of the app"}});
			return (await answer.text()) + ", " + answer.headers.get("X-Gofastr-Csrf");
		};
		const beacon = await fetch("/passed?token", {method: "POST", body: "hi", mode: "no-cors", keepalive: true}); // what sendBeacon does
		return [await send("/passed?token"), await send("/passed"), await beacon.text()];`)
	want := []string{`server: POST [] "hi" ["of the server"] same-origin, null`, `server: POST [] "hi" ["of the app"] same-origin, null`,
		`server: POST [] "hi" ["of the server"] same-origin`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	for field, want := range map[string]string{
		"a":    `server: POST ["1"] "" ["of the server"] same-origin`,
		"then": `server: GET [] "" [] same-origin`,
	} {
		chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL+"/env"), chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`setTimeout(() => {
			const form = document.createElement("form");
			form.method = "post";
			form.action = "/passed?token";
			form.innerHTML = '<input name="%s" value="1">';
			document.body.append(form);
			form.submit();
		})`, field)))
		if err := settles(ctx, fmt.Sprintf(`document.body.innerText === %q`, want), 20*time.Second); err != nil {
			t.Errorf("a form with %s: %q, want %q (%v)", field, lines(t, ctx, `return [location.href, document.body.innerText]`), want, err)
		}
	}
}

// TestTheServerAnswersWhatTheAppPassesOn covers what a sign-in needs of it: the
// body, the server's HttpOnly cookie, a redirect to another site, and the
// site a request came from.
//
//gofastr:test-reads framework/internal/jshost/
func TestTheServerAnswersWhatTheAppPassesOn(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "another site")
	}))
	defer other.Close()
	ctx, host := openTestApp(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			http.Redirect(w, r, other.URL, http.StatusSeeOther)
			return
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Set-Cookie", "session=s; Path=/; HttpOnly")
		w.Header().Set("Referrer-Policy", "no-referrer")
		_, _ = fmt.Fprintf(w, "server: %s %q %q %s%s", r.Method, body, r.Header.Get("Cookie"), r.Header.Get("X-Gofastr-Page"), r.Header.Get("Sec-Fetch-Site"))
	})
	until := func(expr string) {
		t.Helper()
		if err := settles(ctx, `document.readyState === "complete" && `+expr, 20*time.Second); err != nil {
			t.Errorf("%s: %v; the page is %q", expr, err, lines(t, ctx, `return [location.href, document.body.innerText]`))
		}
	}

	got := lines(t, ctx, `return [await (await fetch("/env?name=GOFASTR_WASM_HOST")).text(), `+fetched+`, `+fetched+`]`)
	want := []string{"browser", `, server: POST "hi" "" same-origin, false`, `, server: POST "hi" "session=s" same-origin, false`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}

	chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL+"/passed"))
	until(`document.body.innerText.startsWith("server: GET")`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](post("/echo")))
	until(`document.body.innerText.includes('"site":"same-origin"')`)

	chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL+"/passed?redirect"))
	until(fmt.Sprintf(`location.href === %q`, other.URL+"/"))
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](post(host.URL+"/passed")))
	until(`document.body.innerText.startsWith("server: POST") && document.body.innerText.endsWith("same-site")`)

	host.Close()
	got = lines(t, ctx, `return [`+fetched+`]`)
	want = []string{`, the app's own answer to "hi", true`}
	if !slices.Equal(got, want) {
		t.Errorf("without the server got %q, want %q", got, want)
	}
}
