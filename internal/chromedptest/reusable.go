package chromedptest

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

const (
	defaultMaxParallel = 4
	maxSlotUses        = 32
)

// Reusable opts a Context call into the shared Chrome's warm window pool.
// Do not use with irreversible target hooks (see primitives/chromedptest).
func Reusable() Option {
	return func(c *config) { c.reusable = true }
}

var (
	parallelTests    sync.Map
	parallelGateOnce sync.Once
	parallelGateCh   chan struct{}
)

// Parallel marks a top-level test parallel on shared-Chrome hosts and bounds
// concurrent browser tests through the process-wide gate.
func Parallel(t testing.TB) {
	t.Helper()
	tt, ok := t.(*testing.T)
	if !ok || shellPath() == "" || strings.Contains(tt.Name(), "/") {
		return
	}
	if _, already := parallelTests.LoadOrStore(tt, struct{}{}); already {
		return
	}
	tt.Cleanup(func() { parallelTests.Delete(tt) })
	markParallel(tt)
	acquireGate(tt, parallelGate())
}

func markParallel(tt *testing.T) {
	tt.Helper()
	defer func() {
		if r := recover(); r != nil && r != "testing: t.Parallel called multiple times" {
			panic(r)
		}
	}()
	tt.Parallel()
}

func parallelGate() chan struct{} {
	parallelGateOnce.Do(func() {
		limit := parseParallelLimit(os.Getenv("GOFASTR_CHROMEDPTEST_CONCURRENCY"), runtime.GOMAXPROCS(0))
		parallelGateCh = make(chan struct{}, limit)
	})
	return parallelGateCh
}

func parseParallelLimit(raw string, procs int) int {
	if raw != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
			return n
		}
	}
	if procs < 1 {
		return 1
	}
	if procs > defaultMaxParallel {
		return defaultMaxParallel
	}
	return procs
}

func acquireGate(tb testing.TB, gate chan struct{}) {
	gate <- struct{}{}
	tb.Cleanup(func() { <-gate })
}

type windowSlot struct {
	bcID      cdp.BrowserContextID
	targetID  target.ID
	tab       context.Context
	tabCancel context.CancelFunc
	uses      int
}

func maxIdleSlots() int {
	n := runtime.GOMAXPROCS(0)
	if n < defaultMaxParallel {
		return defaultMaxParallel
	}
	if n > 8 {
		return 8
	}
	return n
}

func (b *browser) createSlot(cfg config) (*windowSlot, error) {
	opCtx, opCancel := b.command(context.Background(), cfg.startTimeout)
	defer opCancel()
	bc, err := cdp.Call(opCtx, b.session(), target.CreateBrowserContext, target.CreateBrowserContextParams{})
	if err != nil {
		return nil, fmt.Errorf("create browser context: %w", err)
	}
	disposeBC := func() {
		ctx, cancel := b.command(context.Background(), disposeTimeout)
		defer cancel()
		_, _ = cdp.Call(ctx, b.session(), target.DisposeBrowserContext, target.DisposeBrowserContextParams{BrowserContextID: bc.BrowserContextID})
	}
	created, err := cdp.Call(opCtx, b.session(), target.CreateTarget, target.CreateTargetParams{
		URL:              "about:blank",
		BrowserContextID: bc.BrowserContextID,
		NewWindow:        new(true),
		Focus:            new(false),
		Width:            int64(cfg.windowW),
		Height:           int64(cfg.windowH),
	})
	if err != nil {
		disposeBC()
		return nil, fmt.Errorf("create window: %w", err)
	}
	tab, tabCancel := chromedp.NewContext(b.ctx, chromedp.WithTargetID(created.TargetID))
	chromedp.FromContext(tab).BrowserContextID = bc.BrowserContextID
	if err := b.attachTab(tab, cfg.startTimeout); err != nil {
		tabCancel()
		disposeBC()
		return nil, fmt.Errorf("attach window: %w", err)
	}
	if err := fitViewport(tab, cfg); err != nil {
		tabCancel()
		disposeBC()
		return nil, fmt.Errorf("attach window: %w", err)
	}
	return &windowSlot{bcID: bc.BrowserContextID, targetID: created.TargetID, tab: tab, tabCancel: tabCancel}, nil
}

