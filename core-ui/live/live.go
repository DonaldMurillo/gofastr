// Package live registers the browser modules for live data. A program
// that serves live regions, fields or write triggers imports it for the
// registrations alone:
//
//   - `live` reads the SSE bus, syncs with the server and keeps
//     data-cui-live-field values fresh (live.js);
//   - `live-region` swaps fresh HTML into data-cui-live regions
//     (liveregion.js);
//   - `live-write` runs the optimistic writes data-cui-live-m triggers
//     start (livewrite.js).
//
// The last two work through the record store `live` keeps, so each
// requires it, and `live` requires `sse`.
package live

import (
	_ "embed"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// What live-write reads out in #cui-live-status when a write fails.
var (
	sayWriteFailed   = i18n.Define("live.write_failed", "Could not save that change.")
	sayWriteConflict = i18n.Define("live.write_conflict", "Not saved: someone else changed this first.")
)

func init() { runtime.RegisterStrings(sayWriteFailed, sayWriteConflict) }

//go:embed live.js
var liveJS string

//go:embed liveregion.js
var regionJS string

//go:embed livewrite.js
var writeJS string

var (
	_ = registry.RegisterBehavior("live", liveJS,
		registry.Markers("[data-cui-live-field]"),
		registry.Requires("sse"))
	_ = registry.RegisterBehavior("live-region", regionJS,
		registry.Markers("[data-cui-live]"),
		registry.Requires("live"))
	_ = registry.RegisterBehavior("live-write", writeJS,
		registry.Markers("[data-cui-live-m]"),
		registry.Interactions(registry.Interaction{Event: "click", Selector: "[data-cui-live-m]"}),
		registry.Requires("live"))
)
