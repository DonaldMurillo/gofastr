package print

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestPageCSSFromConfig(t *testing.T) {
	for _, c := range []struct {
		name string
		page PageConfig
		want string
	}{
		{"a4 portrait", PageConfig{Size: A4, Orientation: Portrait, Margin: MM(12)}, "@page { size: A4; margin: 12mm 12mm 12mm 12mm; }"},
		{"a4 landscape", PageConfig{Size: A4, Orientation: Landscape, Margin: MM(10)}, "@page { size: A4 landscape; margin: 10mm 10mm 10mm 10mm; }"},
		{"letter", PageConfig{Size: Letter, Orientation: Portrait, Margin: MM(20)}, "@page { size: Letter; margin: 20mm 20mm 20mm 20mm; }"},
		{"legal landscape", PageConfig{Size: Legal, Orientation: Landscape, Margin: MM(5)}, "@page { size: Legal landscape; margin: 5mm 5mm 5mm 5mm; }"},
		{"custom", PageConfig{Size: Custom, CustomWidth: "80mm", CustomHeight: "auto", Margin: MM(2)}, "@page { size: 80mm auto; margin: 2mm 2mm 2mm 2mm; }"},
		{"asymmetric margins", PageConfig{Size: A4, Margin: Margins{Top: "1in", Right: "2cm", Bottom: "10pt", Left: "5px"}}, "@page { size: A4; margin: 1in 2cm 10pt 5px; }"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := pageCSS(c.page); got != c.want {
				t.Errorf("pageCSS() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestCustomLengthRejected(t *testing.T) {
	got := pageCSS(PageConfig{Size: Custom, CustomWidth: "80mm;}body{display:none}@page{", CustomHeight: "auto"})
	if strings.Contains(got, "display:none") || !strings.Contains(got, "210mm auto") {
		t.Fatalf("unexpected pageCSS: %q", got)
	}
}

func TestShellDeclaresLang(t *testing.T) {
	for _, tc := range []struct{ lang, want string }{
		{"", `<html dir="ltr" lang="en">`},
		{"he", `<html dir="rtl" lang="he">`},
		{`x"><b`, `<html dir="ltr" lang="x&quot;&gt;&lt;b">`},
	} {
		if out := renderShell(shellInput{Lang: tc.lang, Title: "t"}); !strings.Contains(out, tc.want) {
			t.Errorf("lang %q: want %s", tc.lang, tc.want)
		}
	}
}

func TestLinksAppCSSWhenSet(t *testing.T) {
	out := renderShell(shellInput{Title: "t", AppCSSHref: "/__gofastr/app.css", BaseCSS: "x", PageCSS: "y"})
	if !strings.Contains(out, `<link rel="stylesheet" href="/__gofastr/app.css">`) {
		t.Errorf("app.css link missing: %q", out)
	}
}

func TestNoAppCSSWhenUnset(t *testing.T) {
	if out := renderShell(shellInput{Title: "t", BaseCSS: "x", PageCSS: "y"}); strings.Contains(out, `<link rel="stylesheet"`) {
		t.Errorf("unexpected stylesheet link: %q", out)
	}
}

func TestNeverLinksRuntimeJS(t *testing.T) {
	if out := renderShell(shellInput{Title: "t", BaseCSS: "x", PageCSS: "y", AutoPrintSrc: "/print/__autoprint.js"}); strings.Contains(out, "runtime.js") {
		t.Errorf("print shell linked runtime.js: %q", out)
	}
}

func TestAutoPrintUsesExternalScript(t *testing.T) {
	out := renderShell(shellInput{Title: "t", BaseCSS: "x", PageCSS: "y", AutoPrintSrc: "/print/__autoprint.js"})
	if !strings.Contains(out, `<script src="/print/__autoprint.js"></script>`) || strings.Contains(out, "window.print") {
		t.Errorf("auto-print script wrong: %q", out)
	}
}

func TestEffectivePageInherits(t *testing.T) {
	got := effectivePage(&PageConfig{Margin: MM(20)}, PageConfig{Size: A4, Orientation: Portrait, Margin: MM(12)})
	if got.Size != A4 || got.Orientation != Portrait || got.Margin.Top != "20mm" {
		t.Errorf("effectivePage = %+v", got)
	}
}

func TestShellAssetsRedSchemeGuarded(t *testing.T) {
	for _, a := range []struct{ name, val string }{
		{"javascript", "javascript:alert(1)"},
		{"vbscript", "vbscript:x"},
		{"data", "data:text/html,x"},
		{"protocol-relative", "//evil.example/p"},
	} {
		t.Run("css/"+a.name, func(t *testing.T) {
			if out := renderShell(shellInput{Title: "t", AppCSSHref: a.val, BaseCSS: "x", PageCSS: "y"}); strings.Contains(out, `href="`+a.val+`"`) {
				t.Errorf("SECURITY: [print-shell-asset-scheme] hostile css href %q rendered", a.val)
			}
		})
		t.Run("script/"+a.name, func(t *testing.T) {
			if out := renderShell(shellInput{Title: "t", BaseCSS: "x", PageCSS: "y", AutoPrintSrc: a.val}); strings.Contains(out, `src="`+a.val+`"`) {
				t.Errorf("SECURITY: [print-shell-asset-scheme] hostile script src %q rendered", a.val)
			}
		})
	}
	out := renderShell(shellInput{Title: "t", BaseCSS: "x", PageCSS: "y", AppCSSHref: "/__gofastr/app.css", AutoPrintSrc: "/print/__autoprint.js"})
	if !strings.Contains(out, `<link rel="stylesheet" href="/__gofastr/app.css">`) || !strings.Contains(out, `<script src="/print/__autoprint.js"></script>`) {
		t.Errorf("valid shell assets dropped:\n%s", out)
	}
}

func TestSecPerUserDocNotPublic(t *testing.T) {
	b := New(Config{}).Document(Document{Name: "invoice", Path: "/invoice/{id}", Build: docBuild("secret")})
	if rec := get(t, mount(t, b), "/print/invoice/42"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous read = %d, want 401", rec.Code)
	}
}

func TestSecComponentEscapedBodySafe(t *testing.T) {
	h := publicDocHandler(t, Document{
		Name: "echo", Path: "/echo/{id}",
		Build: func(r *http.Request) (component.Component, error) {
			return stubDoc{html: render.Text(router.Param(r, "id"))}, nil
		},
	})
	if body := get(t, h, "/print/echo/%3Cscript%3Ealert(1)%3C%2Fscript%3E").Body.String(); strings.Contains(body, "<script>alert(1)</script>") {
		t.Fatalf("unescaped script reached page: %q", body)
	}
}

func TestSecRawBodyIsTrustBoundary(t *testing.T) {
	h := publicDocHandler(t, Document{Name: "raw", Path: "/raw", Build: docBuild("<b data-x>raw</b>")})
	if body := get(t, h, "/print/raw").Body.String(); !strings.Contains(body, "<b data-x>raw</b>") {
		t.Errorf("raw HTML body not passed verbatim: %q", body)
	}
}

func TestSecNoStoreOnPerUserDoc(t *testing.T) {
	rec := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: docBuild("x")}), "/print/doc")
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
}

func TestSecCSPInlineStyleNotScript(t *testing.T) {
	csp := get(t, publicDocHandler(t, Document{Name: "doc", Path: "/doc", Build: docBuild("x")}), "/print/doc").Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "style-src 'self' 'unsafe-inline'") || !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Errorf("unexpected print CSP: %q", csp)
	}
}

