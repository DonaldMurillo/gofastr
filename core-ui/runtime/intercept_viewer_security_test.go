package runtime

import (
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// An overlay answer names the viewer it was rendered for. One that a newer
// move overtook may be for the viewer before, so the page keeps its own.
func TestInterceptLateAnswerNamesNoViewer(t *testing.T) {
	chromedptest.Parallel(t)
	for name, late := range map[string]string{
		"a navigation": `window.__gofastr.navigate('/other')`,
		"another pane": `document.getElementById('pg-2').click()`,
		"none":         ``,
	} {
		t.Run(name, func(t *testing.T) {
			s := startInterceptStackServer(t)
			site := s.srv.Config.Handler
			s.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.RawQuery == "page=slow" {
					w.Header().Set("X-Gofastr-Tab", "alice")
				}
				site.ServeHTTP(w, r)
			})
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
			chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)),
				chromedp.Evaluate[chromedp.Void](`document.head.appendChild(Object.assign(document.createElement('meta'), {name: 'gofastr-sse', content: '/__gofastr/sse?session=s&tab=bob'}))`))
			stackStep(t, ctx, 0)
			if !interceptWait(ctx, `!!document.getElementById('pg-slow')`) {
				t.Fatalf("the drawer never opened: %+v", readStack(ctx))
			}
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('pg-slow').click()`))
			time.Sleep(200 * time.Millisecond)
			want := "/__gofastr/sse?session=s&tab=bob"
			if late == "" {
				want = "/__gofastr/sse?session=s&tab=alice"
			}
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](late))
			time.Sleep(1200 * time.Millisecond)
			var got string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]').content`, &got))
			if got != want {
				t.Errorf("SECURITY: stream address = %q, want %q", got, want)
			}
		})
	}
}
