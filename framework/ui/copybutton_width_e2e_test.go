package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func copyButtonPage(t *testing.T, page string) context.Context {
	t.Helper()
	css := copyButtonStyle.Entry().CSSFor(theme.Default())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><meta charset=utf-8><style>%s</style></head><body>%s</body></html>`, css, page)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL), chromedp.WaitVisible(chromedp.CSS(".fui-copy-btn"))); err != nil {
		t.Fatal(err)
	}
	return ctx
}

// TestCopyButtonCentresEachWord: the words stretch over the cell they
// share, and the button's own text-align centres their text in it.
func TestCopyButtonCentresEachWord(t *testing.T) {
	ctx := copyButtonPage(t, string(CopyButton(CopyButtonConfig{ID: "short", Target: "x", Label: "Copy", CopiedLabel: "Copied to the clipboard"}))+
		string(CopyButton(CopyButtonConfig{ID: "long", Target: "x", Label: "Copy the whole command", CopiedLabel: "Done", FailedLabel: "No"}))+
		string(CopyButton(CopyButtonConfig{ID: "tile", Target: "x", Label: "arrow-right", CopiedLabel: "Done", Icon: "link", Tile: true})))
	for _, id := range []string{"short", "long", "tile"} {
		for state, word := range map[string]string{"": "label", "done": "copied", "failed": "failed"} {
			var off float64
			if err := chromedp.Do(ctx, chromedptest.EvalInto(fmt.Sprintf(`(() => { const b = document.getElementById(%q);
				b.closest('[data-cui-comp]').setAttribute('data-hui-copy-state', %q);
				const text = document.createRange(); text.selectNodeContents(b.querySelector('.fui-copy-btn__%s'));
				const t = text.getBoundingClientRect(), box = b.getBoundingClientRect();
				return t.width ? Math.abs((t.left + t.right) - (box.left + box.right)) / 2 : 999; })()`, id, state, word), &off)); err != nil {
				t.Fatalf("%s %q: %v", id, state, err)
			}
			if off > 1 {
				t.Errorf("%s: the %s word's text is %vpx off the button's centre", id, word, off)
			}
		}
	}
}

func TestCopyButtonKeepsItsWidth(t *testing.T) {
	ctx := copyButtonPage(t, string(CopyButton(CopyButtonConfig{ID: "long", Target: "x", Label: "Copy the whole command", CopiedLabel: "Done", FailedLabel: "No"}))+
		string(CopyButton(CopyButtonConfig{ID: "short", Target: "x", Label: "Copy", CopiedLabel: "Copied to the clipboard"}))+
		string(CopyButton(CopyButtonConfig{ID: "icon", Target: "x", Label: "Copy link", CopiedLabel: "Done", FailedLabel: "No", Icon: "link", Ghost: true})))
	for _, id := range []string{"long", "short", "icon"} {
		width := func(state string) (w float64) {
			t.Helper()
			if err := chromedp.Do(ctx, chromedptest.EvalInto(fmt.Sprintf(`(() => { const b = document.getElementById(%q);
				b.closest('[data-cui-comp]').setAttribute('data-hui-copy-state', %q);
				return b.getBoundingClientRect().width; })()`, id, state), &w)); err != nil {
				t.Fatalf("%s %q: %v", id, state, err)
			}
			return w
		}
		idle, done, failed := width(""), width("done"), width("failed")
		if idle == 0 || done != idle {
			t.Errorf("%s: %vpx wide before a copy and %vpx after it", id, idle, done)
		}
		if failed < idle {
			t.Errorf("%s: narrows from %vpx to %vpx when the copy fails", id, idle, failed)
		}
	}
}
