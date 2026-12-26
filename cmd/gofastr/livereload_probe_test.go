package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func waitLiveReady(ctx context.Context, count int64, timeout time.Duration) error {
	return chromedp.Do(ctx, chromedp.Poll[chromedp.Void](fmt.Sprintf(`window.__readyCount >= %d`, count),
		chromedp.WithPollingTimeout(timeout)))
}

func pollLiveReload(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var reloaded bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.__sameBuildDocument !== true`, &reloaded)); err != nil {
			return err
		}
		if reloaded {
			return fmt.Errorf("location.reload() was called on same-build-ID reconnect")
		}
		if !time.Now().Before(deadline) {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLivereloadProbesFailClosed(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(writer, `<!doctype html><script>window.__readyCount = 0;</script>`)
	}))
	t.Cleanup(server.Close)
	ctx := chromedptest.Context(t)
	if err := chromedp.Do(ctx,
		chromedp.Navigate(server.URL),
		chromedp.Evaluate[chromedp.Void](`window.__sameBuildDocument = true`),
	); err != nil {
		t.Fatal(err)
	}
	if err := waitLiveReady(ctx, 2, 100*time.Millisecond); err == nil {
		t.Error("missing reconnect-ready event was accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := pollLiveReload(cancelled, 100*time.Millisecond); err == nil {
		t.Error("failed reload-state reads were accepted")
	}
	if err := pollLiveReload(ctx, 0); err != nil {
		t.Fatalf("successful no-reload read failed: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.__readyCount = 3; delete window.__sameBuildDocument`)); err != nil {
		t.Fatal(err)
	}
	if err := waitLiveReady(ctx, 3, time.Second); err != nil {
		t.Fatalf("observed ready count was refused: %v", err)
	}
	if err := pollLiveReload(ctx, 0); err == nil {
		t.Error("observed reload was accepted")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__sameBuildDocument = true`),
		chromedp.Reload(),
	); err != nil {
		t.Fatal(err)
	}
	if err := pollLiveReload(ctx, 0); err == nil {
		t.Error("replacement document was accepted as the original page")
	}
}
