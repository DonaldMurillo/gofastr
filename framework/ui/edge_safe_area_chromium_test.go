package ui_test

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

func TestFixedKitControlsRespectSafeArea(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	body := render.Join(
		ui.SkipLink(ui.SkipLinkConfig{ID: "skip"}),
		ui.Notification(ui.NotificationConfig{
			ID: "notice", Title: "Ready", Position: ui.NotificationTopRight,
			Body: "The status update is ready. Open the order to review its details and share them with your team.",
		}),
		ui.BackToTop(ui.BackToTopConfig{ID: "up", Offset: ui.BackToTopOffsetNone}),
	)
	th := theme.Default()
	head := "<style>" + th.CSSCustomProperties() + ui.ComponentCSS(body, th) + `
		* { box-sizing: border-box; }
		html { --fui-safe-inline-start: 32px; --fui-safe-inline-end: 24px;
			--fui-safe-block-start: 44px; --fui-safe-block-end: 34px; }
	</style>`
	srv := themeTestPageWithHead(t, head, string(body))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(390, 844),
		chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}))
	var got struct {
		Offsets    [3][2]float64
		NoticeLeft float64
		Focused    bool
	}
	if err := chromedp.Do(ctx, chromedp.Focus(chromedp.ID("skip")), chromedptest.EvalInto(`(() => {
		const offsets = [['#skip', 'top', 'left'], ['#notice', 'top', 'right'], ['#up', 'bottom', 'right']].map(([id, a, b]) => {
			const css = getComputedStyle(document.querySelector(id));
			return [parseFloat(css[a]), parseFloat(css[b])];
		});
		return {Offsets: offsets, NoticeLeft: document.querySelector('#notice').getBoundingClientRect().left,
			Focused: document.querySelector('#skip').matches(':focus')};
	})()`, &got)); err != nil {
		t.Fatal(err)
	}
	if !got.Focused {
		t.Fatal("the skip link did not receive focus")
	}
	if want := [3][2]float64{{48, 36}, {60, 40}, {34, 24}}; got.Offsets != want {
		t.Errorf("skip, notice, and back-to-top offsets = %v, want %v", got.Offsets, want)
	}
	if got.NoticeLeft < 48 {
		t.Errorf("wide notice covers the opposite safe-area inset: left = %.1f, want at least 48px", got.NoticeLeft)
	}
}
