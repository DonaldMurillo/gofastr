package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var sortabledragJS = behaviorsFS.MustString("sortabledrag.js")

// SortableDragBehaviorName is the runtime module that drags a sortable row by its grip.
const SortableDragBehaviorName = "headless-sortabledrag"

var _ = uiregistry.RegisterBehavior(SortableDragBehaviorName, sortabledragJS,
	uiregistry.Markers("[data-hui-sortable]"),
	uiregistry.Requires(SortableListBehaviorName))
