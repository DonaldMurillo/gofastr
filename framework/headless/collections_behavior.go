package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var collectionsJS = behaviorsFS.MustString("collections.js")

// CollectionsBehaviorName is the runtime module that binds the tag
// input's and the repeater's hooks.
const CollectionsBehaviorName = "headless-collections"

var _ = uiregistry.RegisterBehavior(CollectionsBehaviorName, collectionsJS,
	uiregistry.Markers("[data-hui-tag-input]", "[data-hui-repeater]"))
