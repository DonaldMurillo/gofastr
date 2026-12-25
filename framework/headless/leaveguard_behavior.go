package headless

import (
	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

var leaveguardJS = behaviorsFS.MustString("leaveguard.js")

// LeaveGuardBehaviorName is the runtime module that keeps a
// data-hui-leave-guard form's unsaved-changes state and asks before a
// navigation, a layer close or a reload drops it.
const LeaveGuardBehaviorName = "headless-leaveguard"

var _ = uiregistry.RegisterBehavior(LeaveGuardBehaviorName, leaveguardJS,
	uiregistry.Markers("[data-hui-leave-guard]"))

var (
	leaveGuardMessage = i18n.Define("headless.leave_guard", "You have unsaved changes.")
	leaveGuardUnsent  = i18n.Define("headless.leave_guard_unsent", "What you wrote was not sent.")
)

func init() {
	runtime.RegisterStrings(leaveGuardMessage, leaveGuardUnsent)
}
