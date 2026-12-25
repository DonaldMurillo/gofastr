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
// Concurrent tests still hold distinct isolated BrowserContexts and windows;
// on cleanup, storage, cookies, cache, emulation overrides, navigation
// history and listeners are reset before returning the slot to the pool.
// Do not pass Reusable on tests that install irreversible target hooks such
// as page.AddScriptToEvaluateOnNewDocument, fetch.Enable,
// network.SetBlockedURLs or webauthn.Enable.
func Reusable() Option {
	return func(c *config) { c.reusable = true }
}

var (
	parallelTests    sync.Map
	parallelGateOnce sync.Once
	parallelGateCh   chan struct{}
)

// Parallel marks a top-level test parallel and caps concurrent browser tests
// in this binary (default min(4, GOMAXPROCS), overridable via
// GOFASTR_CHROMEDPTEST_CONCURRENCY). Calling Parallel more than once on the
// same test is a no-op; subtests, benchmarks, and hosts without a shared
// Chrome (Windows) are left serial.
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
	tt.Parallel()
	acquireGate(tt, parallelGate())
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

func openReusableWindow(t testing.TB, b *browser, cfg config) (context.Context, error) {
	slot := b.popSlot()
	var err error
	if slot == nil {
		slot, err = b.createSlot(cfg)
		if err != nil {
			return nil, err
		}
	} else if err = fitViewport(slot.tab, cfg); err != nil {
		_ = b.disposeSlot(slot)
		return nil, err
	}
	slot.uses++
	// Register slot release BEFORE child context cancel so Go's LIFO
	// t.Cleanup detaches all per-test chromedp.Listen callbacks first.
	t.Cleanup(func() { b.releaseReusableSlot(t, slot) })
	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	if cfg.noDeadline {
		ctx, cancel = context.WithCancel(slot.tab)
	} else {
		ctx, cancel = context.WithTimeout(slot.tab, cfg.timeout)
	}
	t.Cleanup(cancel)
	return ctx, nil
}

func (b *browser) releaseReusableSlot(t testing.TB, slot *windowSlot) {
	defer b.release()
	if !t.Failed() && b.alive() && !b.isRetired() && slot.uses < maxSlotUses {
		recycle, err := b.resetSlot(slot)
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

func (b *browser) resetSlot(slot *windowSlot) (bool, error) {
	opCtx, opCancel := b.command(context.Background(), disposeTimeout)
	defer opCancel()
	extra, err := hasExtraTargets(opCtx, b.session(), slot.bcID, slot.targetID)
	if err != nil || extra {
		return false, err
	}
	rctx, rcancel := context.WithTimeout(slot.tab, disposeTimeout)
	defer rcancel()
	origins, currentOrigin, err := visitedOrigins(rctx)
	if err != nil {
		return false, err
	}
	if len(origins) > 1 || (len(origins) == 1 && currentOrigin != origins[0]) {
		return false, nil
	}
	if err := clearSlotState(rctx, origins); err != nil {
		return false, err
	}
	// Real pointer clicks or BringToFront give the headless window OS-level
	// focus that survives SetFocusEmulationEnabled(false) and navigation.
	// Fresh windows start unfocused (Focus: false), so discard focused slots.
	var focused bool
	if err := chromedp.Do(rctx, EvalInto(`document.hasFocus()`, &focused)); err != nil {
		return false, err
	}
	return !focused, nil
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

func visitedOrigins(ctx context.Context) (origins []string, currentOrigin string, err error) {
	hist, err := chromedp.Call(ctx, page.GetNavigationHistory, cdp.Empty{})
	if err != nil {
		return nil, "", err
	}
	seen := make(map[string]struct{}, 2)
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
		// Re-enable JS first so sessionStorage.clear can execute even if the
		// previous test toggled SetScriptExecutionDisabled(true).
		Send(emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: false}),
	}
	if len(origins) == 1 {
		actions = append(actions,
			chromedp.Evaluate[chromedp.Void](`try { sessionStorage.clear(); } catch (_) {}`),
			Send(storage.ClearDataForOrigin, storage.ClearDataForOriginParams{
				Origin:       origins[0],
				StorageTypes: "all",
			}),
		)
	}
	actions = append(actions,
		Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{}),
		Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: false}),
		Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: false}),
		Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{}),
		Send(emulation.ClearDeviceMetricsOverride, cdp.Empty{}),
		Send(network.ClearBrowserCookies, cdp.Empty{}),
		Send(network.ClearBrowserCache, cdp.Empty{}),
		chromedp.Navigate("about:blank"),
		Send(page.ResetNavigationHistory, cdp.Empty{}),
	)
	return chromedp.Do(ctx, actions...)
}
