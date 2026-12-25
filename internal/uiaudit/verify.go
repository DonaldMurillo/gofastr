package uiaudit

import (
	"fmt"
	"math"
	"strings"
)

// VerifyParsedOutput is the single deterministic verification gate shared by
// Pass 1, Pass 2 (GGUF), and Pass 3 (BYO-LLM).
//
// It enforces two hard invariants:
//  1. Every referenced $NODEk slot must exist in the live NodeMask (zero hallucinated selectors).
//  2. Every claimed rule ID must be consistent with measured browser geometry so a
//     model cannot invent an overflow, shift, sidebar loss, or filter bloat that
//     did not happen in Chromium.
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
		for _, p := range parsed.Probes {
			if _, _, ok := mask.LookupNode(p.NodeSlot); !ok {
				return nil, fmt.Errorf("probe references unknown slot %q", p.NodeSlot)
			}
		}
		return nil, nil
	case TagIssue:
		findings := make([]AuditFinding, 0, len(parsed.Issues))
		layoutHash := snap.LayoutHash()
		for _, iss := range parsed.Issues {
			selector := ""
			if iss.NodeSlot != "" && iss.NodeSlot != "none" {
				node, _, ok := mask.LookupNode(iss.NodeSlot)
				if !ok {
					return nil, fmt.Errorf("issue %s references unknown slot %q", iss.RuleID, iss.NodeSlot)
				}
				selector = node.Selector
			}
			evidence, fixHint, ok := groundClaimInGeometry(iss.RuleID, snap, selector, thresholds)
			if !ok {
				return nil, fmt.Errorf("issue %s contradicted by measured browser geometry", iss.RuleID)
			}
			summary := iss.Reason
			if summary == "" {
				summary = defaultSummaryForRule(iss.RuleID)
			}
			findings = append(findings, AuditFinding{
				RuleID:         iss.RuleID,
				Severity:       iss.Severity,
				Route:          snap.Context.Path,
				Viewport:       snap.Viewport.Name,
				Scheme:         snap.Scheme,
				NodeSlot:       iss.NodeSlot,
				Selector:       selector,
				SourceFile:     snap.Context.SourceFile,
				Summary:        summary,
				Evidence:       evidence,
				FixHint:        fixHint,
				Stage:          stage,
				Confidence:     confidence,
				LayoutHash:     layoutHash,
				ScreenshotPath: snap.ScreenshotPath,
			})
		}
		return findings, nil
	default:
		return nil, fmt.Errorf("unsupported audit output tag %q", parsed.Tag)
	}
}