func (b *browser) attachTab(tab context.Context, budget time.Duration) error {
	attached := make(chan error, 1)
	go func() { attached <- chromedp.Do(tab) }()
	select {
	case err := <-attached:
		return err
	case <-b.lost():
		return errors.New("chrome lost its DevTools connection")
	case <-time.After(budget):
		return fmt.Errorf("window did not attach within %v", budget)
	}
}

func (b *browser) disposeSlot(slot *windowSlot) error {
	slot.tabCancel()
	ctx, cancel := b.command(context.Background(), disposeTimeout)
	defer cancel()
	_, err := cdp.Call(ctx, b.session(), target.DisposeBrowserContext, target.DisposeBrowserContextParams{BrowserContextID: slot.bcID})
	return err
}

func (b *browser) popSlot() *windowSlot {
	b.slotMu.Lock()
	defer b.slotMu.Unlock()
	n := len(b.slots)
	if n == 0 {
		return nil
	}
	slot := b.slots[n-1]
	b.slots = b.slots[:n-1]
	return slot
}

func (b *browser) pushSlot(slot *windowSlot) bool {
	if b.isRetired() || !b.alive() {
		return false
	}
	b.slotMu.Lock()
	defer b.slotMu.Unlock()
	if len(b.slots) >= maxIdleSlots() {
		return false
	}
	b.slots = append(b.slots, slot)
	return true
}

func (b *browser) drainSlots() {
	b.slotMu.Lock()
	idle := b.slots
	b.slots = nil
	b.slotMu.Unlock()
	for _, slot := range idle {
		slot.tabCancel()
	}
}

type originTracker struct {
	mu      sync.Mutex
	origins map[string]struct{}
}

func (o *originTracker) add(raw string) {
	origin := httpOrigin(raw)
	if origin == "" {
		return
	}
	o.mu.Lock()
	if o.origins == nil {
		o.origins = make(map[string]struct{}, 2)
	}
	o.origins[origin] = struct{}{}
	o.mu.Unlock()
}

func (o *originTracker) snapshot() []string {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]string, 0, len(o.origins))
	for origin := range o.origins {
		out = append(out, origin)
	}
	return out
}

func openReusableWindow(t testing.TB, b *browser, cfg config) (context.Context, func(), error) {
	slot := b.popSlot()
	var err error
	if slot == nil {
		slot, err = b.createSlot(cfg)
		if err != nil {
			return nil, nil, err
		}
	} else if err = fitViewport(slot.tab, cfg); err != nil {
		_ = b.disposeSlot(slot)
		return nil, nil, err
	}
	slot.uses++
	tracked := &originTracker{}
	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	if cfg.noDeadline {
		ctx, cancel = context.WithCancel(slot.tab)
	} else {
		ctx, cancel = context.WithTimeout(slot.tab, cfg.timeout)
	}
	var once sync.Once
	closeFn := func() {
		once.Do(func() {
			cancel()
			b.releaseReusableSlot(t, slot, tracked)
		})
	}
	t.Cleanup(closeFn)
	_ = chromedp.Listen(ctx, func(ev any) {
		if nav, ok := ev.(*page.EventFrameNavigated); ok && nav.Frame != nil {
			tracked.add(nav.Frame.URL)
		}
	})
	return ctx, closeFn, nil
}

func (b *browser) releaseReusableSlot(t testing.TB, slot *windowSlot, tracked *originTracker) {
	defer b.release()
	if !t.Failed() && b.alive() && !b.isRetired() && slot.uses < maxSlotUses {
		recycle, err := b.resetSlot(slot, tracked)
		if err == nil && recycle && b.pushSlot(slot) {
			return
		}
		if err != nil {
			if b.alive() {
				t.Logf("chromedptest: reset reusable window: %v; replacing the shared Chrome", err)
			}
			b.retire()
			_ = b.disposeSlot(slot)
			return
		}
	}
	if err := b.disposeSlot(slot); err != nil {
		if b.alive() {
			t.Logf("chromedptest: dispose browser context: %v; replacing the shared Chrome", err)
		}
		b.retire()
	}
}

