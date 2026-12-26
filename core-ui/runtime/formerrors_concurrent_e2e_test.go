package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// Form A's refusal is read a beat after the module fills the polite
// region. An unrelated form B whose success lands in that beat clears
// only its own errors: before the fix its clear() cancelled the one
// pending announcement, so A's refusal was never read. B's answer is
// held in the host transport and released the moment A's control is
// marked invalid, so it lands inside the beat on every run.
func TestOtherFormSuccessKeepsTheRefusalAnnouncement(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct{ name, formB string }{
		{"rpc", `<form id="b" data-cui-rpc="/rpc/ok" data-cui-rpc-method="POST">`},
		{"plain form", `<form id="b" action="/rpc/ok" method="POST" data-cui-spa>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := concurrentFormsServer(t, tc.formB)
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			var released bool
			var text string
			if err := chromedp.Do(ctx,
				chromedp.Navigate(srv.URL+"/"),
				chromedp.WaitVisible(chromedp.ID(`go-b`)),
				chromedp.Click(chromedp.ID(`go-b`)),
				chromedp.Poll[chromedp.Void](`!!window.__releaseB`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Click(chromedp.ID(`go-a`)),
				chromedp.Poll[chromedp.Void](`window.__released && document.getElementById('b').getAttribute('aria-busy') !== 'true'`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Sleep(300*time.Millisecond), // past the 50ms beat
				chromedptest.EvalInto(`!!window.__released`, &released),
				chromedptest.EvalInto(`document.getElementById('cui-form-errors')?.textContent || ''`, &text),
			); err != nil {
				t.Fatalf("chromedp: %v", err)
			}
			if !released {
				t.Fatal("form B's answer was never released: the fixture did not overlap the two submissions")
			}
			if want := "Email: is required"; text != want {
				t.Errorf("after form B's success the region reads %q, want form A's refusal %q", text, want)
			}
		})
	}
}

func concurrentFormsServer(t *testing.T, formB string) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	page := `<!doctype html><html><head><title>two forms</title><script>
window.__gofastr_transport = (input, init) => {
  const p = fetch(input, init);
  if (!String((input && input.url) || input).includes('/rpc/ok')) return p;
  return new Promise((r) => { window.__releaseB = () => r(p); });
};
</script></head><body>
<form id="a" data-cui-rpc="/rpc/refuse" data-cui-rpc-method="POST">
  <div data-hui-field=""><label for="a-email">Email</label><input id="a-email" name="email" value=""></div>
  <button type="submit" id="go-a">Save A</button>
</form>
` + formB + `
  <div data-hui-field=""><label for="b-name">Name</label><input id="b-name" name="name" value="x"></div>
  <button type="submit" id="go-b">Save B</button>
</form>
<script>
new MutationObserver(() => {
  if (document.getElementById('a-email').getAttribute('aria-invalid') !== 'true' || !window.__releaseB || window.__released) return;
  window.__released = true;
  window.__releaseB();
}).observe(document.getElementById('a-email'), { attributes: true, attributeFilter: ['aria-invalid'] });
</script>
<script src="/__gofastr/runtime.js"></script></body></html>`
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/rpc/refuse", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, `{"error":"validation failed","fields":{"email":["is required"]}}`)
	})
	mux.HandleFunc("/rpc/ok", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}
