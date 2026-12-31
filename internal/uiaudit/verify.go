package uiaudit

import (
	"fmt"
	"math"
	"strings"
)

// VerifyParsedOutput enforces slot existence and geometry grounding for Pass 1/2/3 outputs.
func VerifyParsedOutput(parsed ParsedAuditOutput, snap *PageSnapshot, mask *NodeMask, stage ProvenanceStage, confidence float64) ([]AuditFinding, error) {
	return verifyParsedOutputWithThresholds(parsed, snap, mask, stage, confidence, AuditThresholds{})
}

func verifyParsedOutputWithThresholds(parsed ParsedAuditOutput, snap *PageSnapshot, mask *NodeMask, stage ProvenanceStage, confidence float64, thresholds AuditThresholds) ([]AuditFinding, error) {
	if snap == nil || mask == nil {
		return nil, fmt.Errorf("verifier requires snapshot and node mask")
	}
	switch parsed.Tag {
	case TagPass, TagEscalate:
		return nil, nil
	case TagProbe:
		return nil, verifyProbeSlots(parsed.Probes, mask)
	case TagIssue:
		return verifyIssues(parsed.Issues, snap, mask, stage, confidence, thresholds)
	default:
		return nil, fmt.Errorf("unsupported audit output tag %q", parsed.Tag)
	}
}

func verifyProbeSlots(probes []ParsedProbe, mask *NodeMask) error {
	for _, p := range probes {
		if _, _, ok := mask.LookupNode(p.NodeSlot); !ok {
			return fmt.Errorf("probe references unknown slot %q", p.NodeSlot)
		}
	}
	return nil
}

func verifyIssues(issues []ParsedIssue, snap *PageSnapshot, mask *NodeMask, stage ProvenanceStage, confidence float64, thresholds AuditThresholds) ([]AuditFinding, error) {
	findings := make([]AuditFinding, 0, len(issues))
	layoutHash := snap.LayoutHash()
	for _, iss := range issues {
		selector, err := resolveIssueSelector(iss, mask)
		if err != nil {
			return nil, err
		}
		claim, ok := groundClaimInGeometry(iss.RuleID, snap, selector, thresholds)
		if !ok {
			return nil, fmt.Errorf("issue %s contradicted by measured browser geometry", iss.RuleID)
		}
		nodeSlot := iss.NodeSlot
		if claim.selector != selector {
			nodeSlot = lookupSlotForSelector(mask, claim.selector)
		}
		findings = append(findings, AuditFinding{
			RuleID:         iss.RuleID,
			Severity:       iss.Severity,
			Route:          snap.Context.Path,
			Viewport:       snap.Viewport.Name,
			Scheme:         snap.Scheme,
			NodeSlot:       nodeSlot,
			Selector:       claim.selector,
			SourceFile:     snap.Context.SourceFile,
			Summary:        nonEmpty(iss.Reason, defaultSummaryForRule(iss.RuleID)),
			Evidence:       claim.evidence,
			Measured:       &claim.measured,
			FixHint:        claim.fixHint,
			Stage:          stage,
			Confidence:     confidence,
			LayoutHash:     layoutHash,
			ScreenshotPath: snap.ScreenshotPath,
		})
	}
	return findings, nil
}

func resolveIssueSelector(iss ParsedIssue, mask *NodeMask) (string, error) {
	if iss.NodeSlot == "" || iss.NodeSlot == "none" {
		return "", nil
	}
	node, _, ok := mask.LookupNode(iss.NodeSlot)
	if !ok {
		return "", fmt.Errorf("issue %s references unknown slot %q", iss.RuleID, iss.NodeSlot)
	}
	return node.Selector, nil
}

// groundedClaim is a claimed defect restated from what the browser measured.
type groundedClaim struct {
	selector string
	evidence string
	fixHint  string
	measured Measurement
}

type geometryGrounder func(snap *PageSnapshot, selector string, thresholds AuditThresholds) (groundedClaim, bool)

type countRuleGroundSpec struct {
	count      func(h HierarchyMeasurement) int
	mobileOnly bool
	fallback   string
	evFmt      string
	fixHint    string
}

