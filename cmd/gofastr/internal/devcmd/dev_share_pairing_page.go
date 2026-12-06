package devcmd

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

//go:embed dev_share_pairing_page.css
var previewPairingLayout string

type previewLoginPage struct {
	markup string
	policy string
}

// These documents include only the built-in theme and CSS for their rendered
// components. No runtime, app assets or user-supplied styles reach the gate.
var previewLoginPages = sync.OnceValue(func() [2]previewLoginPage {
	return [2]previewLoginPage{buildPreviewLoginPage(""), buildPreviewLoginPage("That code didn’t match. Check it and try again.")}
})

func previewLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.URL.Path != previewPairPath {
		http.Error(w, "Preview access required", http.StatusUnauthorized)
		return
	}
	page := previewLoginPages()[0]
	if r.Method == http.MethodPost {
		page = previewLoginPages()[1]
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", page.policy)
	// no-referrer makes Chromium send Origin: null on native form POSTs.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = fmt.Fprint(w, page.markup)
}

func buildPreviewLoginPage(fieldError string) previewLoginPage {
	body := previewLoginBody(fieldError)
	css := previewLoginCSS(body)
	sum := sha256.Sum256([]byte(css))
	policy := "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
		"'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
	return previewLoginPage{
		markup: `<!doctype html><html lang="en"><head><meta charset="utf-8">` +
			`<meta name="viewport" content="width=device-width, initial-scale=1"><title>GoFastr preview</title><style>` +
			css + "</style></head><body>" + string(body) + "</body></html>",
		policy: policy,
	}
}

func previewLoginBody(fieldError string) render.HTML {
	brand := html.Paragraph(html.TextConfig{Class: "preview-brand"}, render.Text("GoFastr Dev"))
	intro := html.Paragraph(html.TextConfig{Class: "preview-intro"}, render.Text("Enter the pairing code from the person who shared this preview."))
	//gofastr:allow(GOFASTR1402) pairing POSTs require the exact public HTTPS Origin before checking the code.
	form := ui.Form(ui.FormConfig{Action: previewPairPath, SubmitLabel: "Open preview", SubmitFullWidth: true}, previewLoginField(fieldError))
	footer := render.Text("Access is temporary. The app may still ask you to sign in.")
	card := ui.AuthCard(ui.AuthCardConfig{
		Title:  "Open preview",
		Body:   render.Join(intro, form),
		Footer: footer,
	})
	return html.Main(html.MainConfig{Class: "preview-shell"}, html.Div(html.DivConfig{Class: "preview-content"}, brand, card))
}

func previewLoginField(fieldError string) render.HTML {
	return ui.FormField(ui.FormFieldConfig{
		Label: "Pairing code", For: "preview-code", Required: true, Error: fieldError,
		Input: func(field headless.FieldControl) render.HTML {
			return ui.Control(ui.ControlConfig{
				Field: field, Type: "password", Name: "code", AutoComplete: "off",
				NoSpellCheck: true, EnterKeyHint: "go",
			})
		},
	})
}

func previewLoginCSS(body render.HTML) string {
	t := theme.Default()
	var css strings.Builder
	css.WriteString(t.CSSCustomProperties())
	for _, name := range registry.Scan(string(body)) {
		entry, ok := registry.Lookup(name)
		if ok {
			css.WriteString(entry.CSSFor(t))
		}
	}
	css.WriteString(previewPairingLayout)
	return css.String()
}
