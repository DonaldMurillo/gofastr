// Package browserzone tells a server-rendered page its reader's time zone and clock.
package browserzone

import (
	"context"
	_ "embed"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
)

//go:embed browserzone.js
var browserZoneJS string

var _ = registry.RegisterBehavior("browserzone", browserZoneJS, registry.Markers("[data-cui-browser-zone]", "[data-cui-time-choice]"), registry.LazyLoad(registry.LazyIdle))

const (
	cookieName  = "gofastr_tz"
	zoneCookie  = "gofastr_zone"
	hoursCookie = "gofastr_hours"
)

// BrowserZone is the zone choice that follows the reader's browser.
const BrowserZone = "browser"

// Display is how pages write times.
type Display struct {
	// Zone nil follows the reader's browser, in UTC until it is known.
	Zone  *time.Location
	Hours i18n.HourCycle
}

type shown struct {
	zone    *time.Location
	follows bool
	read    *atomic.Bool // whether In or Zone answered, shared by the With calls of one page
}

type shownKey struct{}

// With settles how In, Follow and i18n.Time treat ctx's reader: as they chose in this browser, or def.
func With(ctx context.Context, def Display) context.Context {
	s := shown{zone: def.Zone, follows: def.Zone == nil, read: new(atomic.Bool)}
	if outer, ok := ctx.Value(shownKey{}).(shown); ok {
		s.read = outer.read
	}
	if r := app.RequestFromContext(ctx); r != nil {
		if c, err := r.Cookie(zoneCookie); err == nil {
			if c.Value == BrowserZone {
				s.follows = true
			} else if z := location(c.Value); z != nil {
				s.zone, s.follows = z, false
			}
		}
		if s.follows {
			s.zone = FromRequest(r)
		}
		if c, err := r.Cookie(hoursCookie); err == nil {
			switch c.Value {
			case "auto":
				def.Hours = i18n.HourLocale
			case "12":
				def.Hours = i18n.Hour12
			case "24":
				def.Hours = i18n.Hour24
			}
		}
	}
	return i18n.WithHourCycle(context.WithValue(ctx, shownKey{}, s), def.Hours)
}

// In is t in the zone With settled, UTC without one.
func In(ctx context.Context, t time.Time) time.Time {
	z, _ := Zone(ctx)
	return t.In(z)
}

// Zone is the zone In uses, and whether it follows the browser.
func Zone(ctx context.Context) (z *time.Location, follows bool) {
	s, ok := ctx.Value(shownKey{}).(shown)
	if ok {
		s.read.Store(true)
	}
	if s.zone == nil {
		return time.UTC, s.follows
	}
	return s.zone, s.follows
}

// Follow is Detect for a page under With, drawn after its times: empty with none, or with a zone of its own.
func Follow(ctx context.Context) render.HTML {
	s, _ := ctx.Value(shownKey{}).(shown)
	if !s.follows || !s.read.Load() || app.RequestFromContext(ctx) == nil {
		return ""
	}
	return Detect(s.zone)
}

// ZoneChoice marks a <select>, or an element around one, whose value, BrowserZone or an IANA name, becomes the reader's zone.
func ZoneChoice() map[string]string { return map[string]string{"data-cui-time-choice": "zone"} }

// HoursChoice marks a <select>, or an element around one, whose value, "auto", "12" or "24", becomes the reader's clock.
func HoursChoice() map[string]string { return map[string]string{"data-cui-time-choice": "hours"} }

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
	return location(c.Value)
}

func location(escaped string) *time.Location {
	name, err := url.QueryUnescape(escaped)
	if err != nil || name == "" || name == "Local" || len(name) > 64 {
		return nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	return loc
}
