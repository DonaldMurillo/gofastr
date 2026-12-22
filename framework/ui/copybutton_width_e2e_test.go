package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestCopyButtonKeepsItsWidth(t *testing.T) {
	page := string(CopyButton(CopyButtonConfig{ID: "long", Target: "x", Label: "Copy the whole command", CopiedLabel: "Done", FailedLabel: "No"})) +
		string(CopyButton(CopyButtonConfig{ID: "short", Target: "x", Label: "Copy", CopiedLabel: "Copied to the clipboard"})) +
		string(CopyButton(CopyButtonConfig{ID: "icon", Target: "x", Label: "Copy link", CopiedLabel: "Done", FailedLabel: "No", Icon: "link", Ghost: true}))
	css := copyButtonStyle.Entry().CSSFor(theme.Default())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><meta charset=utf-8><style>%s</style></head><body>%s</body></html>`, css, page)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL), chromedp.WaitVisible(chromedp.ID("long"))); err != nil {
		t.Fatal(err)
	}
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
