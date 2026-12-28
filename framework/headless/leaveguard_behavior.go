package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// LeaveGuardBehaviorName is the runtime module that keeps a
// data-hui-leave-guard form's unsaved-changes state and asks before a
// navigation, a layer close or a reload drops it.
const LeaveGuardBehaviorName = "headless-leaveguard"

var (
	leaveGuardPhrase       = i18n.Define("headless.leave_guard", "You have unsaved changes.")
	leaveGuardUnsentPhrase = i18n.Define("headless.leave_guard_unsent", "What you wrote was not sent.")
)

var ensureLeaveGuardBehaviorOnce sync.Once

func ensureLeaveGuardBehavior() {
	uiregistry.RegisterBuiltinsOnce(&ensureLeaveGuardBehaviorOnce, func() {
		_ = uiregistry.RegisterBehavior(LeaveGuardBehaviorName, behaviorsFS.MustString("leaveguard.js"),
			uiregistry.Markers("[data-hui-leave-guard]"))
		runtime.RegisterStrings(leaveGuardPhrase, leaveGuardUnsentPhrase)
	})
}
