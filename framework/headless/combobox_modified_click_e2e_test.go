package headless

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func TestComboboxMiddleClickOpensTab(t *testing.T) {
	t.Parallel()
	server := startBehaviorServer(t, string(Combobox(ComboboxProps{
		ID: "links", Name: "q", Label: "Search", Options: []ComboboxOption{
			{Label: "Birch", Href: "/birch?view=tree#leaves", Meta: "Tree"},
		},
	}, nil)))
	ctx := behaviorPage(t, server)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("combobox module did not load")
	}
	var point struct{ X, Y float64 }
	chromedptest.MustDo(t, ctx,
		chromedp.Click(chromedp.ID(`links`)),
		chromedp.Evaluate[chromedp.Void](`window.picks = 0; window.__gofastr.navigate = () => window.picks++;`),
		chromedptest.EvalInto(`(() => { const box = document.querySelector('#links-listbox [role="option"] span').getBoundingClientRect(); return {X: box.x + box.width / 2, Y: box.y + box.height / 2}; })()`, &point),
	)
	screenshotComboboxLinks(t, ctx)
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	opened := watchOpenedTarget(waitCtx, server.srv.URL+"/birch?view=tree#leaves")
	chromedptest.MustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return middleClickAt(ctx, point.X, point.Y)
	}))
	select {
	case targetID := <-opened:
		if targetID == "" {
			t.Fatal("middle-click did not open the option destination")
		}
		defer chromedp.Do(ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.CallBrowser(ctx, target.CloseTarget, target.CloseTargetParams{TargetID: targetID})
			return err
		}))
	case <-waitCtx.Done():
		t.Fatal("middle-click did not open the option destination")
	}
	var untouched bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.picks === 0 && document.getElementById('links').value === '' && document.activeElement.id === 'links' && document.querySelector('#links-listbox a[role="option"]').tabIndex === -1`, &untouched))
	if !untouched {
		t.Fatal("native navigation picked a value or moved combobox focus")
	}
	chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowDown), chromedptest.PressEnter(), chromedp.Poll[chromedp.Void](`window.picks === 1 && document.getElementById('links').value === 'Birch'`))
}

// screenshotComboboxLinks saves the page as combobox-links.png in
// $GOFASTR_SCREENSHOT_DIR when that is set.
func screenshotComboboxLinks(t *testing.T, ctx context.Context) {
	t.Helper()
	directory := os.Getenv("GOFASTR_SCREENSHOT_DIR")
	if directory == "" {
		return
	}
	var image []byte
	chromedptest.MustDo(t, ctx, chromedptest.Into(&image, chromedp.FullScreenshot(90)))
	if err := os.WriteFile(filepath.Join(directory, "combobox-links.png"), image, 0600); err != nil {
		t.Fatal(err)
	}
}

// watchOpenedTarget reports, until ctx ends, the first browser target
// created or changed to url.
func watchOpenedTarget(ctx context.Context, url string) <-chan target.ID {
	opened := make(chan target.ID, 1)
	chromedp.ListenBrowser(ctx, func(event any) {
		var info *target.Info
		switch event := event.(type) {
		case *target.EventTargetCreated:
			info = event.TargetInfo
		case *target.EventTargetInfoChanged:
			info = event.TargetInfo
		}
		if info != nil && info.URL == url {
			select {
			case opened <- info.TargetID:
			default:
			}
		}
	})
	return opened
}

// middleClickAt presses and releases the middle mouse button at x, y.
func middleClickAt(ctx context.Context, x, y float64) error {
	if err := chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMousePressed, X: x, Y: y, Button: input.MouseButtonMiddle, ClickCount: 1})); err != nil {
		return err
	}
	return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{Type: input.DispatchMouseEventTypeMouseReleased, X: x, Y: y, Button: input.MouseButtonMiddle, ClickCount: 1}))
}

func TestComboboxKeepsModifiedLinks(t *testing.T) {
	t.Parallel()
	server := startBehaviorServer(t, string(Combobox(ComboboxProps{
		ID: "links", Name: "q", Label: "Search", Options: []ComboboxOption{{Label: "Cedar", Href: "/cedar"}},
	}, nil)))
	ctx := behaviorPage(t, server)
	if !pollTrue(ctx, comboboxLoaded) {
		t.Fatal("combobox module did not load")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.picks = 0; window.__gofastr.navigate = () => window.picks++;`)); err != nil {
		t.Fatal(err)
	}
	for _, modifiers := range []string{`metaKey: true`, `ctrlKey: true`, `shiftKey: true`, `altKey: true`, `button: 1`, `button: 2`} {
		var preserved bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
			const event = new MouseEvent('click', {bubbles: true, cancelable: true, `+modifiers+`});
			let prevented;
			window.addEventListener('click', e => { prevented = e.defaultPrevented; e.preventDefault(); }, {once: true});
			document.querySelector('#links-listbox [role="option"] span').dispatchEvent(event);
			return !prevented && window.picks === 0 && document.getElementById('links').value === '';
		})()`, &preserved)); err != nil {
			t.Fatal(err)
		}
		if !preserved {
			t.Errorf("combobox consumed a modified link (%s)", modifiers)
		}
	}
	var picked bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const event = new MouseEvent('click', {bubbles: true, cancelable: true});
		document.querySelector('#links-listbox [role="option"]').dispatchEvent(event);
		return event.defaultPrevented && window.picks === 1 && document.getElementById('links').value === 'Cedar';
	})()`, &picked)); err != nil {
		t.Fatal(err)
	}
	if !picked {
		t.Error("ordinary primary click no longer picks the option")
	}
}