var countRuleGrounders = map[string]countRuleGroundSpec{
	RuleOrphanControlWrap: {
		count:    func(h HierarchyMeasurement) int { return h.OrphanWrapCount },
		fallback: "toolbar",
		evFmt:    "%d inline input+action control pair(s) wrapped onto separate lines (node=%s)",
		fixHint:  "Set flex-wrap: nowrap with min-inline-size: 0 on text inputs inside inline search/tag rows so action buttons never drop onto an orphan line.",
	},
	RuleTouchTargetTooSmall: {
		count:      func(h HierarchyMeasurement) int { return h.TinyTouchTargetCount },
		mobileOnly: true,
		fallback:   "control",
		evFmt:      "%d interactive control(s) smaller than 36px on mobile touch viewport (first=%s)",
		fixHint:    "Ensure mobile touch controls have at least a 44x44px hit target (or 36px minimum compact target).",
	},
	RuleIOSInputZoom: {
		count:      func(h HierarchyMeasurement) int { return h.IOSZoomInputCount },
		mobileOnly: true,
		fallback:   "input",
		evFmt:      "%d input/select/textarea element(s) have font-size < 16px on mobile, triggering iOS Safari auto-zoom (first=%s)",
		fixHint:    "Keep text, select, and textarea controls at >= 16px font-size on coarse-pointer and mobile viewports.",
	},
	RuleCrushedTextColumn: {
		count:    func(h HierarchyMeasurement) int { return h.CrushedTextCount },
		fallback: "text",
		evFmt:    "%d text block/cell(s) are crushed into a narrow vertical column (<64px wide, height > 2.4x width; first=%s)",
		fixHint:  "Give the primary text column a flexible minimum width (e.g. cap adjacent auto tracks with fit-content(...) or wrap trailing buttons onto a second row on narrow viewports).",
	},
	RuleSqueezedInput: {
		count:    func(h HierarchyMeasurement) int { return h.SqueezedInputCount },
		fallback: "input",
		evFmt:    "%d horizontal toolbar text/search input(s) collapsed below 115px wide beside sibling buttons (first=%s)",
		fixHint:  "Set a readable minimum width (e.g. min-inline-size: min(100%, 9.5rem)) on toolbar search inputs so trailing action buttons wrap cleanly onto a second row.",
	},
	RuleTextTruncationClip: {
		count:    func(h HierarchyMeasurement) int { return h.TextClipCount },
		fallback: "element",
		evFmt:    "%d heading, breadcrumb, or detail value(s) are horizontally clipped under overflow:hidden (first=%s)",
		fixHint:  "Allow headings and detail values to wrap (overflow-wrap: anywhere) or give their grid/flex track sufficient room instead of clipping text.",
	},
	RuleHeaderWrapBloat: {
		count:    func(h HierarchyMeasurement) int { return h.HeaderWrapCount },
		fallback: "header",
		evFmt:    "%d top navigation/header control(s) wrapped onto multiple lines or stacked into >=3 rows (first=%s)",
		fixHint:  "Keep header nav links and CTAs white-space: nowrap, collapse top nav into a drawer below lg/md before links wrap, and keep narrow mobile utility bars to <=2 compact rows.",
	},
	RuleCardMediaMisaligned: {
		count:    func(h HierarchyMeasurement) int { return h.CardMediaStaggerCount },
		fallback: "card",
		evFmt:    "%d sibling card row(s) have cover/media images staggered vertically by >=14px due to uneven header/description line counts (first=%s)",
		fixHint:  "Place media first inside card bodies (above variable-length metadata) or keep sibling card headings/descriptions to equal line counts so cover art aligns on one horizontal baseline.",
	},
	RuleBrokenMedia: {
		count:    func(h HierarchyMeasurement) int { return h.BrokenMediaCount },
		fallback: "img",
		evFmt:    "%d visible <img> element(s) failed to load (naturalWidth === 0; first=%s)",
		fixHint:  "Verify static asset routes, embed static files via //go:embed so the binary is CWD-independent, and confirm every image URL returns HTTP 200 with a valid image payload.",
	},
	RuleFocusRingClipped: {
		count:    func(h HierarchyMeasurement) int { return h.FocusRingClipCount },
		fallback: "control",
		evFmt:    "%d focusable control(s) sit within <2px of an overflow-x:hidden/clip ancestor edge, shaving off focus rings (first=%s)",
		fixHint:  "Add at least 2–4px horizontal padding inside overflow-x:hidden/clip containers or remove unnecessary overflow clipping around focusable controls.",
	},
	RuleViewportDVHOverlay: {
		count:    func(h HierarchyMeasurement) int { return h.DVHOverlayCount },
		fallback: "overlay",
		evFmt:    "%d fixed/sticky full-viewport overlay(s) use 100dvh height, which bounces when mobile Safari toggles its address bar (first=%s)",
		fixHint:  "Anchor full-viewport overlays/drawers with `inset: 0` or `height: 100svh` / `100%` instead of `100dvh`.",
	},
	RuleErrorRecoveryWedge: {
		count:    func(h HierarchyMeasurement) int { return h.ErrorRecoveryWedgeCount },
		fallback: "form",
		evFmt:    "%d interactive form/RPC control(s) left the page wedged (disabled button or blocking overlay without error feedback) after a simulated HTTP 500 failure (first=%s)",
		fixHint:  "Clear loading overlays and re-enable submit controls in a finally block and display an accessible error alert when an RPC or form request returns 5xx.",
	},
}

