package chromedptest

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

func slotIDs(ctx context.Context) (cdp.BrowserContextID, target.ID) {
	c := chromedp.FromContext(ctx)
	return c.BrowserContextID, c.Target.TargetID
}

// TestReusableReusesSameWindowSlot: two sequential Reusable tests on the
// same shared Chrome check out the same BrowserContext and window target.
func TestReusableReusesSameWindowSlot(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	var firstBC, secondBC cdp.BrowserContextID
	var firstTarget, secondTarget target.ID
	var firstPID, secondPID int
	t.Run("first", func(t *testing.T) {
		ctx := Context(t, Reusable())
		firstPID = chromePID(t, ctx)
		firstBC, firstTarget = slotIDs(ctx)
	})
	t.Run("second", func(t *testing.T) {
		ctx := Context(t, Reusable())
		secondPID = chromePID(t, ctx)
		secondBC, secondTarget = slotIDs(ctx)
	})
	if firstPID != secondPID {
		t.Fatalf("sequential Reusable calls used different Chromes: %d vs %d", firstPID, secondPID)
	}
	if firstBC != secondBC || firstTarget != secondTarget {
		t.Fatalf("second Reusable call did not reuse slot: (%s,%s) vs (%s,%s)", firstBC, firstTarget, secondBC, secondTarget)
	}
}

// TestReusableIsolatesStorageCookiesAndCacheOnSameOrigin: a reused slot
// wipes cookies, localStorage, sessionStorage and CacheStorage even when
// the next test navigates to the exact same origin.
func TestReusableIsolatesStorageCookiesAndCacheOnSameOrigin(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	var firstTarget, secondTarget target.ID
	t.Run("writer", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, firstTarget = slotIDs(ctx)
		MustDo(t, ctx,
			chromedp.Navigate(url),
			chromedp.Evaluate[chromedp.Void](`
				document.cookie = "leak=1; path=/";
				localStorage.setItem("leak", "1");
				sessionStorage.setItem("leak", "1");
			`),
			chromedp.Evaluate[chromedp.Void](`(async () => {
				if (window.caches) {
					const c = await caches.open("leak-cache");
					await c.put("/k", new Response("v"));
				}
			})()`, chromedp.EvalAwaitPromise),
		)
	})
	t.Run("reader", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, secondTarget = slotIDs(ctx)
		var cookie, ls, ss string
		var cacheCount int
		MustDo(t, ctx,
			chromedp.Navigate(url),
			EvalInto(`document.cookie`, &cookie),
			EvalInto(`String(localStorage.getItem("leak"))`, &ls),
			EvalInto(`String(sessionStorage.getItem("leak"))`, &ss),
		)
		var err error
		cacheCount, err = chromedp.Run(ctx, chromedp.Evaluate[int](`(async () => window.caches ? (await caches.keys()).length : 0)()`, chromedp.EvalAwaitPromise))
		if err != nil {
			t.Fatal(err)
		}
		if cookie != "" || ls != "null" || ss != "null" || cacheCount != 0 {
			t.Fatalf("leaked state on reused slot: cookie=%q localStorage=%q sessionStorage=%q caches=%d", cookie, ls, ss, cacheCount)
		}
	})
	if firstTarget != secondTarget {
		t.Fatalf("reader did not reuse writer's slot (%s vs %s), so isolation was not proved", firstTarget, secondTarget)
	}
}

