package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// TreeBehaviorName is the runtime module that binds the tree's data-hui-* hooks.
const TreeBehaviorName = "headless-tree"

var ensureTreeBehaviorOnce sync.Once

func ensureTreeBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureTreeBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(TreeBehaviorName, behaviorsFS.MustString("tree.js"),
			uiregistry.Markers("[data-hui-tree]"),
			uiregistry.Requires("rpc"))
	})
}
