package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// RowClickBehaviorName is the runtime module behind clickable Table rows:
// it delegates non-interactive body row clicks to the row's primary anchor.
const RowClickBehaviorName = "headless-row-click"

var ensureRowClickBehaviorOnce sync.Once

func ensureRowClickBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureRowClickBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(RowClickBehaviorName, behaviorsFS.MustString("rowclick.js"),
			uiregistry.Markers("[data-hui-table-row-click]"))
	})
}
