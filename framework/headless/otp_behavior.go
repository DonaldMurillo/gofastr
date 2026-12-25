package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var otpJS = behaviorsFS.MustString("otp.js")

// OneTimeCodeBehaviorName is the runtime module that binds segmented
// one-time code digit cells to their canonical text input.
const OneTimeCodeBehaviorName = "headless-otp"

var _ = uiregistry.RegisterBehavior(OneTimeCodeBehaviorName, otpJS,
	uiregistry.Markers("[data-hui-otp]"))
