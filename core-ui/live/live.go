// Package live registers the browser modules for live data: live, live-region, live-field,
// live-value and live-write. A program serving live content imports it for the registrations.
package live

import (
	_ "embed"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

var (
	sayWriteFailed   = i18n.Define("live.write_failed", "Could not save that change.")
	sayWriteConflict = i18n.Define("live.write_conflict", "Not saved: someone else changed this first.")
)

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

var registerOnce sync.Once

// EnsureRegistered registers the live-data browser behaviors and strings once.
// Called automatically by framework/live when live channels, regions, or fields
// are registered so apps that do not use live data pay zero init or binary cost.
func EnsureRegistered() {
	registerOnce.Do(func() {
		registry.RegisterBuiltins(func() {
			runtime.RegisterStrings(sayWriteFailed, sayWriteConflict)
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
		})
	})
}
