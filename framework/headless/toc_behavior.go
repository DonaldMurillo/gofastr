package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// TOCBehaviorName is the module that marks the table of contents' active entry.
const TOCBehaviorName = "headless-toc"

var ensureTOCBehaviorOnce sync.Once

func ensureTOCBehavior() {
	ensureRailBehavior()
	uiregistry.RegisterBuiltinsOnce(&ensureTOCBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(TOCBehaviorName, behaviorsFS.MustString("toc.js"),
			uiregistry.Markers("[data-hui-toc]"), uiregistry.LazyLoad(uiregistry.LazyIdle),
			uiregistry.Requires(RailBehaviorName))
	})
}