// TestReusableResetsEmulationOverrides: media features, script execution,
// touch/focus emulation, timezone, and viewport overrides do not leak
// across tests sharing a pooled window.
func TestReusableResetsEmulationOverrides(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	var firstTarget, secondTarget target.ID
	t.Run("override", func(t *testing.T) {
		ctx := Context(t, Reusable(), WindowSize(390, 844))
		_, firstTarget = slotIDs(ctx)
		MustDo(t, ctx,
			Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
				Features: []*emulation.MediaFeature{
					{Name: "prefers-reduced-motion", Value: "reduce"},
					{Name: "prefers-color-scheme", Value: "dark"},
				},
			}),
			Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true}),
			Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}),
			Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: "Asia/Tokyo"}),
			Send(emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: true}),
			chromedp.Navigate(url),
		)
	})
	t.Run("baseline", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, secondTarget = slotIDs(ctx)
		var reduced, dark bool
		var sum int
		var size [2]int
		MustDo(t, ctx,
			chromedp.Navigate(url),
			EvalInto(`matchMedia("(prefers-reduced-motion: reduce)").matches`, &reduced),
			EvalInto(`matchMedia("(prefers-color-scheme: dark)").matches`, &dark),
			EvalInto(`1 + 1`, &sum),
			EvalInto(`[innerWidth, innerHeight]`, &size),
		)
		if reduced || dark || sum != 2 || size != [2]int{defaultWindowW, defaultWindowH} {
			t.Fatalf("emulation leaked: reduced=%v dark=%v sum=%d size=%v", reduced, dark, sum, size)
		}
	})
	if firstTarget != secondTarget {
		t.Fatalf("baseline did not reuse override's slot (%s vs %s)", firstTarget, secondTarget)
	}
}

// TestReusableDetachesListenersBetweenTests: a chromedp.Listen callback
// registered in one Reusable test stops receiving events before the next
// test reuses the same target.
func TestReusableDetachesListenersBetweenTests(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	var firstEvents atomic.Int32
	var firstTarget, secondTarget target.ID
	t.Run("first", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, firstTarget = slotIDs(ctx)
		if err := chromedp.Listen(ctx, func(ev any) {
			if _, ok := ev.(*network.EventRequestWillBeSent); ok {
				firstEvents.Add(1)
			}
		}); err != nil {
			t.Fatal(err)
		}
		MustDo(t, ctx, Send(network.Enable, network.EnableParams{}), chromedp.Navigate(url))
	})
	afterFirst := firstEvents.Load()
	if afterFirst == 0 {
		t.Fatal("first listener saw zero network events")
	}
	t.Run("second", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, secondTarget = slotIDs(ctx)
		MustDo(t, ctx, Send(network.Enable, network.EnableParams{}), chromedp.Navigate(url))
	})
	if firstTarget != secondTarget {
		t.Fatalf("second did not reuse first's slot (%s vs %s)", firstTarget, secondTarget)
	}
	if got := firstEvents.Load(); got != afterFirst {
		t.Fatalf("first test's listener received %d events from the second test", got-afterFirst)
	}
}

// TestReusableDiscardsMultiOriginSlot: a test that visits more than one
// origin disposes its BrowserContext on cleanup so earlier origins cannot
// retain sessionStorage in the tab.
func TestReusableDiscardsMultiOriginSlot(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	urlA := originServer(t)
	urlB := originServer(t)
	var firstBC, secondBC cdp.BrowserContextID
	t.Run("multi-origin", func(t *testing.T) {
		ctx := Context(t, Reusable())
		firstBC, _ = slotIDs(ctx)
		MustDo(t, ctx,
			chromedp.Navigate(urlA),
			chromedp.Evaluate[chromedp.Void](`sessionStorage.setItem("originA", "1")`),
			chromedp.Navigate(urlB),
		)
	})
	t.Run("next", func(t *testing.T) {
		ctx := Context(t, Reusable())
		secondBC, _ = slotIDs(ctx)
		var ss string
		MustDo(t, ctx, chromedp.Navigate(urlA), EvalInto(`String(sessionStorage.getItem("originA"))`, &ss))
		if ss != "null" {
			t.Fatalf("originA sessionStorage leaked: %q", ss)
		}
	})
	if firstBC == secondBC {
		t.Fatalf("multi-origin BrowserContext %s was recycled instead of disposed", firstBC)
	}
}

