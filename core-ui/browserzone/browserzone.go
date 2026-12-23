// Package browserzone tells a server-rendered page the time zone of the browser reading it.
package browserzone

import (
	"context"
	_ "embed"
	"net/http"
	"net/url"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/render"
)

//go:embed browserzone.js
var browserZoneJS string

var _ = registry.RegisterBehavior("browserzone", browserZoneJS, registry.Markers("[data-cui-browser-zone]"))

const cookieName = "gofastr_tz"

// Detect marks a page that shows times as in, nil when it could not tell. The browser saves its own zone
// in a cookie and, when that is another one, draws the page again, once.
func Detect(in *time.Location) render.HTML {
	name := ""
	if in != nil {
		name = in.String()
	}
	return render.Tag("template", map[string]string{"data-cui-browser-zone": name})
}

// From is the zone the browser behind ctx saved, or nil. The browser says it, so it only suits
// how a page reads, never what someone may do.
func From(ctx context.Context) *time.Location {
	if r := app.RequestFromContext(ctx); r != nil {
		return FromRequest(r)
	}
	return nil
}

// FromRequest is From for a plain handler.
func FromRequest(r *http.Request) *time.Location {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil
	}
	name, err := url.QueryUnescape(c.Value)
	if err != nil || name == "" || name == "Local" || len(name) > 64 {
		return nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	return loc
}