var customGeometryGrounders = map[string]geometryGrounder{
	RuleHorizontalOverflow:  groundOverflow,
	RuleSidebarScrollOut:    groundSidebarScrollOut,
	RuleLayoutShiftFeedback: groundLayoutShiftFeedback,
	RuleFilterChromeBloat:   groundFilterChromeBloat,
	RuleBrokenHierarchy:     groundBrokenHierarchy,
	RuleElementOcclusion:    groundElementOcclusion,
	RuleDesktopTableClip:    groundDesktopTableClip,
}

func groundClaimInGeometry(ruleID string, snap *PageSnapshot, selector string, thresholds AuditThresholds) (groundedClaim, bool) {
	if fn, exists := customGeometryGrounders[ruleID]; exists {
		return fn(snap, selector, thresholds)
	}
	if spec, exists := countRuleGrounders[ruleID]; exists {
		if spec.mobileOnly && !snap.Viewport.Mobile {
			return groundedClaim{}, false
		}
		n := spec.count(snap.Hierarchy)
		if n <= 0 {
			return groundedClaim{}, false
		}
		return groundedClaim{
			selector: selector,
			evidence: fmt.Sprintf(spec.evFmt, n, nonEmpty(selector, spec.fallback)),
			fixHint:  spec.fixHint,
			measured: Measurement{Metric: "elements", Count: n},
		}, true
	}
	return groundedClaim{}, false
}

func resolveMeasuredSelector(snap *PageSnapshot, idx int, recorded string) string {
	if recorded != "" {
		return recorded
	}
	if idx >= 0 && idx < len(snap.Nodes) {
		return snap.Nodes[idx].Selector
	}
	return ""
}

func lookupSlotForSelector(mask *NodeMask, selector string) string {
	if mask == nil || selector == "" {
		return "none"
	}
	for i, n := range mask.Nodes {
		if n.Selector == selector {
			if slot, ok := mask.IndexToSlot[i]; ok {
				return slot
			}
		}
	}
	return "none"
}

func groundOverflow(snap *PageSnapshot, selector string, _ AuditThresholds) (groundedClaim, bool) {
	if snap.Overflow.OverflowPx <= 1 {
		return groundedClaim{}, false
	}
	sel := nonEmpty(resolveMeasuredSelector(snap, snap.Overflow.OffenderIdx, snap.Overflow.OffenderSel), selector)
	return groundedClaim{
		selector: sel,
		evidence: fmt.Sprintf("document overflows horizontally by %.0fpx (scrollWidth=%.0f > clientWidth=%.0f, offender=%s)",
			snap.Overflow.OverflowPx, snap.Overflow.DocScrollWidth, snap.Overflow.DocClientWidth, nonEmpty(sel, "document")),
		fixHint:  "Add min-inline-size: 0 on flex/grid children, minmax(0, 1fr) on grid tracks, or wrap wide tables/code in an explicit horizontal scroll container.",
		measured: Measurement{Metric: "overflow_px", Size: snap.Overflow.OverflowPx},
	}, true
}

func groundSidebarScrollOut(snap *PageSnapshot, selector string, _ AuditThresholds) (groundedClaim, bool) {
	if !snap.Sidebar.Present || !snap.Sidebar.ScrolledOutOfView {
		return groundedClaim{}, false
	}
	sel := nonEmpty(resolveMeasuredSelector(snap, snap.Sidebar.NodeIdx, snap.Sidebar.Selector), selector)
	return groundedClaim{
		selector: sel,
		evidence: fmt.Sprintf("sidebar (%s, position=%s) scrolled out of view after %.0fpx scroll (visible_ratio=%.2f, top=%.0f->%.0f)",
			nonEmpty(sel, "sidebar"), nonEmpty(snap.Sidebar.Position, "static"),
			snap.Sidebar.ScrollDeltaY, snap.Sidebar.VisibleRatioAfter, snap.Sidebar.InitialTop, snap.Sidebar.AfterScrollTop),
		fixHint:  "Make the dashboard sidebar position: sticky (with top: 0 and max-block-size: 100dvh; overflow-y: auto) or use a bounded shell with independent main scrolling.",
		measured: Measurement{Metric: "hidden_percent", Size: 100 * (1 - snap.Sidebar.VisibleRatioAfter)},
	}, true
}

