package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// An eager prefetch is speculative and asks for a low fetch priority; a
// hover prefetch is about to become a click and keeps the default.
// Chrome reports the hint as the request's scheduler priority.
func TestPrefetchPriorityFollowsIntent(t *testing.T) {
	chromedptest.Parallel(t)
	srv, _ := newPreloadSite(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	prio := listenPrefetchPriorities(ctx)
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(srv.URL+"/hub"),
		chromedp.WaitVisible(chromedp.ID(`hub-screen`)),
		prio.seen("/eager"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.preload`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-detail').dispatchEvent(new PointerEvent('pointerover', {bubbles: true}))`),
		prio.seen("/detail"),
	)
	eager, _ := prio.get("/eager")
	hover, _ := prio.get("/detail")
	if !strings.Contains(eager, "Low") {
		t.Errorf("eager prefetch priority = %q, want Low or VeryLow", eager)
	}
	if strings.Contains(hover, "Low") {
		t.Errorf("hover prefetch priority = %q; a hover is about to be a click and must not yield", hover)
	}
}

// prefetchPriorities records the initial priority of each prefetch
// request, by path.
type prefetchPriorities struct {
	mu   sync.Mutex
	prio map[string]string
}

func listenPrefetchPriorities(ctx context.Context) *prefetchPriorities {
	p := &prefetchPriorities{prio: map[string]string{}}
	chromedp.Listen(ctx, func(ev any) {
		e, ok := ev.(*network.EventRequestWillBeSent)
		if !ok {
			return
		}
		if v, _ := e.Request.Headers["X-Gofastr-Prefetch"].(string); v != "1" {
			return
		}
		u, err := url.Parse(e.Request.URL)
		if err != nil {
			return
		}
		p.mu.Lock()
		p.prio[u.Path] = string(e.Request.InitialPriority)
		p.mu.Unlock()
	})
	return p
}

func (p *prefetchPriorities) get(path string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	v, ok := p.prio[path]
	return v, ok
}

// seen waits, as a step of chromedp.Do, for a prefetch of path.
func (p *prefetchPriorities) seen(path string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		for {
			if _, ok := p.get(path); ok {
				return nil
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("no prefetch of %s: %w", path, ctx.Err())
			case <-time.After(50 * time.Millisecond):
			}
		}
	})
}

// A poll is background freshness: its fetch asks for a low priority so
// it never contends with what the user is waiting on.
func TestPollFetchIsLowPriority(t *testing.T) {
	chromedptest.Parallel(t)
	page := `<!doctype html><html><head></head><body>
<div id="region" data-cui-poll="5s" data-cui-poll-src="/fresh">stale</div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/fresh": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<span>fresh</span>`)
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var mu sync.Mutex
	var got string
	chromedp.Listen(ctx, func(ev any) {
		if e, ok := ev.(*network.EventRequestWillBeSent); ok && strings.HasSuffix(e.Request.URL, "/fresh") {
			mu.Lock()
			got = string(e.Request.InitialPriority)
			mu.Unlock()
		}
	})
	if err := chromedp.Do(ctx,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`document.getElementById('region').textContent === 'fresh'`,
			chromedp.WithPollingInterval(200*time.Millisecond)),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(got, "Low") {
		t.Errorf("poll fetch priority = %q, want Low or VeryLow", got)
	}
}

// A widget's scheduled state poll asks for a low priority too; pollNow,
// the refresh after the user's own write, keeps the default. The first
// state request is the mount hydration, so only the ticks after it count.
func TestWidgetPollFetchIsLowPriority(t *testing.T) {
	chromedptest.Parallel(t)
	page := `<!doctype html><html><head></head><body>
<div class="cui-widget cui-pos-bottom-right" data-cui-widget="poller" role="status"><span data-cui-signal="count">0</span></div>
<script src="/__gofastr/runtime.js"></script></body></html>`
	base := startPollServer(t, page, map[string]http.HandlerFunc{
		"/__gofastr/widgets": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `[{"hidden":false,"cfg":{"name":"poller","position":"bottom-right",`+
				`"stylePath":"/core-ui/widget/poller/style.css","chromePath":"/core-ui/widget/poller/chrome",`+
				`"statePath":"/core-ui/widget/poller/state","pollMs":1000}}]`)
		},
		"/core-ui/widget/poller/state": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"count":1}`)
		},
		"/core-ui/widget/poller/chrome": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="poller" role="status"><span data-cui-signal="count">0</span></div>`)
		},
		"/core-ui/widget/poller/style.css": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css")
		},
	})
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	reqs := listenStateRequests(ctx)
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedp.Navigate(base+"/"),
		reqs.await(3, 100*time.Millisecond, func(n int, err error) error {
			return fmt.Errorf("saw %d state requests: %w", n, err)
		}),
	)
	ticks := reqs.snapshot()
	for i, p := range ticks[1:] {
		if !strings.Contains(p, "Low") {
			t.Errorf("scheduled state poll %d priority = %q, want Low or VeryLow (all: %v)", i+1, p, ticks)
		}
	}

	// pollNow is the refresh after the user's own write: it must not yield.
	chromedptest.MustDof(t, ctx, "chromedp",
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._widgets.poller.pollNow()`),
		reqs.await(len(ticks)+1, 20*time.Millisecond, func(_ int, err error) error {
			return fmt.Errorf("pollNow sent no state request: %w", err)
		}),
	)
	if p := reqs.snapshot()[len(ticks)]; strings.Contains(p, "Low") {
		t.Errorf("pollNow state request priority = %q; the refresh after a write must not yield", p)
	}
}

// stateRequests records the initial priority of each poller state
// request, in order.
type stateRequests struct {
	mu    sync.Mutex
	prios []string
}

func listenStateRequests(ctx context.Context) *stateRequests {
	s := &stateRequests{}
	chromedp.Listen(ctx, func(ev any) {
		if e, ok := ev.(*network.EventRequestWillBeSent); ok && strings.HasSuffix(e.Request.URL, "/poller/state") {
			s.mu.Lock()
			s.prios = append(s.prios, string(e.Request.InitialPriority))
			s.mu.Unlock()
		}
	})
	return s
}

func (s *stateRequests) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.prios...)
}

// await waits, as a step of chromedp.Do, checking every interval, until
// want state requests have been seen; fail words the error when ctx ends
// first, given the count seen.
func (s *stateRequests) await(want int, every time.Duration, fail func(n int, err error) error) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		for {
			n := len(s.snapshot())
			if n >= want {
				return nil
			}
			select {
			case <-ctx.Done():
				return fail(n, ctx.Err())
			case <-time.After(every):
			}
		}
	})
}
