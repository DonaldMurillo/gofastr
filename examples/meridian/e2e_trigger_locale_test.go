package main

import (
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestAdminTriggersRequestLocale(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser e2e builds and boots Meridian")
	}
	base := e2eBootApp(t)
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	e2eLogin(t, ctx, base)
	for _, request := range []struct {
		path, label, keys string
	}{
		{"/admin", "Open command palette", "Keyboard shortcuts"},
		{"/es/admin", "Abrir la paleta de comandos", "Atajos de teclado"},
	} {
		var label, keys string
		if err := chromedp.Do(ctx,
			chromedp.Navigate(base+request.path),
			chromedp.WaitVisible(chromedp.CSS(`.fui-cmd-trigger`)),
			chromedptest.AttrInto(&label, chromedp.AttributeValue(chromedp.CSS(`.fui-cmd-trigger`), "aria-label")),
			chromedptest.AttrInto(&keys, chromedp.AttributeValue(chromedp.CSS(`[data-cui-open="admin-keys"]`), "aria-label")),
		); err != nil {
			t.Fatal(err)
		}
		if label != request.label {
			t.Errorf("%s trigger label = %q, want %q", request.path, label, request.label)
		}
		if keys != request.keys {
			t.Errorf("%s shortcut label = %q, want %q", request.path, keys, request.keys)
		}
	}
	captureMeridianSurface(t, browser, base, "marketing-es", "/es/")
	captureMeridianSurface(t, browser, base, "admin-es", "/es/admin")
}