// TestReusableDiscardsReplacedOriginSlot: a test that replaces its history
// entry via location.replace to a second origin disposes its BrowserContext so
// the earlier origin's localStorage cannot leak into a later checkout.
func TestReusableDiscardsReplacedOriginSlot(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	urlA := originServer(t)
	urlB := originServer(t)
	var firstBC, secondBC cdp.BrowserContextID
	t.Run("replace-origin", func(t *testing.T) {
		ctx := Context(t, Reusable())
		firstBC, _ = slotIDs(ctx)
		MustDo(t, ctx,
			chromedp.Navigate(urlA),
			chromedp.Evaluate[chromedp.Void](`localStorage.setItem("originA", "1")`),
			chromedp.Evaluate[chromedp.Void](`location.replace(`+"`"+urlB+"`"+`)`),
		)
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var cur string
			if err := chromedp.Do(ctx, Into(&cur, chromedp.Location())); err == nil && httpOrigin(cur) == httpOrigin(urlB) {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
	})
	t.Run("next", func(t *testing.T) {
		ctx := Context(t, Reusable())
		secondBC, _ = slotIDs(ctx)
		var ls string
		MustDo(t, ctx, chromedp.Navigate(urlA), EvalInto(`String(localStorage.getItem("originA"))`, &ls))
		if ls != "null" {
			t.Fatalf("originA localStorage leaked across location.replace: %q", ls)
		}
	})
	if firstBC == secondBC {
		t.Fatalf("replaced-origin BrowserContext %s was recycled instead of disposed", firstBC)
	}
}

// TestReusableBlocksPagehideStorageLeak: a departing page's pagehide handler
// cannot re-populate sessionStorage during reset navigation to about:blank.
func TestReusableBlocksPagehideStorageLeak(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	var firstTarget, secondTarget target.ID
	t.Run("pagehide-writer", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, firstTarget = slotIDs(ctx)
		MustDo(t, ctx,
			chromedp.Navigate(url),
			chromedp.Evaluate[chromedp.Void](`window.addEventListener("pagehide", () => sessionStorage.setItem("pagehide_leak", "1"))`),
		)
	})
	t.Run("reader", func(t *testing.T) {
		ctx := Context(t, Reusable())
		_, secondTarget = slotIDs(ctx)
		var ss string
		MustDo(t, ctx, chromedp.Navigate(url), EvalInto(`String(sessionStorage.getItem("pagehide_leak"))`, &ss))
		if ss != "null" {
			t.Fatalf("pagehide sessionStorage write leaked into next test: %q", ss)
		}
	})
	if firstTarget != secondTarget {
		t.Fatalf("reader did not reuse writer's slot (%s vs %s)", firstTarget, secondTarget)
	}
}

// TestReusableDiscardsSlotWithOpenChildTab: if a test leaves an extra tab
// open inside its BrowserContext, cleanup disposes the BrowserContext
// instead of returning it to the pool.
func TestReusableDiscardsSlotWithOpenChildTab(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	var firstBC, secondBC cdp.BrowserContextID
	t.Run("leaks-child", func(t *testing.T) {
		ctx := Context(t, Reusable())
		firstBC, _ = slotIDs(ctx)
		child, _ := chromedp.NewContext(context.WithoutCancel(ctx))
		MustDo(t, child, chromedp.Navigate(url))
	})
	t.Run("next", func(t *testing.T) {
		ctx := Context(t, Reusable())
		secondBC, _ = slotIDs(ctx)
	})
	if firstBC == secondBC {
		t.Fatalf("BrowserContext %s with open child tab was recycled instead of disposed", firstBC)
	}
}

// TestReusableDiscardsFocusedWindow: BringToFront (or a real pointer click)
// gives the headless window OS-level focus that survives navigation and
// SetFocusEmulationEnabled(false). Cleanup must dispose the focused slot so
// the next test gets an unfocused window matching the Focus: false baseline.
func TestReusableDiscardsFocusedWindow(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	var firstBC, secondBC cdp.BrowserContextID
	t.Run("focuses-window", func(t *testing.T) {
		ctx := Context(t, Reusable())
		firstBC, _ = slotIDs(ctx)
		var focused bool
		MustDo(t, ctx,
			chromedp.Navigate(url),
			Send(page.BringToFront, cdp.Empty{}),
			EvalInto(`document.hasFocus()`, &focused),
		)
		if !focused {
			t.Fatal("BringToFront did not focus the window")
		}
	})
	t.Run("next", func(t *testing.T) {
		ctx := Context(t, Reusable())
		secondBC, _ = slotIDs(ctx)
		var focused bool
		MustDo(t, ctx, chromedp.Navigate(url), EvalInto(`document.hasFocus()`, &focused))
		if focused {
			t.Fatal("next test inherited a focused window")
		}
	})
	if firstBC == secondBC {
		t.Fatalf("focused BrowserContext %s was recycled instead of disposed", firstBC)
	}
}

