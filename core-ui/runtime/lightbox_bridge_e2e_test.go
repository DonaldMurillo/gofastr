package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/internal/treegate"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// The lightbox module lives in framework/ui now, a registered behaviour
// this package cannot import (core-ui/runtime sits below it). These
// helpers read the REAL module and the REAL descriptor out of the
// tree — the module source by path, the registration by parsing the
// Go that declares it — so the regressions below run against what
// framework/ui actually ships, not a copy that would keep passing when
// the real descriptor drifted.

// lightboxModuleSource returns a lightbox module's source as shipped beside its Go.
//
//gofastr:test-reads framework/ui/lightbox.js framework/ui/lightbox-zoom.js framework/ui/lightbox.go
func lightboxModuleSource(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "framework", "ui", name+".js"))
	if err != nil {
		t.Fatalf("read framework/ui/%s.js: %v", name, err)
	}
	return string(raw)
}

// registerFrameworkLightbox isolates the registry and registers the
// lightbox behaviour exactly as framework/ui/lightbox.go declares it:
// source, markers, requirements and interactions all read from the
// tree. A drift in the real registration changes what these tests run
// against — the descriptor is never re-typed here.
func registerFrameworkLightbox(t *testing.T) {
	t.Helper()
	goSrc, err := os.ReadFile(filepath.Join("..", "..", "framework", "ui", "lightbox.go"))
	if err != nil {
		t.Fatalf("read framework/ui/lightbox.go: %v", err)
	}
	markers, non := treegate.MarkerSelectors(string(goSrc))
	if len(markers) == 0 || len(non) != 0 {
		t.Fatalf("could not read the lightbox registration's markers from framework/ui/lightbox.go: %v / unreadable %v", markers, non)
	}
	interactions, non := treegate.Interactions(string(goSrc))
	if len(interactions) == 0 || len(non) != 0 {
		t.Fatalf("could not read the lightbox registration's interactions from framework/ui/lightbox.go: unreadable %v", non)
	}
	requires, non := treegate.Requires(string(goSrc))
	if len(non) != 0 {
		t.Fatalf("could not read the lightbox registration's requirements: %v", non)
	}
	opts := []registry.BehaviorOption{registry.Markers(markers...)}
	if len(requires) > 0 {
		opts = append(opts, registry.Requires(requires...))
	}
	if len(interactions) > 0 {
		opts = append(opts, registry.Interactions(interactions...))
	}
	registry.IsolateForTest(t)
	registry.RegisterBehavior("lightbox-zoom", lightboxModuleSource(t, "lightbox-zoom"), registry.OnRequest())
	registry.RegisterBehavior("lightbox", lightboxModuleSource(t, "lightbox"), opts...)
}

// TestLightboxClickBeforeModuleLoadIsReplayed covers the cold-cache gap in
// issue #161. The marker scanner starts the lightbox module, but the
// module's own document click listener does not exist until that request
// completes. A click on the navigation control during that window must be
// prevented now, then replayed after the module arrives.
//
// Re-headed for the registered-behaviour world: the page carries the
// inline #gofastr-behaviors block built from the real registration (the
// kernel's own table no longer knows the lightbox), and the module is
// served from framework/ui/lightbox.js.
func TestLightboxClickBeforeModuleLoadIsReplayed(t *testing.T) {
	registerFrameworkLightbox(t)
	core, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	lightbox, ok := Module("lightbox")
	if !ok {
		t.Fatal("lightbox module not served after registration")
	}
	block := inlineBehaviorsBlock(t)

	moduleRequested := make(chan struct{})
	requestOnce := sync.Once{}
	moduleGate := make(chan struct{})
	var releaseOnce sync.Once
	releaseModule := func() { releaseOnce.Do(func() { close(moduleGate) }) }
	defer releaseModule()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(core))
	})
	mux.HandleFunc("/__gofastr/runtime/lightbox.js", func(w http.ResponseWriter, _ *http.Request) {
		requestOnce.Do(func() { close(moduleRequested) })
		<-moduleGate
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(lightbox))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head>`+block+`</head><body>
<div id="viewer" data-cui-widget="viewer"></div>
<a data-fui-lightbox-group="photos" data-cui-deeplink="src=one.jpg&group=photos">one</a>
<a data-fui-lightbox-group="photos" data-cui-deeplink="src=two.jpg&group=photos">two</a>
<script src="/__gofastr/runtime.js"></script>
<script>
window.__gofastr.loadedModules.widgets = true;
window.__gofastr._signals = {
  group: { value: 'photos' },
  src: { value: 'one.jpg' }
};
  window.__lbCall = '';
  window.__lbCallCount = 0;
  window.__gofastr.openWidget = function (name, opts) {
    window.__lbCallCount++;
    window.__lbCall = name + ':' + ((((opts || {}).params || {}).src) || '');
  };
  window.__nextDefaultPrevented = false;
document.addEventListener('click', function (e) {
  if (e.target && e.target.closest && e.target.closest('#next')) {
    window.__nextDefaultPrevented = e.defaultPrevented;
  }
});
document.getElementById('viewer').innerHTML =
  '<div data-cui-comp="ui-lightbox" data-fui-lightbox="viewer" data-fui-lightbox-nav="true">' +
  '<div id="zoom-viewport" data-fui-lightbox-viewport tabindex="0">' +
  '<img id="zoom-image" data-fui-lightbox-image width="200" height="200" src="data:image/gif;base64,R0lGODlhAQABAAAAACw="></div>' +
  '<button id="next" type="button" data-fui-lightbox-next>Next</button></div>';
</script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		// Use location assignment so this setup action does not wait for the
		// deliberately held dynamic module response to finish the load event.
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf("location.href = %q", srv.URL+"/")),
		chromedp.WaitVisible(chromedp.ID(`next`)),
	); err != nil {
		t.Fatalf("chromedp setup: %v", err)
	}

	select {
	case <-moduleRequested:
	case <-time.After(5 * time.Second):
		t.Fatal("lightbox module request did not start")
	}

	var prevented bool
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`next`)),
		chromedptest.EvalInto(`window.__nextDefaultPrevented`, &prevented),
	); err != nil {
		t.Fatalf("chromedp cold-cache click: %v", err)
	}
	if !prevented {
		t.Fatal("lightbox navigation click was not prevented synchronously while the module was loading")
	}
	var enterPrevention []bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`['next', 'zoom-viewport'].map(id => {
		const target = document.getElementById(id);
		target.focus();
		const event = new KeyboardEvent('keydown', {key: 'Enter', bubbles: true, cancelable: true});
		target.dispatchEvent(event);
		return event.defaultPrevented;
	})`, &enterPrevention)); err != nil {
		t.Fatalf("chromedp cold-cache Enter: %v", err)
	}
	if len(enterPrevention) != 2 || enterPrevention[0] || !enterPrevention[1] {
		t.Fatalf("cold-cache Enter prevented = %v for Next and viewport, want [false true]", enterPrevention)
	}

	releaseModule()
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr&&window.__gofastr.loadedModules&&window.__gofastr.loadedModules.lightbox)`,
			chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(25*time.Millisecond)),
		chromedp.Poll[chromedp.Void](`window.__lbCall === 'viewer:two.jpg'`,
			chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(25*time.Millisecond)),
		chromedp.Poll[chromedp.Void](`document.getElementById('zoom-image').hasAttribute('data-fui-zoomed')`,
			chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(25*time.Millisecond)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('next').click()`),
		chromedp.Poll[chromedp.Void](`window.__lbCallCount === 2`,
			chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(25*time.Millisecond)),
	); err != nil {
		t.Fatalf("chromedp replay: %v", err)
	}
}
