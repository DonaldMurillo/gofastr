package headless

import (
	"sync"

	uiregistry "github.com/DonaldMurillo/gofastr/core-ui/registry"
)

var (
	builtinsOnce sync.Once
)

func init() {
	uiregistry.OnPrepare(EnsureRegistered)
	uiregistry.OnResolveBehavior(resolveBuiltinBehavior)
}

func resolveBuiltinBehavior(name string) bool {
	switch name {
	case BehaviorName:
		ensureBehavior()
	case BellBehaviorName:
		ensureBellBehavior()
	case CarouselBehaviorName:
		ensureCarouselBehavior()
	case CarryBehaviorName:
		ensureCarryBehavior()
	case CollectionsBehaviorName:
		ensureCollectionsBehavior()
	case ComboboxBehaviorName:
		ensureComboboxBehavior()
	case ControlsBehaviorName:
		ensureControlsBehavior()
	case CopyBehaviorName:
		ensureCopyBehavior()
	case DatePickerBehaviorName:
		ensureDatePickerBehavior()
	case DisclosureBehaviorName:
		ensureDisclosureBehavior()
	case FeedbackBehaviorName:
		ensureFeedbackBehavior()
	case FullscreenBehaviorName:
		ensureFullscreenBehavior()
	case LeaveGuardBehaviorName:
		ensureLeaveGuardBehavior()
	case MenuBehaviorName:
		ensureMenuBehavior()
	case MultiSelectBehaviorName:
		ensureMultiSelectBehavior()
	case NavigationBehaviorName:
		ensureNavigationBehavior()
	case NumbersBehaviorName:
		ensureNumbersBehavior()
	case OneTimeCodeBehaviorName:
		ensureOTPBehavior()
	case OverlayBehaviorName:
		ensureOverlayBehavior()
	case PaneHostBehaviorName:
		ensurePaneHostBehavior()
	case RailBehaviorName:
		ensureRailBehavior()
	case ReadyBehaviorName:
		ensureReadyBehavior()
	case ResizableBehaviorName:
		ensureResizableBehavior()
	case RowClickBehaviorName:
		ensureRowClickBehavior()
	case SelectionCopyBehaviorName:
		ensureSelectionCopyBehavior()
	case SidebarBehaviorName:
		ensureSidebarBehavior()
	case SortableDragBehaviorName:
		ensureSortableDragBehavior()
	case SortableListBehaviorName:
		ensureSortableListBehavior()
	case TOCBehaviorName:
		ensureTOCBehavior()
	case TabsBehaviorName:
		ensureTabsBehavior()
	case ToolbarBehaviorName:
		ensureToolbarBehavior()
	case TooltipBehaviorName:
		ensureTooltipBehavior()
	case TreeBehaviorName:
		ensureTreeBehavior()
	case UploadBehaviorName:
		ensureUploadBehavior()
	case UploadPreviewBehaviorName:
		ensureUploadPreviewBehavior()
	case UploadTransferBehaviorName:
		ensureUploadTransferBehavior()
	case UploadChunkedBehaviorName:
		ensureUploadChunkedBehavior()
	case UploadFormBehaviorName:
		ensureUploadFormBehavior()
	case ValidityBehaviorName:
		ensureValidityBehavior()
	case WhenBehaviorName:
		ensureWhenBehavior()
	case WizardBehaviorName:
		ensureWizardBehavior()
	default:
		return false
	}
	return true
}

// EnsureCoreRegistered registers the ambient headless behaviors whose markers
// can appear without calling a specific headless component constructor
// (toasts/feedback, SPA/confirm readiness, locale numbers, and disclosures).
func EnsureCoreRegistered() {
	ensureFeedbackBehavior()
	ensureReadyBehavior()
	ensureNumbersBehavior()
	ensureDisclosureBehavior()
}

// EnsureBehaviorRegistered registers the core data-hui-* behavior module.
func EnsureBehaviorRegistered() { ensureBehavior() }

// EnsureDisclosureRegistered registers the disclosure behavior module.
func EnsureDisclosureRegistered() { ensureDisclosureBehavior() }

// EnsureNavigationRegistered registers the navigation/theme/shortcut behavior module.
func EnsureNavigationRegistered() { ensureNavigationBehavior() }

// EnsureRailRegistered registers the section rail observer behavior module.
func EnsureRailRegistered() { ensureRailBehavior() }

// EnsureValidityRegistered registers the field/choice validity behavior module.
func EnsureValidityRegistered() { ensureValidityBehavior() }

// EnsureUploadPreviewRegistered registers the shared CSP-safe data-URL upload preview behavior module.
func EnsureUploadPreviewRegistered() { ensureUploadPreviewBehavior() }

// EnsureRegistered registers all built-in headless runtime behaviors and
// strings once. It is safe to call concurrently and is invoked automatically
// by full-bundle callers and tests so non-UI apps pay zero init cost.
func EnsureRegistered() {
	builtinsOnce.Do(registerBuiltins)
}

func registerBuiltins() {
	ensureBehavior()
	ensureBellBehavior()
	ensureCarouselBehavior()
	ensureCarryBehavior()
	ensureCollectionsBehavior()
	ensureComboboxBehavior()
	ensureControlsBehavior()
	ensureCopyBehavior()
	ensureDatePickerBehavior()
	ensureDisclosureBehavior()
	ensureFeedbackBehavior()
	ensureFullscreenBehavior()
	ensureLeaveGuardBehavior()
	ensureMenuBehavior()
	ensureMultiSelectBehavior()
	ensureNavigationBehavior()
	ensureNumbersBehavior()
	ensureOTPBehavior()
	ensureOverlayBehavior()
	ensurePaneHostBehavior()
	ensureRailBehavior()
	ensureReadyBehavior()
	ensureResizableBehavior()
	ensureRowClickBehavior()
	ensureSelectionCopyBehavior()
	ensureSidebarBehavior()
	ensureSortableDragBehavior()
	ensureSortableListBehavior()
	ensureTOCBehavior()
	ensureTabsBehavior()
	ensureToolbarBehavior()
	ensureTooltipBehavior()
	ensureTreeBehavior()
	ensureUploadBehavior()
	ensureUploadPreviewBehavior()
	ensureUploadTransferBehavior()
	ensureUploadChunkedBehavior()
	ensureUploadFormBehavior()
	ensureValidityBehavior()
	ensureWhenBehavior()
	ensureWizardBehavior()
}
