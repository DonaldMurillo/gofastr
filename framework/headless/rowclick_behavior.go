package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

const RowClickBehaviorName = "headless-row-click"

var ensureRowClickBehaviorOnce sync.Once

func ensureRowClickBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureRowClickBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(RowClickBehaviorName, behaviorsFS.MustString("rowclick.js"),
			uiregistry.Markers("[data-hui-table-row-click]"))
	})
}
