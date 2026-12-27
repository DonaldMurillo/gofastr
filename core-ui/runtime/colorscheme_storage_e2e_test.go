package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

func TestColorSchemeAndThemeFollowOtherTabs(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := ColorSchemeJS()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<!doctype html><html><head><script>"+js+"</script></head><body>Theme</body></html>")
	}))
	defer srv.Close()
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL), chromedp.Evaluate[chromedp.Void](`__gofastr_colorScheme.set('light')`)); err != nil {
		t.Fatal(err)
	}
	other, cancel := chromedp.NewContext(ctx)
	defer cancel()
	if err := chromedp.Do(other,
		chromedp.Navigate(srv.URL),
		chromedp.Evaluate[chromedp.Void](`__gofastr_colorScheme.set('dark'); __gofastr_theme.set('cui-theme-abc')`),
	); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](`document.documentElement.dataset.colorScheme === 'dark' && document.documentElement.classList.contains('cui-theme-abc')`),
	); err != nil {
		t.Fatalf("other tab's preference did not arrive: %v", err)
	}
	if err := chromedp.Do(other, chromedp.Evaluate[chromedp.Void](`localStorage.clear()`)); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](`!document.documentElement.classList.contains('cui-theme-abc') && __gofastr_colorScheme.get() === 'auto'`),
		chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "dark"}}}),
		chromedp.Poll[chromedp.Void](`document.documentElement.dataset.colorScheme === 'dark'`),
		chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "light"}}}),
		chromedp.Poll[chromedp.Void](`document.documentElement.dataset.colorScheme === 'light'`),
	); err != nil {
		t.Fatalf("returning to automatic mode lost OS updates: %v", err)
	}
}
