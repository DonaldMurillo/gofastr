package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var treeJS = behaviorsFS.MustString("tree.js")

// TreeBehaviorName is the runtime module that binds the tree's data-hui-* hooks.
const TreeBehaviorName = "headless-tree"

var _ = uiregistry.RegisterBehavior(TreeBehaviorName, treeJS,
	uiregistry.Markers("[data-hui-tree]"),
	uiregistry.Requires("rpc"))
