package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// TestFanout_ProducerUpdatesConsumersWithoutPerConsumerRequests is the
// headline proof of the store primitive: one producer RPC updates every
// presentational consumer client-side, with NO server round-trip per
// consumer. We assert (a) both consumers reflect the new value, and
// (b) the only dynamic request the click triggered was the single
// producer RPC, every other path counter stays zero.
func TestFanout_ProducerUpdatesConsumersWithoutPerConsumerRequests(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var renameHits, unexpectedHits int64
	var unexpectedMu sync.Mutex
	var unexpectedPaths []string

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/rename", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&renameHits, 1)
		// The response body becomes the new signal value (data-cui-rpc-signal).
		fmt.Fprint(w, "NewCo")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			// Ignore browser-default noise (favicon, devtools probes), we
			// only care about app requests a consumer might trigger.
			p := r.URL.Path
			// Ignore browser-default noise: favicon, devtools probes,
			// sourcemap fetches, any /__gofastr asset path.
			noise := p == "/favicon.ico" ||
				strings.HasPrefix(p, "/.well-known") ||
				strings.HasPrefix(p, "/__gofastr") ||
				strings.HasSuffix(p, ".map")
			if !noise {
				atomic.AddInt64(&unexpectedHits, 1)
				unexpectedMu.Lock()
				unexpectedPaths = append(unexpectedPaths, p)
				unexpectedMu.Unlock()
			}
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head>
  <script type="application/json" id="gofastr-signals">{"org.company":"Acme"}</script>
</head><body>
  <span id="c1" data-cui-signal="org.company">Acme</span>
  <strong id="c2" data-cui-signal="org.company">Acme</strong>
  <button id="producer" data-cui-rpc="/rename" data-cui-rpc-method="POST" data-cui-rpc-signal="org.company">Rename</button>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var c1Before, c2Before, c1After, c2After string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		// Seeded value is present before interaction.
		chromedptest.Into(&c1Before, chromedp.Text(chromedp.ID(`c1`))),
		chromedptest.Into(&c2Before, chromedp.Text(chromedp.ID(`c2`))),
		// One producer click.
		chromedp.Click(chromedp.ID(`producer`)),
		// Wait until the fan-out lands.
		chromedp.Poll[chromedp.Void](`document.getElementById('c1').textContent === 'NewCo'`),
		chromedptest.Into(&c1After, chromedp.Text(chromedp.ID(`c1`))),
		chromedptest.Into(&c2After, chromedp.Text(chromedp.ID(`c2`))),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	if c1Before != "Acme" || c2Before != "Acme" {
		t.Errorf("seed not stamped before interaction: c1=%q c2=%q", c1Before, c2Before)
	}
	if c1After != "NewCo" || c2After != "NewCo" {
		t.Errorf("fan-out failed: c1=%q c2=%q, want both NewCo", c1After, c2After)
	}
	if n := atomic.LoadInt64(&renameHits); n != 1 {
		t.Errorf("producer RPC hit %d times, want exactly 1", n)
	}
	if n := atomic.LoadInt64(&unexpectedHits); n != 0 {
		unexpectedMu.Lock()
		paths := unexpectedPaths
		unexpectedMu.Unlock()
		t.Errorf("a consumer triggered %d unexpected server request(s) %v — fan-out should be pure client-side", n, paths)
	}
}
