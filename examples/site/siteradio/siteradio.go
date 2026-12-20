// Package siteradio renders the GoFastr FM header trigger, its embedded track
// catalog, and registers the demand-loaded site-radio behavior and owned
// stylesheet. The floating player mounts on document.body outside the swapped
// layout slot so playback survives client-side navigation.
package siteradio

import (
	_ "embed"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

//go:embed radio.js
var radioJS string

//go:embed radio-ui.js
var radioUIJS string

var _ = registry.RegisterBehavior("site-radio-ui", radioUIJS, registry.OnRequest())

var _ = registry.RegisterBehavior("site-radio", radioJS,
	registry.Markers("[data-site-radio]"),
	registry.Requires("site-radio-ui"))

// HeaderTrigger renders the quiet ghost radio icon button placed in siteheader.
// It reuses ui.Button (whose stylesheet is already eager) so initial page paint
// loads zero radio CSS until a visitor clicks to tune in.
func HeaderTrigger() render.HTML {
	return ui.Button(ui.ButtonConfig{
		Label:    "GoFastr FM radio",
		Icon:     icons.Radio,
		IconOnly: true,
		Variant:  ui.ButtonGhost,
		ExtraAttrs: html.Attrs{
			"data-site-radio": "",
			"aria-pressed":    "false",
		},
	})
}

// Payload emits a minimal inert <template> naming /radio/manifest.json via a
// standard src= attribute so GoFastr's static exporter rewrites it under
// --export-base while adding near-zero bytes to the landing page's first paint.
func Payload() render.HTML {
	return render.Tag("template", map[string]string{
		"data-site-radio-src": "",
	}, render.VoidTag("source", map[string]string{
		"src": "/radio/manifest.json",
	}))
}
