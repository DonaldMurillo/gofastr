package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/internal/mediatype"
)

var sortablelistJS = behaviorsFS.MustString("sortablelist.js")

// SortableListBehaviorName is the runtime module that binds the sortable list's data-hui-* hooks.
const SortableListBehaviorName = "headless-sortablelist"

var _ = uiregistry.RegisterBehavior(SortableListBehaviorName, sortablelistJS,
	uiregistry.Markers("[data-hui-sortable]"), func(e *uiregistry.BehaviorEntry) {
		e.Source = mediatype.WithJSONResponseCheck(e.Source)
	})
