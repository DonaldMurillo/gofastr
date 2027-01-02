package chromedptest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// NewBrowserContext opens an isolated incognito BrowserContext on browser and
// returns its ID along with a bounded dispose function.
func NewBrowserContext(browser context.Context, budget, cleanupBudget time.Duration) (cdp.BrowserContextID, func(), error) {
	session := chromedp.FromContext(browser).Browser
	ctx, cancel := context.WithTimeout(browser, budget)
	bc, err := cdp.Call(ctx, session, target.CreateBrowserContext, target.CreateBrowserContextParams{})
	cancel()
	if err != nil {
		return "", nil, fmt.Errorf("create browser context: %w", err)
	}
	return bc.BrowserContextID, func() {
		dCtx, dCancel := context.WithTimeout(browser, cleanupBudget)
		defer dCancel()
		_, _ = cdp.Call(dCtx, session, target.DisposeBrowserContext, target.DisposeBrowserContextParams{BrowserContextID: bc.BrowserContextID})
	}, nil
}

// OpenWorkerWindow opens a reusable target window inside bcID, attaches on the
// long-lived tab context so per-page child timeouts do not cancel Target.run,
// and optionally registers preloadJS to evaluate on every new document.
func OpenWorkerWindow(browser context.Context, bcID cdp.BrowserContextID, w, h int64, budget, cleanupBudget time.Duration, preloadJS string) (context.Context, func(), error) {
	createCtx, createCancel := context.WithTimeout(browser, budget)
	defer createCancel()
	_, tabCtx, cleanup, err := openWindowTarget(browser, createCtx, bcID, w, h, browser.Done(), budget, cleanupBudget)
	if err != nil {
		return nil, nil, err
	}
	if preloadJS != "" {
		if err := preloadNewDoc(tabCtx, budget, preloadJS); err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("preload script: %w", err)
		}
	}
	return tabCtx, cleanup, nil
}

func openWindowTarget(browserCtx, callCtx context.Context, bcID cdp.BrowserContextID, w, h int64, lost <-chan struct{}, attachBudget, closeBudget time.Duration) (target.ID, context.Context, func(), error) {
	session := chromedp.FromContext(browserCtx).Browser
	created, err := cdp.Call(callCtx, session, target.CreateTarget, target.CreateTargetParams{
		URL:              "about:blank",
		BrowserContextID: bcID,
		NewWindow:        new(true),
		Focus:            new(false),
		Width:            w,
		Height:           h,
	})
	if err != nil {
		return "", nil, nil, fmt.Errorf("create window: %w", err)
	}
	tab, tabCancel := chromedp.NewContext(browserCtx, chromedp.WithTargetID(created.TargetID))
	chromedp.FromContext(tab).BrowserContextID = bcID
	cleanup := func() {
		tabCancel()
		if closeBudget > 0 && chromedp.FromContext(tab).Target == nil {
			cCtx, cCancel := context.WithTimeout(browserCtx, closeBudget)
			defer cCancel()
			_, _ = cdp.Call(cCtx, session, target.CloseTarget, target.CloseTargetParams{TargetID: created.TargetID})
		}
	}
	if err := attachTarget(tab, lost, attachBudget); err != nil {
		cleanup()
		return "", nil, nil, fmt.Errorf("attach window: %w", err)
	}
	return created.TargetID, tab, cleanup, nil
}

func attachTarget(tab context.Context, lost <-chan struct{}, budget time.Duration) error {
	attached := make(chan error, 1)
	go func() { attached <- chromedp.Do(tab) }()
	select {
	case err := <-attached:
		return err
	case <-lost:
		return errors.New("chrome lost its DevTools connection")
	case <-time.After(budget):
		return fmt.Errorf("window did not attach within %v: %w", budget, context.DeadlineExceeded)
	}
}

func preloadNewDoc(tabCtx context.Context, budget time.Duration, js string) error {
	ctx, cancel := context.WithTimeout(tabCtx, budget)
	defer cancel()
	return chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: js})
		return err
	}))
}

// RunPool distributes indices 0..n-1 across workers goroutines running fn.
func RunPool(n, workers int, fn func(jobs <-chan int)) {
	if n <= 0 || workers <= 0 {
		return
	}
	jobs := make(chan int, n)
	for i := range n {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for range min(workers, n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn(jobs)
		}()
	}
	wg.Wait()
}
