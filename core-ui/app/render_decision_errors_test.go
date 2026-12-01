package app_test

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// RenderPage and RenderPartial answer a policy's decision the same way:
// HTML for allow and an alternate, an error naming their Result variant
// for a redirect or a block.
func TestRenderPageAndPartialAnswerDecisionsAlike(t *testing.T) {
	a := app.NewApp("t")
	a.Register("/open", &homeComp{}, nil)
	a.RegisterScreen(app.NewScreen("/alt", &homeComp{}).WithPolicy(altPolicy()), nil)
	a.RegisterScreen(app.NewScreen("/dash", &homeComp{}).WithPolicy(authedPolicy()), nil)
	a.RegisterScreen(app.NewScreen("/vault", &homeComp{}).WithPolicy(blockPolicy()), nil)
	ctx := context.Background()
	for _, r := range []struct {
		what, result string
		render       func(context.Context, string) (render.HTML, error)
	}{
		{"page", "RenderPageResult", a.RenderPage},
		{"partial", "RenderPartialResult", a.RenderPartial},
	} {
		if html, err := r.render(ctx, "/open"); err != nil || !strings.Contains(string(html), "<p>home</p>") {
			t.Errorf("%s /open: %q, %v", r.what, html, err)
		}
		if html, err := r.render(ctx, "/alt"); err != nil || !strings.Contains(string(html), "anon-landing") {
			t.Errorf("%s /alt: %q, %v", r.what, html, err)
		}
		for path, want := range map[string]string{
			"/dash":  `app: ` + r.what + ` "/dash" policy returned redirect to "/login"; use ` + r.result + ` to handle`,
			"/vault": `app: ` + r.what + ` "/vault" policy returned block status 403; use ` + r.result + ` to handle`,
		} {
			if html, err := r.render(ctx, path); err == nil || err.Error() != want || html != "" {
				t.Errorf("%s %s: %q, %v; want error %q", r.what, path, html, err, want)
			}
		}
	}
}
