package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/testkit/nojstest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

type nojsPageResult struct {
	problems []nojstest.Problem
	err      error
}

// TestNoJS_AllPagesWork loads every page the axe gate scans with script
// execution off: the server's HTML alone must carry the content, the
// links and the forms.
func TestNoJS_AllPagesWork(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("no-JS e2e: -short")
	}
	base := startE2EServer(t)
	pages := axePages(t)
	if len(pages) == 0 {
		t.Fatal("no pages discovered — no-JS gate is misconfigured")
	}
	workers := axeWorkers(t)
	if workers > len(pages) {
		workers = len(pages)
	}
	browser := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(10*time.Minute))
	tabs := make([]context.Context, workers)
	for i := range workers {
		tab, cancel := nojstest.NewTab(t, browser)
		t.Cleanup(cancel)
		tabs[i] = tab
	}
	results := checkNoJSPages(tabs, base, pages)
	for i, p := range pages {
		if results[i].err != nil {
			t.Errorf("no-JS %s: %v", p, results[i].err)
			continue
		}
		nojstest.Report(t, p, results[i].problems)
	}
	t.Logf("no-JS: checked %d pages with %d workers", len(pages), workers)
}

func checkNoJSPages(tabs []context.Context, base string, pages []string) []nojsPageResult {
	results := make([]nojsPageResult, len(pages))
	jobs := make(chan int, len(pages))
	for i := range pages {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for _, tab := range tabs {
		wg.Add(1)
		go func(tab context.Context) {
			defer wg.Done()
			for idx := range jobs {
				ps, err := nojstest.Check(tab, base+pages[idx])
				results[idx] = nojsPageResult{problems: ps, err: err}
			}
		}(tab)
	}
	wg.Wait()
	return results
}