func groundLayoutShiftFeedback(snap *PageSnapshot, selector string, _ AuditThresholds) (groundedClaim, bool) {
	var worst *ShiftMeasurement
	shifted := 0
	for i := range snap.Shifts {
		s := &snap.Shifts[i]
		if s.MaxShiftPx < 6 && s.CLSScore < 0.04 {
			continue
		}
		shifted++
		if worst == nil || s.MaxShiftPx > worst.MaxShiftPx {
			worst = s
		}
	}
	if worst == nil {
		return groundedClaim{}, false
	}
	sel := nonEmpty(resolveMeasuredSelector(snap, worst.ShiftedNodeIdx, worst.ShiftedSelector), selector)
	return groundedClaim{
		selector: sel,
		evidence: fmt.Sprintf("action=%s triggered layout shift of %.0fpx (CLS=%.3f) on %s (feedback_appeared=%t)",
			worst.ActionKind, worst.MaxShiftPx, worst.CLSScore, nonEmpty(sel, "element"), worst.FeedbackAppeared),
		fixHint:  "Reserve vertical space for validation/status feedback (e.g. ReserveError: true on ui.Form) or render feedback in a fixed-height slot/toast overlay so controls never jump.",
		measured: Measurement{Metric: "shift_px", Size: worst.MaxShiftPx, Count: shifted},
	}, true
}

func groundFilterChromeBloat(snap *PageSnapshot, selector string, thresholds AuditThresholds) (groundedClaim, bool) {
	h := snap.Hierarchy
	minFold := math.Min(0.28, thresholds.maxControlsFoldRatio())
	if h.ControlsFoldRatio < minFold && h.ControlBandsAbove < 3 {
		return groundedClaim{}, false
	}
	return groundedClaim{
		selector: selector,
		evidence: fmt.Sprintf("controls above primary content span %d vertical bands and consume %.0f%% of the viewport (%.0fpx of %.0fpx; primary content starts at y=%.0fpx)",
			h.ControlBandsAbove, h.ControlsFoldRatio*100, h.ControlsHeightPx, h.ViewportHeight, h.PrimaryContentTop),
		fixHint:  "Consolidate search, primary action, and filters into a single responsive toolbar row (e.g. ui.Toolbar / collapsible filter drawer) so primary content starts above the fold.",
		measured: Measurement{Metric: "fold_percent", Size: 100 * h.ControlsFoldRatio, Count: h.ControlBandsAbove},
	}, true
}

func groundBrokenHierarchy(snap *PageSnapshot, selector string, _ AuditThresholds) (groundedClaim, bool) {
	h := snap.Hierarchy
	if h.ControlBandsAbove < 2 && h.ControlsFoldRatio < 0.25 && h.OrphanWrapCount == 0 {
		return groundedClaim{}, false
	}
	return groundedClaim{
		selector: selector,
		evidence: fmt.Sprintf("fragmented control hierarchy: %d control rows above content (%.0f%% fold), orphan_wraps=%d, primary_y=%.0fpx",
			h.ControlBandsAbove, h.ControlsFoldRatio*100, h.OrphanWrapCount, h.PrimaryContentTop),
		fixHint:  "Align related search/action/filter controls on a shared horizontal baseline and keep the primary data region immediately visible.",
		measured: Measurement{Metric: "fold_percent", Size: 100 * h.ControlsFoldRatio, Count: h.ControlBandsAbove + h.OrphanWrapCount},
	}, true
}

