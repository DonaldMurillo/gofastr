package themecmd

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestPreviewOpensGalleryWidgets(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	_, server := newBrowserThemeServer(t)
	for _, name := range []string{"site-demo-modal", "site-demo-drawer", "site-demo-bottomsheet", "ui-sidebar-drawer"} {
		t.Run(name, func(t *testing.T) { previewOpensGalleryWidget(t, server.URL, name) })
	}
}

// previewOpensGalleryWidget clicks the widget's gallery trigger and
// waits for it to open modal and settle, saving a screenshot when
// GOFASTR_VISUAL_DIR is set.
func previewOpensGalleryWidget(t *testing.T, base, name string) {
	ctx := chromedptest.Context(t, chromedptest.WindowSize(600, 800))
	selector := fmt.Sprintf(`button[data-cui-open="%s"]`, name)
	visible := fmt.Sprintf(`(() => {
				const widget = document.querySelector('[data-cui-widget="%s"]');
				return !!widget && !widget.hidden && getComputedStyle(widget).display !== 'none'
					&& widget.matches(':modal')
					&& widget.getAnimations({subtree: true}).every(animation => animation.playState !== 'running');
			})()`, name)
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/preview"),
		axetest.WaitReady(),
		chromedp.Click(chromedp.CSS(selector)),
		chromedp.Poll[chromedp.Void](visible, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("gallery trigger did not open %s: %v", name, err)
	}
	directory := os.Getenv("GOFASTR_VISUAL_DIR")
	if directory == "" {
		return
	}
	var screenshot []byte
	if err := chromedp.Do(ctx, chromedptest.Into(&screenshot, chromedp.CaptureScreenshot())); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, name+".png"), screenshot, 0o600); err != nil {
		t.Fatal(err)
	}
}
