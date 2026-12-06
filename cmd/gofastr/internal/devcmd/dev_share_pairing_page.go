package devcmd

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type previewLoginPage struct {
	markup string
	policy string
}

// These documents include only the built-in app.css floor and the CSS of their
// rendered components. No runtime, app assets or user-supplied styles reach the gate.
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
	doc := render.Tag("html", map[string]string{"lang": "en"},
		render.Tag("head", nil,
			render.VoidTag("meta", map[string]string{"charset": "utf-8"}),
			html.Meta("viewport", "width=device-width, initial-scale=1"),
			render.Tag("title", nil, render.Text("GoFastr preview")),
			render.Tag("style", nil, render.HTML(css)),
		),
		render.Tag("body", nil, body),
	)
	return previewLoginPage{markup: "<!doctype html>" + string(doc), policy: policy}
}

func previewLoginBody(fieldError string) render.HTML {
	brand := ui.Center(ui.CenterConfig{}, ui.Muted(render.Text("GoFastr Dev")))
	intro := html.Paragraph(html.TextConfig{}, ui.Muted(render.Text("Enter the pairing code from the person who shared this preview.")))
	form := ui.Form(ui.FormConfig{Action: previewPairPath, SubmitLabel: "Open preview", SubmitFullWidth: true}, previewLoginField(fieldError))
	card := ui.AuthCard(ui.AuthCardConfig{
		Title:  "Open preview",
		Body:   ui.Stack(ui.StackConfig{Gap: ui.GapLG, TrimMargins: true}, intro, form),
		Footer: ui.Muted(render.Text("Access is temporary. The app may still ask you to sign in.")),
	})
	return html.Main(html.MainConfig{}, ui.Center(ui.CenterConfig{MinHeight: "screen"},
		ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow, Pad: ui.ContainerPadPage}, brand, card)))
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
	return uihost.New(app.NewApp("gofastr-preview")).AppCSSFor(t) + ui.ComponentCSS(body, t)
}
