package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// themedSchemes maps the id of a Themed block to the scheme of the ColorScheme nearest above it, "" for the page's own.
var themedSchemes = map[string]string{
	"page": "", "light": "light", "dark": "dark",
	"light-dark": "dark", "light-dark-light": "light", "dark-light": "light",
	"dark-light-dark": "dark", "light-dark-light-dark-light-dark": "dark",
}

func themedSchemesPage(ref style.ThemeRef) render.HTML {
	block := func(id string) render.HTML {
		return Themed(ref, render.HTML(`<p id="`+id+`">`+id+`</p>`))
	}
	light := func(in ...render.HTML) render.HTML { return ColorScheme(SchemeLight, in...) }
	dark := func(in ...render.HTML) render.HTML { return ColorScheme(SchemeDark, in...) }
	return render.Join(
		block("page"),
		light(block("light"),
			dark(block("light-dark"),
				light(block("light-dark-light"), dark(light(dark(block("light-dark-light-dark-light-dark"))))))),
		dark(block("dark"), light(block("dark-light"), dark(block("dark-light-dark")))),
	)
}

func TestThemedFollowsTheNearestScheme(t *testing.T) {
	if testing.Short() {
		t.Skip("browser test disabled in short mode")
	}
	alt := style.DefaultTheme()
	alt.Colors.Background.Value = "#fff1e6"
	alt.Colors.Success = style.Color{} // the override names only a dark one, so in light the app theme's shows
	alt.DarkColors = map[string]string{"background": "#2b0a3d", "success": "#00ff88"}
	alt.DarkCode = map[string]string{"kw": "#ffcc00"}
	ref := style.RegisterThemeOverride(alt)
	app := theme.Default()
	css := app.CSSCustomProperties() + "\n" + style.ThemeOverrideCSS(ref.Hash(), alt)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html %s><meta charset=utf-8><style>%s</style><body>%s`,
			map[string]string{"light": `data-color-scheme="light"`, "dark": `data-color-scheme="dark"`}[r.URL.Query().Get("page")],
			css, themedSchemesPage(ref))
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)

	painted := map[string]string{
		"light": "rgb(255, 241, 230) light " + alt.Code.KW.Value + " " + app.Colors.Success.Value,
		"dark":  "rgb(43, 10, 61) dark #ffcc00 #00ff88",
	}
	const js = `Object.fromEntries([...document.querySelectorAll('p[id]')].map(p => {
		const s = getComputedStyle(p.parentElement);
		return [p.id, [s.backgroundColor, s.colorScheme, s.getPropertyValue('--tk-kw'), s.getPropertyValue('--color-success')].join(' ')];
	}))`
	for _, tc := range []struct{ os, page, scheme string }{
		{"light", "", "light"}, {"dark", "", "dark"},
		{"light", "dark", "dark"}, {"dark", "light", "light"},
		{"dark", "dark", "dark"}, {"light", "light", "light"},
	} {
		var got map[string]string
		if err := chromedp.Do(ctx,
			chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{
				{Name: "prefers-color-scheme", Value: tc.os},
			}}),
			chromedp.Navigate(srv.URL+"/?page="+tc.page), chromedptest.EvalInto(js, &got)); err != nil {
			t.Fatal(err)
		}
		for id, scheme := range themedSchemes {
			if scheme == "" {
				scheme = tc.scheme
			}
			if got[id] != painted[scheme] {
				t.Errorf("a %s OS, page %q: block %s paints %q, want the %s %q", tc.os, tc.page, id, got[id], scheme, painted[scheme])
			}
		}
	}
}
