package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/internal/mediatype"
)

// SortableListBehaviorName is the runtime module that binds the sortable list's data-hui-* hooks.
const SortableListBehaviorName = "headless-sortablelist"

var ensureSortableListBehaviorOnce sync.Once

func ensureSortableListBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureSortableListBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(SortableListBehaviorName, behaviorsFS.MustString("sortablelist.js"),
			uiregistry.Markers("[data-hui-sortable]"), func(e *uiregistry.BehaviorEntry) {
				e.Source = mediatype.WithJSONResponseCheck(e.Source)
			})
	})
}
