package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// SelectionCopyBehaviorName is the runtime module behind a selection's Copy
// control: it copies the checked rows as CSV.
const SelectionCopyBehaviorName = "headless-selection-copy"

var ensureSelectionCopyBehaviorOnce sync.Once

func ensureSelectionCopyBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureSelectionCopyBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(SelectionCopyBehaviorName, behaviorsFS.MustString("selectioncopy.js"),
			uiregistry.Markers("[data-hui-selection-copy]"))
	})
}
