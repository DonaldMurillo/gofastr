package runtime

import (
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestStaticActionsSkipRequests(t *testing.T) {
	chromedptest.Parallel(t)
	for _, static := range []bool{true, false} {
		t.Run(fmt.Sprint(static), func(t *testing.T) { staticActionsSkipRequests(t, static) })
	}
}

// staticActionsSkipRequests checks server actions post and mount in the
// live runtime and stay silent, with a notice, in the static one.
func staticActionsSkipRequests(t *testing.T, static bool) {
	var posts atomic.Int32
	srv := staticActionsServer(t, static, &posts)
	defer srv.Close()
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	var mounts, localClicks int
	var notice bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL),
		chromedp.Poll[chromedp.Void](`document.readyState === 'complete' && !!window.__gofastr.loadedModules.actionloader`),
		chromedp.Click("#save"),
		chromedp.Poll[chromedp.Void](`window.saved === true`),
		chromedptest.EvalInto(`document.body.innerText.includes('Needs the Go server.')`, &notice),
		chromedp.Click("#local"),
		chromedptest.EvalInto(`window.localClicks`, &localClicks),
		// The URL moves before the swap does. Inserting on the URL
		// alone landed in the page being replaced about one run in
		// five, and the swap took the late component with it (its
		// module loaded, its mount never ran). gofastr:navigate is
		// the runtime's word that the new page is in.
		chromedp.Evaluate[chromedp.Void](`window.addEventListener('gofastr:navigate', () => { window.naved = true; }, {once: true})`),
		chromedp.Click("#next"),
		chromedp.Poll[chromedp.Void](`window.naved === true && location.pathname === '/next'`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('insert').innerHTML = '<div data-component="late-comp"><i data-action-mount="mount"></i></div>'`),
		chromedp.Poll[chromedp.Void](`window.lateLoaded === true`),
	)
	// Live mode waits for the late component's mount and its post;
	// a fixed pause lost them on a loaded runner. Static mode
	// asserts that nothing happens, so it can only wait and look.
	wantMounts, wantPosts := int32(3), int32(4)
	if static {
		wantMounts, wantPosts = 0, 0
		chromedptest.MustDo(t, ctx, chromedp.Sleep(150*time.Millisecond))
	}
	mounts = staticActionsMounts(t, ctx, static, &posts, wantMounts, wantPosts)
	if localClicks != 1 {
		t.Errorf("client-only action fired %d times", localClicks)
	}
	if static {
		if posts.Load() != 0 || mounts != 0 || !notice {
			t.Errorf("static: posts=%d mounts=%d notice=%v; want 0, 0, true", posts.Load(), mounts, notice)
		}
	} else if posts.Load() != 4 || mounts != 3 {
		t.Errorf("live: posts=%d mounts=%d; want 4, 3", posts.Load(), mounts)
	}
}

// staticActionsServer serves a page with server actions and a late
// component on the live runtime, or the static one when static,
// counting action posts in posts.
func staticActionsServer(t *testing.T, static bool, posts *atomic.Int32) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if static {
		js, err = StaticJS()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("static=%v gzip6=%d gzip1=%d", static, gzipSize(t, js), gzipSizeAt(t, js, gzip.BestSpeed))
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	mux.HandleFunc("/__gofastr/action", func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	})
	mux.HandleFunc("/__gofastr/widgets.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("/__gofastr/widget/late-comp.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, `window.__gofastr.register('late-comp', {mount: () => {window.mounts++; return window.__gofastr._serverActionFor('late-comp', 'load');}}); window.lateLoaded = true;`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/next"}]</script><script>window.__gofastr_actions={'late-comp':'h1'};</script></head><body><main>
<div data-component="server-demo"><i data-action-mount="mount"></i><button id="save" data-action="save">save</button><button id="local" data-action="local">local</button></div>
<a id="next" href="/next">next</a><div id="insert"></div></main><script src="/runtime.js"></script>
<script>window.mounts=0; window.localClicks=0; window.__gofastr.register('server-demo', {
mount: () => {window.mounts++; return window.__gofastr._serverActionFor('server-demo', 'load');},
save: async () => {await window.__gofastr._serverActionFor('server-demo', 'save'); window.saved=true;},
local: () => {window.localClicks++;}});</script></body></html>`)
	})
	return httptest.NewServer(mux)
}

// staticActionsMounts reads the mount count, in live mode once the
// late component's mount and post are in or ten seconds pass.
func staticActionsMounts(t *testing.T, ctx context.Context, static bool, posts *atomic.Int32, wantMounts, wantPosts int32) int {
	t.Helper()
	var mounts int
	deadline := time.Now().Add(10 * time.Second)
	for {
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.mounts`, &mounts))
		if static || (int32(mounts) >= wantMounts && posts.Load() >= wantPosts) || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return mounts
}
