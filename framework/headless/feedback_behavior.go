package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// FeedbackBehaviorName is the runtime module that binds the feedback hooks and
// owns the toast runtime the kernel's response-header path dispatches into.
const FeedbackBehaviorName = "headless-feedback"

var ensureFeedbackBehaviorOnce sync.Once

func ensureFeedbackBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureFeedbackBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(FeedbackBehaviorName, behaviorsFS.MustString("feedback.js"),
			uiregistry.Markers("[data-hui-copy]", "[data-hui-toast-stack]",
				"[data-cui-toast-stack]", "[data-hui-network-retry]"), uiregistry.LazyLoad(uiregistry.LazyIdle, "[data-hui-toast-ttl-ms]"))
	})
}
