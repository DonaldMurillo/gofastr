package uihost

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// TestRenderAlt_AnonSeesAltAtSameURL drives the canonical
// landing/dashboard at-same-URL pattern: "/" is the dashboard for
// authed users, marketing landing for anon. We never log in here, so
// we exercise the anon branch; the assertion is "alt content
// rendered, dashboard content did not leak". Screenshot saved to
// /tmp for the human-eyes verification step.
func TestRenderAlt_AnonSeesAltAtSameURL(t *testing.T) {
	application := app.NewApp("vis")
	application.RegisterScreen(
		app.NewScreen("/", &textComp{tag: "dashboard-real"}).
			WithTitle("Dashboard").
			WithPolicy(app.PolicyFunc(func(ctx context.Context) app.Decision {
				return decide.RenderAlt(func() component.Component {
					return &textComp{tag: "anon-landing"}
				})
			})),
		nil,
	)
	ds := New(application)
	srv := httptest.NewServer(ds)
	t.Cleanup(srv.Close)

	chCtx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(chromedptest.BrowserPath(t))))
	var body string
	var shot []byte
	err := chromedp.Do(chCtx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`[data-text="anon-landing"]`)),
		chromedptest.EvalInto(`document.body.innerText`, &body),
		chromedptest.Into(&shot, chromedp.FullScreenshot(90)),
	)
	if err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !strings.Contains(body, "anon-landing") {
		t.Errorf("alt body missing; got %q", body)
	}
	if strings.Contains(body, "dashboard-real") {
		t.Errorf("dashboard body leaked through despite RenderAlt; got %q", body)
	}
	_ = os.WriteFile("/tmp/gofastr-vis-render-alt-anon.png", shot, 0o644)
}