func TestPDFBlocksInternalSubresource(t *testing.T) {
	out := renderShell(shellInput{Title: "receipt", BaseCSS: "x", PageCSS: "y"})
	if !strings.Contains(out, `http-equiv="Content-Security-Policy"`) || !strings.Contains(out, render.Escape(printCSP)) || !strings.Contains(printCSP, "default-src 'self'") {
		t.Fatalf("SECURITY: [ssrf] in-document CSP wrong:\n%s", out)
	}
	metaIdx := strings.Index(out, "Content-Security-Policy")
	for _, tag := range []string{"<link", "<script", "<img", "<body"} {
		if i := strings.Index(out, tag); i >= 0 && i < metaIdx {
			t.Errorf("SECURITY: [ssrf] %s appears before CSP meta", tag)
		}
	}
}

func TestPrintBaseCSSHasTheColumnKnob(t *testing.T) {
	if !strings.Contains(printBaseCSS, "var(--ui-print-doc-max-width, 820px)") {
		t.Fatal("printBaseCSS lost --ui-print-doc-max-width knob")
	}
}

func TestPrintTextUsesTheThemeBodyFont(t *testing.T) {
	if !strings.Contains(printBaseCSS, "font-family: var(--font-body,") {
		t.Fatal("printBaseCSS lost --font-body font-family")
	}
}

func TestPrintPreservesDataTableCellStyles(t *testing.T) {
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	amount := ui.DataTableRows(ui.DataTableConfig{}, []ui.Column{{Key: "amount", Header: "Amount", Align: "end"}}, []ui.Row{
		{Cells: map[string]render.HTML{"amount": render.Text("$24.00")}},
		{Cells: map[string]render.HTML{"amount": render.Text("$18.00")}},
	})
	body := string(amount) + `<table id="plain"><tbody><tr><td>Summary</td></tr></tbody></table>`
	b := New(Config{DefaultAccess: Public, AppCSSURL: "/app.css"}).Document(Document{Name: "doc", Path: "/doc", Build: docBuild(body)})
	mux := http.NewServeMux()
	mux.HandleFunc("/app.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		_, _ = io.WriteString(w, `:root {color-scheme: light dark;} body {font-size: 20px; line-height: 2;}`)
	})
	mux.Handle("/", mount(t, b))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t)
	var got struct {
		DataAlign, PlainAlign, DataPadding, PlainPadding, Scheme, FontSize string
	}
	if err := chromedp.Do(ctx, chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Media: "print"}),
		chromedp.Navigate(srv.URL+"/print/doc"), chromedptest.EvalInto(`(() => {
			const data = getComputedStyle(document.querySelector('.fui-data-table__table tbody td'));
			const plain = getComputedStyle(document.querySelector('#plain td'));
			return {DataAlign: data.textAlign, PlainAlign: plain.textAlign,
				DataPadding: data.paddingInlineStart, PlainPadding: plain.paddingInlineStart,
				Scheme: getComputedStyle(document.documentElement).colorScheme,
				FontSize: getComputedStyle(document.body).fontSize};
		})()`, &got)); err != nil {
		t.Fatal(err)
	}
	if got.DataAlign != "end" || got.PlainAlign != "start" || got.DataPadding != "16px" || got.PlainPadding != "8px" || got.Scheme != "light" || got.FontSize != "16px" {
		t.Errorf("printed styles = %+v", got)
	}
}