// TestReusableFailedResetRetiresChrome: when a reusable slot's reset fails
// (for example, its BrowserContext was disposed early), the shared Chrome
// is retired while other open windows on it keep working.
func TestReusableFailedResetRetiresChrome(t *testing.T) {
	if shellPath() == "" {
		t.Skip("no sh to run the reaper: every Context gets a private Chrome")
	}
	url := originServer(t)
	held := Context(t)
	heldPID := chromePID(t, held)
	t.Run("broken-reusable", func(t *testing.T) {
		ctx := Context(t, Reusable())
		c := chromedp.FromContext(ctx)
		if _, err := cdp.Call(ctx, c.Browser, target.DisposeBrowserContext, target.DisposeBrowserContextParams{BrowserContextID: c.BrowserContextID}); err != nil {
			t.Fatal(err)
		}
	})
	var title string
	MustDo(t, held, chromedp.Navigate(url), Into(&title, chromedp.Title()))
	if title != "origin" {
		t.Fatalf("held window loaded %q, want origin", title)
	}
	if pid := chromePID(t, Context(t, Reusable())); pid == heldPID {
		t.Fatalf("retired Chrome (pid %d) was handed out again after reusable reset failure", heldPID)
	}
}

// TestParseParallelLimit pins parseParallelLimit's default cap and env overrides.
func TestParseParallelLimit(t *testing.T) {
	cases := []struct {
		raw   string
		procs int
		want  int
	}{
		{"", 1, 1},
		{"", 2, 2},
		{"", 16, defaultMaxParallel},
		{"6", 2, 6},
		{"0", 8, defaultMaxParallel},
		{"-2", 8, defaultMaxParallel},
		{"bad", 3, 3},
	}
	for _, tc := range cases {
		if got := parseParallelLimit(tc.raw, tc.procs); got != tc.want {
			t.Errorf("parseParallelLimit(%q, %d) = %d, want %d", tc.raw, tc.procs, got, tc.want)
		}
	}
}

// TestParallelAfterTestingParallel proves Parallel tolerates a top-level test
// that already called t.Parallel() and still acquires the concurrency gate
// without panicking.
func TestParallelAfterTestingParallel(t *testing.T) {
	t.Parallel()
	Parallel(t)
	Parallel(t)
}

// TestAcquireGateBoundsConcurrency proves acquireGate caps concurrent
// goroutines to the gate's capacity and releases on cleanup.
func TestAcquireGateBoundsConcurrency(t *testing.T) {
	const capLimit = 2
	gate := make(chan struct{}, capLimit)
	var active, peak atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runUnderGate(t, gate, &active, &peak)
		}()
	}
	wg.Wait()
	if got := peak.Load(); got > capLimit || got < 1 {
		t.Fatalf("peak concurrency = %d, want in [1, %d]", got, capLimit)
	}
}

func runUnderGate(tb testing.TB, gate chan struct{}, active, peak *atomic.Int32) {
	var cleanups []func()
	fake := &cleanupTB{TB: tb, onCleanup: func(fn func()) { cleanups = append(cleanups, fn) }}
	acquireGate(fake, gate)
	recordPeak(peak, active.Add(1))
	time.Sleep(15 * time.Millisecond)
	active.Add(-1)
	for i := len(cleanups) - 1; i >= 0; i-- {
		cleanups[i]()
	}
}

func recordPeak(peak *atomic.Int32, cur int32) {
	for {
		prev := peak.Load()
		if cur <= prev || peak.CompareAndSwap(prev, cur) {
			return
		}
	}
}

type cleanupTB struct {
	testing.TB
	onCleanup func(func())
}

func (c *cleanupTB) Cleanup(fn func()) { c.onCleanup(fn) }
