package headless

import (
	_ "embed"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//go:embed otp.js
var otpJS string

// OneTimeCodeBehaviorName is the runtime module that binds segmented
// one-time code digit cells to their canonical text input.
const OneTimeCodeBehaviorName = "headless-otp"

var _ = uiregistry.RegisterBehavior(OneTimeCodeBehaviorName, otpJS,
	uiregistry.Markers("[data-hui-otp]"))
