package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

// OneTimeCodeBehaviorName is the runtime module that binds segmented
// one-time code digit cells to their canonical text input.
const OneTimeCodeBehaviorName = "headless-otp"

var ensureOTPBehaviorOnce sync.Once

func ensureOTPBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureOTPBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(OneTimeCodeBehaviorName, behaviorsFS.MustString("otp.js"),
			uiregistry.Markers("[data-hui-otp]"))
	})
}