func (b *browser) resetSlot(slot *windowSlot, tracked *originTracker) (bool, error) {
	opCtx, opCancel := b.command(context.Background(), disposeTimeout)
	defer opCancel()
	extra, err := hasExtraTargets(opCtx, b.session(), slot.bcID, slot.targetID)
	if err != nil || extra {
		return false, err
	}
	rctx, rcancel := context.WithTimeout(slot.tab, disposeTimeout)
	defer rcancel()
	origins, currentOrigin, err := visitedOrigins(rctx, tracked)
	if err != nil {
		return false, err
	}
	if len(origins) > 1 || (len(origins) == 1 && currentOrigin != origins[0]) {
		return false, nil
	}
	// Discard slots that gained OS-level focus before running full state reset:
	// real focus survives navigation, so clearing storage/cookies/cache would be
	// thrown away on disposal. Clear emulated focus first so emulation alone
	// does not trigger a false discard.
	var focused bool
	if err := chromedp.Do(rctx,
		Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: false}),
		EvalInto(`document.hasFocus()`, &focused),
	); err != nil {
		return false, err
	}
	if focused {
		return false, nil
	}
	if err := clearSlotState(rctx, origins); err != nil {
		return false, err
	}
	return true, nil
}

func hasExtraTargets(ctx context.Context, session *chromedp.Browser, bcID cdp.BrowserContextID, mainID target.ID) (bool, error) {
	res, err := cdp.Call(ctx, session, target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		return false, err
	}
	for _, info := range res.TargetInfos {
		if info.BrowserContextID != bcID || info.TargetID == mainID || isInternalTargetURL(info.URL) {
			continue
		}
		switch info.Type {
		case "page", "service_worker", "shared_worker":
			return true, nil
		}
	}
	return false, nil
}

func isInternalTargetURL(raw string) bool {
	return strings.HasPrefix(raw, "chrome://") ||
		strings.HasPrefix(raw, "chrome-extension://") ||
		strings.HasPrefix(raw, "chrome-untrusted://")
}

func visitedOrigins(ctx context.Context, tracked *originTracker) (origins []string, currentOrigin string, err error) {
	hist, err := chromedp.Call(ctx, page.GetNavigationHistory, cdp.Empty{})
	if err != nil {
		return nil, "", err
	}
	seen := make(map[string]struct{}, 2)
	for _, origin := range tracked.snapshot() {
		seen[origin] = struct{}{}
		origins = append(origins, origin)
	}
	for i, entry := range hist.Entries {
		origin := httpOrigin(entry.URL)
		if int64(i) == hist.CurrentIndex {
			currentOrigin = origin
		}
		if origin == "" {
			continue
		}
		if _, ok := seen[origin]; !ok {
			seen[origin] = struct{}{}
			origins = append(origins, origin)
		}
	}
	return origins, currentOrigin, nil
}

func httpOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func clearSlotState(ctx context.Context, origins []string) error {
	actions := []chromedp.Action[chromedp.Void]{
		// Re-enable JS first so sessionStorage cleanup can run.
		Send(emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: false}),
	}
	if len(origins) == 1 {
		actions = append(actions,
			chromedp.Evaluate[chromedp.Void](`try {
				sessionStorage.clear();
				const noop = () => {};
				Storage.prototype.setItem = noop;
				Storage.prototype.removeItem = noop;
				Object.defineProperty(window, "sessionStorage", { value: { setItem: noop, removeItem: noop, clear: noop, getItem: () => null }, configurable: true });
			} catch (_) {} void 0;`),
		)
	}
	actions = append(actions,
		Send(emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: true}),
		chromedp.Navigate("about:blank"),
		Send(emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: false}),
		Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{}),
		Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: false}),
		Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{}),
		Send(emulation.ClearDeviceMetricsOverride, cdp.Empty{}),
	)
	if len(origins) == 1 {
		actions = append(actions,
			Send(storage.ClearDataForOrigin, storage.ClearDataForOriginParams{
				Origin:       origins[0],
				StorageTypes: "all",
			}),
		)
	}
	actions = append(actions,
		Send(network.ClearBrowserCookies, cdp.Empty{}),
		Send(network.ClearBrowserCache, cdp.Empty{}),
		Send(page.ResetNavigationHistory, cdp.Empty{}),
	)
	return chromedp.Do(ctx, actions...)
}
