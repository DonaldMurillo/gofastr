package main

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestImageDemoLoadsRaster(t *testing.T) {
	t.Parallel()
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)
	if err := chromedp.Do(ctx, chromedp.Navigate(base+"/components/image"), pageReady(),
		chromedp.ScrollIntoView(`#guide-image-responsive img`),
		chromedp.Poll[chromedp.Void](`(()=>{const image=document.querySelector('#guide-image-responsive img');return image?.complete && image.naturalWidth>0 && image.naturalHeight>0 && image.naturalWidth===image.naturalHeight})()`, chromedp.WithPollingTimeout(3*time.Second)),
	); err != nil {
		t.Fatal(err)
	}
}
