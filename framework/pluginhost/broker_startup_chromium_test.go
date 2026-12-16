//go:build chromium

package pluginhost

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/browserpath"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

func TestBrokerWaitsForDeferredAdapters(t *testing.T) {
	path, ok := browserpath.Find()
	if !ok {
		t.Skip("Chrome or Chromium is not installed")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/broker.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Write(brokerJSBytes)
	})
	mux.HandleFunc("/adapter.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		fmt.Fprint(w, `window.__gofastrPluginHost.register("test", {manifest: {
			entry: "/frame.html", sandbox: ["allow-scripts"], minHeight: "100px", title: "Test plugin"
		}});`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/frame.html" {
			fmt.Fprint(w, "<!doctype html><title>Plugin frame</title>")
			return
		}
		fmt.Fprint(w, `<!doctype html><html><head>
			<script defer src="/broker.js"></script><script defer src="/adapter.js"></script>
			</head><body><div data-fui-plugin="test"></div></body></html>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	alloc, cancelAlloc := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(path), chromedp.NoSandbox, chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second))...)
	defer cancelAlloc()
	browser, cancelBrowser := chromedp.NewContext(alloc)
	defer cancelBrowser()
	ctx, cancel := context.WithTimeout(browser, 30*time.Second)
	defer cancel()
	var mounted bool
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL), chromedptest.EvalInto(`!!document.querySelector('[data-fui-plugin="test"] iframe')`, &mounted)); err != nil {
		t.Fatal(err)
	}
	if !mounted {
		t.Fatal("deferred broker scanned before the following adapter registered")
	}
}

// A dynamically inserted broker can run after DOMContentLoaded while an
// unrelated image still keeps readyState interactive. Waiting for that event
// again would leave the broker unbooted, without its navigation cleanup.
func TestBrokerInjectedAfterDOMContentLoaded(t *testing.T) {
	path, ok := browserpath.Find()
	if !ok {
		t.Skip("Chrome or Chromium is not installed")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/broker.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Write(brokerJSBytes)
	})
	mux.HandleFunc("/hold.png", func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><script>
			document.addEventListener("DOMContentLoaded", () => window.domReady = true);
			</script><img src="/hold.png" alt="">`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	alloc, cancelAlloc := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(path), chromedp.NoSandbox, chromedp.WSURLReadTimeout(90*time.Second), chromedp.StartTimeout(90*time.Second))...)
	defer cancelAlloc()
	browser, cancelBrowser := chromedp.NewContext(alloc)
	defer cancelBrowser()
	ctx, cancel := context.WithTimeout(browser, 15*time.Second)
	defer cancel()
	if err := chromedp.Do(ctx,
		// CDP navigation returns before load, which the held image prevents.
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, cdppage.Navigate, cdppage.NavigateParams{URL: srv.URL})
			return err
		}),
		chromedp.Poll[chromedp.Void](`window.domReady === true && document.readyState === "interactive"`),
		chromedp.Evaluate[chromedp.Void](`(() => {
			const addListener = window.addEventListener;
			window.addEventListener = function(type, ...args) {
				if (type === "gofastr:navigate") window.brokerBooted = true;
				return addListener.call(this, type, ...args);
			};
			const script = document.createElement("script");
			script.src = "/broker.js";
			document.head.appendChild(script);
		})()`),
		chromedp.Poll[chromedp.Void](`window.brokerBooted === true`, chromedp.WithPollingTimeout(3*time.Second)),
	); err != nil {
		t.Fatalf("late broker must install its navigation lifecycle: %v", err)
	}
}
