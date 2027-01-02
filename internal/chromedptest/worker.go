package chromedptest

import (
	"context"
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
	session := chromedp.FromContext(browser).Browser
	createCtx, createCancel := context.WithTimeout(browser, budget)
	created, err := cdp.Call(createCtx, session, target.CreateTarget, target.CreateTargetParams{
		URL:              "about:blank",
		BrowserContextID: bcID,
		NewWindow:        new(true),
		Focus:            new(false),
		Width:            w,
		Height:           h,
	})
	createCancel()
	if err != nil {
		return nil, nil, fmt.Errorf("create window: %w", err)
	}
	tabCtx, tabCancel := chromedp.NewContext(browser, chromedp.WithTargetID(created.TargetID))
	chromedp.FromContext(tabCtx).BrowserContextID = bcID
	cleanup := func() {
		tabCancel()
		if chromedp.FromContext(tabCtx).Target == nil {
			cCtx, cCancel := context.WithTimeout(browser, cleanupBudget)
			defer cCancel()
			_, _ = cdp.Call(cCtx, session, target.CloseTarget, target.CloseTargetParams{TargetID: created.TargetID})
		}
	}
	if err := attachWithin(tabCtx, budget); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("attach window: %w", err)
	}
	if preloadJS != "" {
		if err := preloadNewDoc(tabCtx, budget, preloadJS); err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("preload script: %w", err)
		}
	}
	return tabCtx, cleanup, nil
}

func attachWithin(tab context.Context, budget time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- chromedp.Do(tab) }()
	select {
	case err := <-done:
		return err
	case <-time.After(budget):
		return context.DeadlineExceeded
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