func groundElementOcclusion(snap *PageSnapshot, selector string, _ AuditThresholds) (groundedClaim, bool) {
	if snap.Hierarchy.OcclusionCount <= 0 && snap.Hierarchy.OverlayCoverageRatio < 0.12 {
		return groundedClaim{}, false
	}
	if snap.Hierarchy.OverlayCoverageRatio >= 0.12 {
		return groundedClaim{
			selector: selector,
			evidence: fmt.Sprintf("open popover/overlay covers %.0f%% of <main> on initial page load before interaction (node=%s)",
				snap.Hierarchy.OverlayCoverageRatio*100, nonEmpty(selector, "overlay")),
			fixHint:  "Keep dropdowns, filter popovers, and menus closed on initial load and ensure navigation active-link sweeps do not open light-dismiss <details> popovers.",
			measured: Measurement{Metric: "overlay_percent", Size: 100 * snap.Hierarchy.OverlayCoverageRatio, Count: snap.Hierarchy.OcclusionCount},
		}, true
	}
	return groundedClaim{
		selector: selector,
		evidence: fmt.Sprintf("%d visible sibling element pair(s) overlap by >20%% area inside a card, header, or row (first=%s)",
			snap.Hierarchy.OcclusionCount, nonEmpty(selector, "element")),
		fixHint:  "Place card actions, headings, and body blocks in distinct non-overlapping grid tracks or flex rows so badges/buttons never paint over text.",
		measured: Measurement{Metric: "overlaps", Count: snap.Hierarchy.OcclusionCount},
	}, true
}

func groundDesktopTableClip(snap *PageSnapshot, selector string, thresholds AuditThresholds) (groundedClaim, bool) {
	if snap.Viewport.Width < thresholds.tableClipMinViewport() || snap.Hierarchy.DesktopTableClipPx < 24 || (!snap.Hierarchy.DesktopTableClipActs && snap.Hierarchy.DesktopTableClipPx < 180) {
		return groundedClaim{}, false
	}
	return groundedClaim{
		selector: selector,
		evidence: fmt.Sprintf("table overflows its scroll wrapper by %.0fpx on %s (actions_clipped=%t, node=%s)",
			snap.Hierarchy.DesktopTableClipPx, snap.Viewport.Name, snap.Hierarchy.DesktopTableClipActs, nonEmpty(selector, "table")),
		fixHint:  "Reduce column count, combine secondary metadata into two-line cells, or mark narrow columns with Fit: true / Truncate: true so row actions stay visible without horizontal scrolling.",
		measured: Measurement{Metric: "clipped_px", Size: snap.Hierarchy.DesktopTableClipPx},
	}, true
}

func defaultSummaryForRule(ruleID string) string {
	switch ruleID {
	case RuleHorizontalOverflow:
		return "Page overflows horizontally beyond the viewport"
	case RuleSidebarScrollOut:
		return "Dashboard sidebar scrolls out of view instead of staying sticky or independently scrollable"
	case RuleLayoutShiftFeedback:
		return "Page layout shifts unexpectedly when validation error or status feedback appears"
	case RuleFilterChromeBloat:
		return "Search, action, and filter controls stack vertically and consume too much of the page"
	case RuleBrokenHierarchy:
		return "Visual hierarchy between controls and primary content is fragmented"
	case RuleOrphanControlWrap:
		return "Inline input and action button wrap onto an orphan second line"
	case RuleTouchTargetTooSmall:
		return "Interactive touch target is too small on mobile"
	case RuleIOSInputZoom:
		return "Input font size below 16px triggers iOS Safari auto-zoom"
	case RuleCrushedTextColumn:
		return "Text column is crushed into an unreadable narrow vertical ribbon"
	case RuleElementOcclusion:
		return "Visible elements overlap or an initial overlay covers primary content"
	case RuleSqueezedInput:
		return "Toolbar search or text input is squeezed too narrow beside sibling controls"
	case RuleDesktopTableClip:
		return "Desktop table clips columns or row actions inside a horizontal scroll wrapper"
	case RuleTextTruncationClip:
		return "Heading, breadcrumb, or detail value is horizontally clipped"
	case RuleHeaderWrapBloat:
		return "Header navigation links wrap to multiple lines or mobile top bar stacks into 3+ rows"
	case RuleCardMediaMisaligned:
		return "Sibling card grid images stagger vertically out of alignment"
	case RuleBrokenMedia:
		return "Visible image failed to load (broken image asset)"
	case RuleFocusRingClipped:
		return "Focusable control's focus ring is clipped by an overflow-x:hidden/clip ancestor"
	case RuleViewportDVHOverlay:
		return "Fixed or sticky full-viewport overlay uses 100dvh, causing mobile Safari height bounce"
	case RuleErrorRecoveryWedge:
		return "Simulated HTTP 500 failure left the UI wedged without recovering controls or showing error feedback"
	default:
		return strings.ReplaceAll(ruleID, "_", " ")
	}
}