func groundClaimInGeometry(ruleID string, snap *PageSnapshot, selector string, thresholds AuditThresholds) (evidence, fixHint string, ok bool) {
	switch ruleID {
	case RuleHorizontalOverflow:
		if snap.Overflow.OverflowPx <= 1 {
			return "", "", false
		}
		sel := nonEmpty(selector, snap.Overflow.OffenderSel)
		return fmt.Sprintf("document overflows horizontally by %.0fpx (scrollWidth=%.0f > clientWidth=%.0f, offender=%s)",
				snap.Overflow.OverflowPx, snap.Overflow.DocScrollWidth, snap.Overflow.DocClientWidth, nonEmpty(sel, "document")),
			"Add min-inline-size: 0 on flex/grid children, minmax(0, 1fr) on grid tracks, or wrap wide tables/code in an explicit horizontal scroll container.",
			true

	case RuleSidebarScrollOut:
		if !snap.Sidebar.Present || !snap.Sidebar.ScrolledOutOfView {
			return "", "", false
		}
		return fmt.Sprintf("sidebar (%s, position=%s) scrolled out of view after %.0fpx scroll (visible_ratio=%.2f, top=%.0f->%.0f)",
				nonEmpty(selector, snap.Sidebar.Selector), nonEmpty(snap.Sidebar.Position, "static"),
				snap.Sidebar.ScrollDeltaY, snap.Sidebar.VisibleRatioAfter, snap.Sidebar.InitialTop, snap.Sidebar.AfterScrollTop),
			"Make the dashboard sidebar position: sticky (with top: 0 and max-block-size: 100dvh; overflow-y: auto) or use a bounded shell with independent main scrolling.",
			true

	case RuleLayoutShiftFeedback:
		var worst *ShiftMeasurement
		for i := range snap.Shifts {
			s := &snap.Shifts[i]
			if s.MaxShiftPx >= 6 || s.CLSScore >= 0.04 {
				if worst == nil || s.MaxShiftPx > worst.MaxShiftPx {
					worst = s
				}
			}
		}
		if worst == nil {
			return "", "", false
		}
		return fmt.Sprintf("action=%s triggered layout shift of %.0fpx (CLS=%.3f) on %s (feedback_appeared=%t)",
				worst.ActionKind, worst.MaxShiftPx, worst.CLSScore, nonEmpty(selector, worst.ShiftedSelector), worst.FeedbackAppeared),
			"Reserve vertical space for validation/status feedback (e.g. ReserveError: true on ui.Form) or render feedback in a fixed-height slot/toast overlay so controls never jump.",
			true

	case RuleFilterChromeBloat:
		// Must have meaningful filter/search/control chrome above content.
		h := snap.Hierarchy
		minFold := math.Min(0.28, thresholds.maxControlsFoldRatio())
		if h.ControlsFoldRatio < minFold && h.ControlBandsAbove < 3 {
			return "", "", false
		}
		return fmt.Sprintf("controls above primary content span %d vertical bands and consume %.0f%% of the viewport (%.0fpx of %.0fpx; primary content starts at y=%.0fpx)",
				h.ControlBandsAbove, h.ControlsFoldRatio*100, h.ControlsHeightPx, h.ViewportHeight, h.PrimaryContentTop),
			"Consolidate search, primary action, and filters into a single responsive toolbar row (e.g. ui.Toolbar / collapsible filter drawer) so primary content starts above the fold.",
			true

	case RuleBrokenHierarchy:
		h := snap.Hierarchy
		if h.ControlBandsAbove < 2 && h.ControlsFoldRatio < 0.25 && h.OrphanWrapCount == 0 {
			return "", "", false
		}
		return fmt.Sprintf("fragmented control hierarchy: %d control rows above content (%.0f%% fold), orphan_wraps=%d, primary_y=%.0fpx",
				h.ControlBandsAbove, h.ControlsFoldRatio*100, h.OrphanWrapCount, h.PrimaryContentTop),
			"Align related search/action/filter controls on a shared horizontal baseline and keep the primary data region immediately visible.",
			true

	case RuleOrphanControlWrap:
		if snap.Hierarchy.OrphanWrapCount <= 0 {
			return "", "", false
		}
		return fmt.Sprintf("%d inline input+action control pair(s) wrapped onto separate lines (node=%s)",
				snap.Hierarchy.OrphanWrapCount, nonEmpty(selector, "toolbar")),
			"Set flex-wrap: nowrap with min-inline-size: 0 on text inputs inside inline search/tag rows so action buttons never drop onto an orphan line.",
			true

	case RuleTouchTargetTooSmall:
		if snap.Hierarchy.TinyTouchTargetCount <= 0 {
			return "", "", false
		}
		return fmt.Sprintf("%d interactive control(s) smaller than 36px on mobile touch viewport (first=%s)",
				snap.Hierarchy.TinyTouchTargetCount, nonEmpty(selector, "control")),
			"Ensure mobile touch controls have at least a 44x44px hit target (or 36px minimum compact target).",
			true

	case RuleIOSInputZoom:
		if snap.Hierarchy.IOSZoomInputCount <= 0 {
			return "", "", false
		}
		return fmt.Sprintf("%d input/select/textarea element(s) have font-size < 16px on mobile, triggering iOS Safari auto-zoom (first=%s)",
				snap.Hierarchy.IOSZoomInputCount, nonEmpty(selector, "input")),
			"Keep text, select, and textarea controls at >= 16px font-size under @media (pointer: coarse) and mobile viewports.",
			true

	case RuleCrushedTextColumn:
		if snap.Hierarchy.CrushedTextCount <= 0 {
			return "", "", false
		}
		return fmt.Sprintf("%d text block/cell(s) are crushed into a narrow vertical column (<64px wide, height > 2.4x width; first=%s)",
				snap.Hierarchy.CrushedTextCount, nonEmpty(selector, "text")),
			"Give the primary text column a flexible minimum width (e.g. cap adjacent auto tracks with fit-content(...) or wrap trailing buttons onto a second row on narrow viewports).",
			true

	case RuleElementOcclusion:
		if snap.Hierarchy.OcclusionCount <= 0 && snap.Hierarchy.OverlayCoverageRatio < 0.12 {
			return "", "", false
		}
		if snap.Hierarchy.OverlayCoverageRatio >= 0.12 {
			return fmt.Sprintf("open popover/overlay covers %.0f%% of <main> on initial page load before interaction (node=%s)",
					snap.Hierarchy.OverlayCoverageRatio*100, nonEmpty(selector, "overlay")),
				"Keep dropdowns, filter popovers, and menus closed on initial load and ensure navigation active-link sweeps do not open light-dismiss <details> popovers.",
				true
		}
		return fmt.Sprintf("%d visible sibling element pair(s) overlap by >20%% area inside a card, header, or row (first=%s)",
				snap.Hierarchy.OcclusionCount, nonEmpty(selector, "element")),
			"Place card actions, headings, and body blocks in distinct non-overlapping grid tracks or flex rows so badges/buttons never paint over text.",
			true

	case RuleSqueezedInput:
		if snap.Hierarchy.SqueezedInputCount <= 0 {
			return "", "", false
		}
		return fmt.Sprintf("%d horizontal toolbar text/search input(s) collapsed below 115px wide beside sibling buttons (first=%s)",
				snap.Hierarchy.SqueezedInputCount, nonEmpty(selector, "input")),
			"Set a readable minimum width (e.g. min-inline-size: min(100%, 9.5rem)) on toolbar search inputs so trailing action buttons wrap cleanly onto a second row.",
			true

	case RuleDesktopTableClip:
		if snap.Viewport.Width < thresholds.tableClipMinViewport() || snap.Hierarchy.DesktopTableClipPx < 24 || (!snap.Hierarchy.DesktopTableClipActs && snap.Hierarchy.DesktopTableClipPx < 180) {
			return "", "", false
		}
		return fmt.Sprintf("table overflows its scroll wrapper by %.0fpx on %s (actions_clipped=%t, node=%s)",
				snap.Hierarchy.DesktopTableClipPx, snap.Viewport.Name, snap.Hierarchy.DesktopTableClipActs, nonEmpty(selector, "table")),
			"Reduce column count, combine secondary metadata into two-line cells, or mark narrow columns with Fit: true / Truncate: true so row actions stay visible without horizontal scrolling.",
			true

	case RuleTextTruncationClip:
		if snap.Hierarchy.TextClipCount <= 0 {
			return "", "", false
		}
		return fmt.Sprintf("%d heading, breadcrumb, or detail value(s) are horizontally clipped under overflow:hidden (first=%s)",
				snap.Hierarchy.TextClipCount, nonEmpty(selector, "element")),
			"Allow headings and detail values to wrap (overflow-wrap: anywhere) or give their grid/flex track sufficient room instead of clipping text.",
			true

	case RuleHeaderWrapBloat:
		if snap.Hierarchy.HeaderWrapCount <= 0 {
			return "", "", false
		}
		return fmt.Sprintf("%d top navigation/header control(s) wrapped onto multiple lines or stacked into >=3 rows (first=%s)",
				snap.Hierarchy.HeaderWrapCount, nonEmpty(selector, "header")),
			"Keep header nav links and CTAs white-space: nowrap, collapse top nav into a drawer below lg/md before links wrap, and keep narrow mobile utility bars to <=2 compact rows.",
			true

	case RuleCardMediaMisaligned:
		if snap.Hierarchy.CardMediaStaggerCount <= 0 {
			return "", "", false
		}
		return fmt.Sprintf("%d sibling card row(s) have cover/media images staggered vertically by >=14px due to uneven header/description line counts (first=%s)",
				snap.Hierarchy.CardMediaStaggerCount, nonEmpty(selector, "card")),
			"Place media first inside card bodies (above variable-length metadata) or keep sibling card headings/descriptions to equal line counts so cover art aligns on one horizontal baseline.",
			true

	case RuleBrokenMedia:
		if snap.Hierarchy.BrokenMediaCount <= 0 {
			return "", "", false
		}
		return fmt.Sprintf("%d visible <img> element(s) failed to load (naturalWidth === 0; first=%s)",
				snap.Hierarchy.BrokenMediaCount, nonEmpty(selector, "img")),
			"Verify static asset routes, embed static files via //go:embed so the binary is CWD-independent, and confirm every image URL returns HTTP 200 with a valid image payload.",
			true

	default:
		return "", "", false
	}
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
	default:
		return strings.ReplaceAll(ruleID, "_", " ")
	}
}
