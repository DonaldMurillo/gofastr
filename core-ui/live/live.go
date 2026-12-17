// Package live registers the browser modules for live data. A program
// that serves live regions, fields, values or write triggers imports it
// for the registrations alone:
//
//   - `live` follows the channels the page's content names on the SSE
//     bus and syncs with the server (live.js);
//   - `live-region` swaps fresh HTML into data-cui-live regions
//     (liveregion.js);
//   - `live-field` keeps data-cui-live-field values fresh (livefield.js);
//   - `live-value` fills store slices from channel values a Feed wires
//     (livevalue.js);
//   - `live-write` runs the optimistic writes data-cui-live-m triggers
//     start (livewrite.js), through live-field's record store.
//
// Each requires `live`, and `live` requires `sse`.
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

//go:embed livefield.js
var fieldJS string

//go:embed livevalue.js
var valueJS string

var (
	_ = registry.RegisterBehavior("live", liveJS,
		registry.Markers("[data-cui-live-ch]"),
		registry.Requires("sse"))
	_ = registry.RegisterBehavior("live-region", regionJS,
		registry.Markers("[data-cui-live]"),
		registry.Requires("live"))
	_ = registry.RegisterBehavior("live-field", fieldJS,
		registry.Markers("[data-cui-live-field]"),
		registry.Requires("live"))
	_ = registry.RegisterBehavior("live-value", valueJS,
		registry.Markers("[data-cui-live-feed]"),
		registry.Requires("live"))
	_ = registry.RegisterBehavior("live-write", writeJS,
		registry.Markers("[data-cui-live-m]"),
		registry.Interactions(registry.Interaction{Event: "click", Selector: "[data-cui-live-m]"}),
		registry.Requires("live-field"))
)
