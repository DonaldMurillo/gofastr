package wasmhost_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost/wasmtest"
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
	if err := chromedptest.Poll(ctx, `!document.getElementById("status")`, time.Minute); err != nil {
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

const post = `await (async () => {
	const answer = await fetch("/passed", {method: "POST", body: "hi"});
	return [answer.headers.get("x-gofastr-answer"), await answer.text(), /\bapp=1/.test(document.cookie)].join(", ");
})()`

// submit has the page post a form to url.
func submit(t *testing.T, ctx context.Context, url string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`setTimeout(() => {
		const form = document.createElement("form");
		form.method = "post";
		form.action = %q;
		document.body.append(form);
		form.submit();
	})`, url)))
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
		_, _ = fmt.Fprintf(w, "server: %s %q %q %s", r.Method, body, r.Header.Get("Cookie"), r.Header.Get("Sec-Fetch-Site"))
	})
	until := func(expr string) {
		t.Helper()
		if err := chromedptest.Poll(ctx, `document.readyState === "complete" && `+expr, 20*time.Second); err != nil {
			t.Errorf("%s: %v; the page is %q", expr, err, lines(t, ctx, `return [location.href, document.body.innerText]`))
		}
	}

	got := lines(t, ctx, `return [await (await fetch("/env?name=GOFASTR_WASM_HOST")).text(), `+post+`, `+post+`]`)
	want := []string{"browser", `, server: POST "hi" "" same-origin, false`, `, server: POST "hi" "session=s" same-origin, false`}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}

	chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL+"/passed"))
	until(`document.body.innerText.startsWith("server: GET")`)
	submit(t, ctx, "/echo")
	until(`document.body.innerText.includes('"site":"same-origin"')`)

	chromedptest.MustDo(t, ctx, chromedp.Navigate(host.URL+"/passed?redirect"))
	until(fmt.Sprintf(`location.href === %q`, other.URL+"/"))
	submit(t, ctx, host.URL+"/passed")
	until(`document.body.innerText.startsWith("server: POST") && document.body.innerText.endsWith("same-site")`)

	host.Close()
	got = lines(t, ctx, `return [`+post+`]`)
	want = []string{`, the app's own answer to "hi", true`}
	if !slices.Equal(got, want) {
		t.Errorf("without the server got %q, want %q", got, want)
	}
}
