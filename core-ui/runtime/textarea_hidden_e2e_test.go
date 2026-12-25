package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// The scrollHeight fallback: the engine is told it cannot size a field
// to its content, so the module measures.
func TestHiddenTextareaGrowsOnReveal(t *testing.T) {
	t.Parallel()
	for _, container := range []string{"section", "details"} {
		t.Run(container, func(t *testing.T) {
			attributes := ` hidden`
			if container == "details" {
				attributes = ""
			}
			markup := `<` + container + ` id="container"` + attributes + `><summary>Show</summary><textarea id="draft" data-cui-autogrow>` + strings.Repeat("prefilled text\n", 12) + `</textarea></` + container + `>`
			server := widgetHelpersServer(t, markup)
			ctx := chromedptest.Context(t)
			chromedptest.MustDo(t, ctx,
				chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
					_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `
const nativeSupports = CSS.supports.bind(CSS);
CSS.supports = function (a, b) { return String(a).includes('field-sizing') ? false : nativeSupports(...arguments); };
window.__observedTextareas = new Set();
const NativeResizeObserver = window.ResizeObserver;
window.ResizeObserver = class extends NativeResizeObserver {
  observe(target) { if (target.matches('textarea')) window.__observedTextareas.add(target); super.observe(target); }
  unobserve(target) { window.__observedTextareas.delete(target); super.unobserve(target); }
};`})
					return err
				}),
				chromedp.Navigate(server),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.textarea`),
				chromedp.Sleep(100*time.Millisecond),
			)
			var height string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('draft').style.height`, &height))
			if height == "0px" {
				t.Error("hidden autogrow textarea was collapsed to zero height")
			}
			chromedptest.MustDof(t, ctx, "revealed textarea clipped its prefilled value",
				chromedp.Evaluate[chromedp.Void](`(() => { const container = document.getElementById('container'); container.hidden = false; container.open = true; })()`),
				chromedp.Poll[chromedp.Void](`(() => { const textarea = document.getElementById('draft'); return textarea.clientHeight >= textarea.scrollHeight && textarea.clientHeight > 100; })()`, chromedp.WithPollingTimeout(time.Second)),
			)
			if directory := os.Getenv("GOFASTR_GROUP14_VISUAL_DIR"); directory != "" {
				var screenshot []byte
				chromedptest.MustDo(t, ctx, chromedptest.Into(&screenshot, chromedp.FullScreenshot(90)))
				if err := os.WriteFile(filepath.Join(directory, "textarea-"+container+".png"), screenshot, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			chromedptest.MustDof(t, ctx, "textarea resize or observer lifecycle failed",
				chromedp.Evaluate[chromedp.Void](`(() => { const textarea = document.getElementById('draft'); window.__previousHeight = textarea.clientHeight; textarea.cols = 8; })()`),
				chromedp.Poll[chromedp.Void](`(() => { const textarea = document.getElementById('draft'); return textarea.clientHeight > window.__previousHeight && textarea.clientHeight >= textarea.scrollHeight; })()`, chromedp.WithPollingTimeout(time.Second)),
				chromedp.Evaluate[chromedp.Void](`window.__detachedTextarea = document.getElementById('draft'); window.__detachedTextarea.remove()`),
				chromedp.Poll[chromedp.Void](`window.__observedTextareas.size === 0`, chromedp.WithPollingTimeout(time.Second)),
				chromedp.Evaluate[chromedp.Void](`document.getElementById('container').appendChild(window.__detachedTextarea)`),
				chromedp.Poll[chromedp.Void](`window.__observedTextareas.size === 1`, chromedp.WithPollingTimeout(time.Second)),
			)
		})
	}
}

// Where the engine sizes a field to its content, the module hands the
// textarea to field-sizing: content and measures nothing (no inline
// height, no observer), and a textarea revealed from a hidden panel
// still fits its prefilled value (#704).
func TestAutogrowUsesFieldSizing(t *testing.T) {
	t.Parallel()
	markup := `<section id="container" hidden><textarea id="draft" data-cui-autogrow>` + strings.Repeat("prefilled text\n", 12) + `</textarea></section>` +
		`<textarea id="empty" rows="5" data-cui-autogrow style="padding:8px;border:1px solid;box-sizing:border-box"></textarea>` +
		`<div style="width:90px"><textarea id="narrow" data-cui-autogrow style="width:100%;box-sizing:border-box"></textarea></div>` +
		`<textarea id="plain" rows="5" style="padding:8px;border:1px solid;box-sizing:border-box"></textarea>`
	server := widgetHelpersServer(t, markup)
	ctx := chromedptest.Context(t)
	var supported bool
	if err := chromedp.Do(ctx,
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `
window.__observedTextareas = 0;
const NativeResizeObserver = window.ResizeObserver;
window.ResizeObserver = class extends NativeResizeObserver {
  observe(target) { if (target.matches('textarea')) window.__observedTextareas++; super.observe(target); }
};`})
			return err
		}),
		chromedp.Navigate(server),
		chromedptest.EvalInto(`CSS.supports('field-sizing', 'content')`, &supported),
	); err != nil {
		t.Fatal(err)
	}
	if !supported {
		t.Skip("this browser has no field-sizing: the fallback test covers it")
	}
	var got struct {
		Sizing   string `json:"sizing"`
		Height   string `json:"height"`
		Observed int    `json:"observed"`
		Fits     bool   `json:"fits"`
		Grew     bool   `json:"grew"`
		Empty    [2]int `json:"empty"`
		Plain    [2]int `json:"plain"`
		Narrow   [2]int `json:"narrow"`
	}
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.textarea`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('container').hidden = false`),
		chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`(() => {
			const ta = document.getElementById('draft');
			const before = ta.clientHeight;
			const fits = ta.clientHeight >= ta.scrollHeight && ta.clientHeight > 100;
			ta.value += 'one more line\nand another\n';
			const box = (id) => { const r = document.getElementById(id).getBoundingClientRect(); return [Math.round(r.width), Math.round(r.height)]; };
			return { sizing: ta.style.fieldSizing, height: ta.style.height, observed: window.__observedTextareas, fits, grew: ta.clientHeight > before, empty: box('empty'), plain: box('plain'), narrow: box('narrow') };
		})()`, &got),
	); err != nil {
		t.Fatal(err)
	}
	if got.Sizing != "content" || got.Height != "" || got.Observed != 0 {
		t.Errorf("the module measured instead of handing the textarea to field-sizing: %+v", got)
	}
	// Height exact; width within the scrollbar gutter Chrome adds to a
	// cols-sized box, which a ch floor does not carry.
	if got.Empty[1] != got.Plain[1] || got.Empty[0] < got.Plain[0]*4/5 {
		t.Errorf("an empty autogrow textarea is %v, want about the %v its rows and cols render: field-sizing ignores both, so they must stay the floor", got.Empty, got.Plain)
	}
	if got.Narrow[0] != 90 {
		t.Errorf("in a 90px container the textarea is %dpx wide: its cols floor must give way", got.Narrow[0])
	}
	if !got.Fits || !got.Grew {
		t.Errorf("the revealed textarea does not fit or follow its value: %+v", got)
	}
}
