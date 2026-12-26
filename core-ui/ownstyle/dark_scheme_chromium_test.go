package ownstyle

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// darkNestings maps the elements around a leaf, outermost first, to the scheme its rules must follow, "" for the page's.
var darkNestings = map[string]map[string]string{
	"app": {
		"":      "",
		"light": "light", "dark": "dark",
		"dark light": "light", "light dark": "dark",
		"dark light dark light": "light", "light dark light dark": "dark",
	},
	"own": {
		"owner":       "",
		"light owner": "light", "owner light": "light", "light+owner": "light",
		"dark owner": "dark", "dark+owner": "dark",
		"dark light owner": "light", "dark owner light": "light", "light owner owner": "light",
		"light dark owner": "dark", "owner light dark+owner": "dark",
		"dark light dark light owner": "light", "light dark light dark owner": "dark",
	},
}

var nestingAttrs = strings.NewReplacer("+", " ", "owner", `data-cui-scope="own"`, "light", `data-color-scheme="light"`, "dark", `data-color-scheme="dark"`)

func nestedLeaf(path string) string {
	steps := strings.Fields(path)
	var b strings.Builder
	for _, step := range steps {
		b.WriteString("<div " + nestingAttrs.Replace(step) + ">")
	}
	return b.String() + `<i class="a" id="` + path + `">x</i>` + strings.Repeat("</div>", len(steps))
}

// darkSchemeServer serves /<sheet>: every nesting of that sheet, blue by its own rule and red by its (--dark) one.
func darkSchemeServer(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	for sheet, kind := range map[string]Kind{"app": KindApp, "own": KindScoped} {
		css, err := Compile(mustParse(t, ".a { color: rgb(0, 0, 255); } @media (--dark) { .a { color: rgb(255, 0, 0); } }"),
			sheet, kind, style.ThemeToTokens(style.DefaultTheme()))
		if err != nil {
			t.Fatal(err)
		}
		var body strings.Builder
		for path := range darkNestings[sheet] {
			body.WriteString(nestedLeaf(path))
		}
		mux.HandleFunc("/"+sheet, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `<!doctype html><html %s><meta charset=utf-8><style>%s</style>%s`, nestingAttrs.Replace(r.URL.Query().Get("page")), css, body.String())
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func checkDarkNestings(t *testing.T, ctx context.Context, url, os, page, sheet string) {
	t.Helper()
	const js = `Object.fromEntries([...document.querySelectorAll('[id]')].map(e => [e.id, {'rgb(255, 0, 0)': 'dark', 'rgb(0, 0, 255)': 'light'}[getComputedStyle(e).color] ?? 'none']))`
	var got map[string]string
	if err := chromedp.Do(ctx,
		chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: os}}}),
		chromedp.Navigate(url+"/"+sheet+"?page="+page), chromedptest.EvalInto(js, &got)); err != nil {
		t.Fatal(err)
	}
	for path, scheme := range darkNestings[sheet] {
		if want := cmp.Or(scheme, page, os); got[path] != want {
			t.Errorf("OS %s, page %q, %s sheet, %q: shows its %s rules, want %s", os, page, sheet, path, got[path], want)
		}
	}
}

func TestDarkRulesFollowTheNearestScheme(t *testing.T) {
	url, ctx := darkSchemeServer(t), chromedptest.Context(t)
	for _, tc := range []struct{ os, page string }{{"light", ""}, {"dark", ""}, {"light", "dark"}, {"dark", "light"}} {
		checkDarkNestings(t, ctx, url, tc.os, tc.page, "app")
		checkDarkNestings(t, ctx, url, tc.os, tc.page, "own")
	}
}
