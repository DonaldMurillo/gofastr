// Package uiaudit implements GoFastr's 3-tier UI/UX layout and interaction auditor:
//
//   - Tier 0 (Pass 1): Deterministic app introspection + real browser geometry and
//     interaction probes (horizontal overflow, layout shift on feedback, sidebar
//     scroll-out, visual hierarchy & wrap telemetry, touch targets, axe-core).
//   - Tier 1 (Pass 2): Optional lazy-loaded pure-Go GGUF local S1 neural auditor
//     consuming masked, canonical layout snapshots (`audit-prompt-v1`) and
//     emitting strict 4-tag outputs (`audit-output-v1`) verified by Go.
//   - Tier 2 (Pass 3): Zero-token calibrated local S1 evaluator (built-in, <1 ms,
//     zero downloads) plus optional BYO-LLM escalation for flagged/ambiguous pages.
package uiaudit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"time"
)

// AuditStatus records the settlement state of an AuditNode in the AuditGraph IR.
type AuditStatus string

const (
	AuditPass       AuditStatus = "pass"
	AuditFail       AuditStatus = "fail"
	AuditNeedsProbe AuditStatus = "needs_probe"
	AuditAmbiguous  AuditStatus = "ambiguous"
	AuditEscalate   AuditStatus = "escalate"
)

// ProvenanceStage records which tier settled a node or finding.
type ProvenanceStage string

const (
	StageGeometryInvariant ProvenanceStage = "geometry_invariant"
	StageCalibratedS1      ProvenanceStage = "calibrated_s1"
	StageNeuralGGUF        ProvenanceStage = "neural_gguf"
	StageBYOLLM            ProvenanceStage = "byo_llm"
	StageAxeCore           ProvenanceStage = "axe_core"
	StageCustomRule        ProvenanceStage = "custom_rule"
	StageTasteEngine       ProvenanceStage = "taste_engine"
	StageBYOLLMUnverified  ProvenanceStage = "byo_llm_unverified"
)

// Severity grades the operator impact of a finding.
type Severity string

const (
	SeverityHigh   Severity = "high"
	SeverityMedium Severity = "medium"
	SeverityLow    Severity = "low"
)

// Known canonical rule IDs emitted by Tier 0, Tier 1, and Tier 2.
const (
	RuleHorizontalOverflow  = "horizontal_overflow"
	RuleLayoutShiftFeedback = "layout_shift_on_feedback"
	RuleSidebarScrollOut    = "sidebar_scroll_out"
	RuleFilterChromeBloat   = "filter_chrome_bloat"
	RuleBrokenHierarchy     = "broken_visual_hierarchy"
	RuleOrphanControlWrap   = "orphan_control_wrap"
	RuleTouchTargetTooSmall = "touch_target_too_small"
	RuleIOSInputZoom        = "ios_input_zoom"
	RuleCrushedTextColumn   = "crushed_text_column"
	RuleElementOcclusion    = "element_occlusion"
	RuleSqueezedInput       = "squeezed_input_control"
	RuleDesktopTableClip    = "desktop_table_clip"
	RuleTextTruncationClip  = "text_truncation_clip"
	RuleHeaderWrapBloat     = "header_wrap_bloat"
	RuleCardMediaMisaligned = "card_media_misaligned"
	RuleBrokenMedia         = "broken_media"
	RuleFocusRingClipped    = "focus_ring_clipped"
	RuleViewportDVHOverlay  = "viewport_dvh_overlay"
	RuleErrorRecoveryWedge  = "error_recovery_wedge"
	RuleA11yViolation       = "a11y_violation"
	RuleUnreachablePage     = "unreachable_page"
)

// CanonicalRuleIDs returns all built-in geometry/UX rule IDs eligible for neural/LLM reporting.
func CanonicalRuleIDs() []string {
	return []string{
		RuleHorizontalOverflow,
		RuleLayoutShiftFeedback,
		RuleSidebarScrollOut,
		RuleFilterChromeBloat,
		RuleBrokenHierarchy,
		RuleOrphanControlWrap,
		RuleTouchTargetTooSmall,
		RuleIOSInputZoom,
		RuleCrushedTextColumn,
		RuleElementOcclusion,
		RuleSqueezedInput,
		RuleDesktopTableClip,
		RuleTextTruncationClip,
		RuleHeaderWrapBloat,
		RuleCardMediaMisaligned,
		RuleBrokenMedia,
		RuleFocusRingClipped,
		RuleViewportDVHOverlay,
		RuleErrorRecoveryWedge,
	}
}

// ValidRuleID reports whether id is a canonical audit rule identifier.
func ValidRuleID(id string) bool {
	switch id {
	case RuleHorizontalOverflow,
		RuleLayoutShiftFeedback,
		RuleSidebarScrollOut,
		RuleFilterChromeBloat,
		RuleBrokenHierarchy,
		RuleOrphanControlWrap,
		RuleTouchTargetTooSmall,
		RuleIOSInputZoom,
		RuleCrushedTextColumn,
		RuleElementOcclusion,
		RuleSqueezedInput,
		RuleDesktopTableClip,
		RuleTextTruncationClip,
		RuleHeaderWrapBloat,
		RuleCardMediaMisaligned,
		RuleBrokenMedia,
		RuleFocusRingClipped,
		RuleViewportDVHOverlay,
		RuleErrorRecoveryWedge,
		RuleA11yViolation,
		RuleUnreachablePage:
		return true
	default:
		return false
	}
}

// ViewportSpec defines one browser window configuration to probe.
type ViewportSpec struct {
	Name   string `json:"name"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Mobile bool   `json:"mobile"`
}

// DefaultViewports returns the standard desktop + tablet + phone + narrow-phone audit matrix.
func DefaultViewports() []ViewportSpec {
	return []ViewportSpec{
		{Name: "desktop", Width: 1280, Height: 900, Mobile: false},
		{Name: "tablet", Width: 768, Height: 1024, Mobile: true},
		{Name: "mobile", Width: 390, Height: 844, Mobile: true},
		{Name: "narrow", Width: 320, Height: 568, Mobile: true},
	}
}

// PageContext grounds a route with metadata discovered from GoFastr introspection.
type PageContext struct {
	Path       string        `json:"path"`
	Title      string        `json:"title,omitempty"`
	PageKind   string        `json:"page_kind,omitempty"` // dashboard | entity_list | entity_detail | form | docs | custom
	EntityName string        `json:"entity_name,omitempty"`
	SourceFile string        `json:"source_file,omitempty"`
	AuthScoped bool          `json:"auth_scoped,omitempty"`
	Schema     []FieldSchema `json:"schema,omitempty"`
	Layouts    []string      `json:"layouts,omitempty"`
}

// FieldSchema describes one entity field discovered via app_entities.
type FieldSchema struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required,omitempty"`
}

// DOMRect captures computed layout coordinates in CSS pixels.
type DOMRect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Right returns X + Width.
func (r DOMRect) Right() float64 { return r.X + r.Width }

// Bottom returns Y + Height.
func (r DOMRect) Bottom() float64 { return r.Y + r.Height }

// LayoutNode is one visible structural or interactive element captured from Chromium.
type LayoutNode struct {
	Selector      string  `json:"selector"`
	Tag           string  `json:"tag"`
	Role          string  `json:"role,omitempty"`
	Component     string  `json:"component,omitempty"` // data-cui-* or semantic role
	Kind          string  `json:"kind,omitempty"`      // sidebar|header|nav|main|search|filter|form|table|list|button|input|select|card|banner
	Label         string  `json:"label,omitempty"`
	Rect          DOMRect `json:"rect"`
	Position      string  `json:"position,omitempty"`   // static|relative|sticky|fixed|absolute
	OverflowX     string  `json:"overflow_x,omitempty"` // visible|hidden|auto|scroll|clip
	OverflowY     string  `json:"overflow_y,omitempty"`
	ScrollWidth   float64 `json:"scroll_width,omitempty"`
	ClientWidth   float64 `json:"client_width,omitempty"`
	FontSize      float64 `json:"font_size,omitempty"`
	InputType     string  `json:"input_type,omitempty"`
	Required      bool    `json:"required,omitempty"`
	InScrollStrip bool    `json:"in_scroll_strip,omitempty"`
	ParentIndex   int     `json:"parent_index"` // -1 if top-level
}

// OverflowMeasurement records horizontal scroll overflow telemetry.
type OverflowMeasurement struct {
	DocScrollWidth  float64 `json:"doc_scroll_width"`
	DocClientWidth  float64 `json:"doc_client_width"`
	OverflowPx      float64 `json:"overflow_px"`
	OffenderIdx     int     `json:"offender_idx"` // index into PageSnapshot.Nodes, or -1
	OffenderSel     string  `json:"offender_selector,omitempty"`
	OffenderRightPx float64 `json:"offender_right_px,omitempty"`
}

// SidebarMeasurement records sidebar stability after scrolling main content.
type SidebarMeasurement struct {
	Present             bool    `json:"present"`
	NodeIdx             int     `json:"node_idx"` // -1 if none
	Selector            string  `json:"selector,omitempty"`
	Position            string  `json:"position,omitempty"`
	ScrollDeltaY        float64 `json:"scroll_delta_y"`
	InitialTop          float64 `json:"initial_top"`
	InitialBottom       float64 `json:"initial_bottom"`
	AfterScrollTop      float64 `json:"after_scroll_top"`
	AfterScrollBottom   float64 `json:"after_scroll_bottom"`
	PageScrollHeight    float64 `json:"page_scroll_height"`
	VisibleRatioAfter   float64 `json:"visible_ratio_after"`
	ScrolledOutOfView   bool    `json:"scrolled_out_of_view"`
	IndependentScroller bool    `json:"independent_scroller"`
}

// ShiftMeasurement records unexpected layout shifts triggered by form/action feedback.
type ShiftMeasurement struct {
	ActionKind        string  `json:"action_kind"` // invalid_submit | valid_submit | toggle
	TriggerSelector   string  `json:"trigger_selector,omitempty"`
	TriggerNodeIdx    int     `json:"trigger_node_idx"`
	CLSScore          float64 `json:"cls_score"`
	MaxShiftPx        float64 `json:"max_shift_px"`
	ShiftedSelector   string  `json:"shifted_selector,omitempty"`
	ShiftedNodeIdx    int     `json:"shifted_node_idx"`
	FeedbackAppeared  bool    `json:"feedback_appeared"`
	FeedbackText      string  `json:"feedback_text,omitempty"`
	ShiftedElementTag string  `json:"shifted_element_tag,omitempty"`
}

// HierarchyMeasurement summarizes toolbar, search, filter, and fold-occupancy metrics.
type HierarchyMeasurement struct {
	ViewportHeight           float64 `json:"viewport_height"`
	HeaderHeight             float64 `json:"header_height"`
	ControlBandsAbove        int     `json:"control_bands_above_content"` // distinct vertical Y rows of search/button/filter controls before primary content
	ControlsHeightPx         float64 `json:"controls_height_px"`
	ControlsFoldRatio        float64 `json:"controls_fold_ratio"` // ControlsHeightPx / ViewportHeight
	PrimaryContentTop        float64 `json:"primary_content_top"`
	PrimaryContentIdx        int     `json:"primary_content_idx"` // -1 if none
	FilterContainerIdx       int     `json:"filter_container_idx"`
	OrphanWrapCount          int     `json:"orphan_wrap_count"`
	FirstOrphanIdx           int     `json:"first_orphan_idx"`
	SearchControlCount       int     `json:"search_control_count"`
	FilterControlCount       int     `json:"filter_control_count"`
	FormControlCount         int     `json:"form_control_count"`
	HasDataDisplay           bool    `json:"has_data_display"` // table / grid / list / cards
	ControlDensityAbove      float64 `json:"control_density_above"`
	TinyTouchTargetCount     int     `json:"tiny_touch_target_count"`
	FirstTinyTargetIdx       int     `json:"first_tiny_target_idx"`
	IOSZoomInputCount        int     `json:"ios_zoom_input_count"`
	FirstIOSZoomIdx          int     `json:"first_ios_zoom_idx"`
	CrushedTextCount         int     `json:"crushed_text_count,omitempty"`
	FirstCrushedTextIdx      int     `json:"first_crushed_text_idx,omitempty"` //gofastr:allow(wireomitempty) paired with CrushedTextCount and frozen ml/audit/benchmark.jsonl schema
	OcclusionCount           int     `json:"occlusion_count,omitempty"`
	FirstOcclusionIdx        int     `json:"first_occlusion_idx,omitempty"` //gofastr:allow(wireomitempty) paired with OcclusionCount and frozen ml/audit/benchmark.jsonl schema
	OverlayCoverageRatio     float64 `json:"overlay_coverage_ratio,omitempty"`
	SqueezedInputCount       int     `json:"squeezed_input_count,omitempty"`
	FirstSqueezedInputIdx    int     `json:"first_squeezed_input_idx,omitempty"` //gofastr:allow(wireomitempty) paired with SqueezedInputCount and frozen ml/audit/benchmark.jsonl schema
	DesktopTableClipPx       float64 `json:"desktop_table_clip_px,omitempty"`
	DesktopTableClipIdx      int     `json:"desktop_table_clip_idx,omitempty"` //gofastr:allow(wireomitempty) paired with DesktopTableClipPx and frozen ml/audit/benchmark.jsonl schema
	DesktopTableClipActs     bool    `json:"desktop_table_clip_actions,omitempty"`
	TextClipCount            int     `json:"text_clip_count,omitempty"`
	FirstTextClipIdx         int     `json:"first_text_clip_idx,omitempty"` //gofastr:allow(wireomitempty) paired with TextClipCount and frozen ml/audit/benchmark.jsonl schema
	HeaderWrapCount          int     `json:"header_wrap_count,omitempty"`
	FirstHeaderWrapIdx       int     `json:"first_header_wrap_idx,omitempty"` //gofastr:allow(wireomitempty) paired with HeaderWrapCount and frozen ml/audit/benchmark.jsonl schema
	CardMediaStaggerCount    int     `json:"card_media_stagger_count,omitempty"`
	FirstCardMediaStaggerIdx int     `json:"first_card_media_stagger_idx,omitempty"` //gofastr:allow(wireomitempty) paired with CardMediaStaggerCount and frozen ml/audit/benchmark.jsonl schema
	BrokenMediaCount         int     `json:"broken_media_count,omitempty"`
	FirstBrokenMediaIdx      int     `json:"first_broken_media_idx,omitempty"` //gofastr:allow(wireomitempty) paired with BrokenMediaCount and frozen ml/audit/benchmark.jsonl schema
	FocusRingClipCount       int     `json:"focus_ring_clip_count,omitempty"`
	FirstFocusRingClipIdx    int     `json:"first_focus_ring_clip_idx,omitempty"` //gofastr:allow(wireomitempty) paired with FocusRingClipCount and frozen ml/audit/benchmark.jsonl schema
	DVHOverlayCount          int     `json:"dvh_overlay_count,omitempty"`
	FirstDVHOverlayIdx       int     `json:"first_dvh_overlay_idx,omitempty"` //gofastr:allow(wireomitempty) paired with DVHOverlayCount and frozen ml/audit/benchmark.jsonl schema
	ErrorRecoveryWedgeCount  int     `json:"error_recovery_wedge_count,omitempty"`
	FirstErrorWedgeIdx       int     `json:"first_error_wedge_idx,omitempty"` //gofastr:allow(wireomitempty) paired with ErrorRecoveryWedgeCount and frozen ml/audit/benchmark.jsonl schema
}

// PageSnapshot is the deterministic geometry & interaction snapshot of one page × viewport × scheme.
type PageSnapshot struct {
	Context         PageContext                          `json:"context"`
	FinalURL        string                               `json:"final_url"`
	Status          int                                  `json:"status"`
	Viewport        ViewportSpec                         `json:"viewport"`
	Scheme          string                               `json:"scheme"`
	Nodes           []LayoutNode                         `json:"nodes"`
	Overflow        OverflowMeasurement                  `json:"overflow"`
	Sidebar         SidebarMeasurement                   `json:"sidebar"`
	Shifts          []ShiftMeasurement                   `json:"shifts,omitempty"`
	Hierarchy       HierarchyMeasurement                 `json:"hierarchy"`
	CustomSelectors map[string]CustomSelectorProbeResult `json:"custom_selectors,omitempty"`
	Taste           *TasteVector                         `json:"taste,omitempty"`
	PendingImages   int                                  `json:"pending_images,omitempty"`
	ScreenshotPath  string                               `json:"screenshot_path,omitempty"`
	ScreenshotPNG   []byte                               `json:"-"`
	CapturedAt      time.Time                            `json:"captured_at"`
}

// LayoutHash computes a deterministic structural hash for caching and baseline waivers.
func (s *PageSnapshot) LayoutHash() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%s|%dx%d|%s|%.0f|%d|%.2f|%t|",
		s.Context.Path, s.Context.PageKind, s.Viewport.Width, s.Viewport.Height, s.Scheme,
		s.Overflow.OverflowPx, s.Hierarchy.ControlBandsAbove, s.Hierarchy.ControlsFoldRatio, s.Sidebar.ScrolledOutOfView)
	for _, n := range s.Nodes {
		fmt.Fprintf(h, "%s|%s|%s|%.0f,%.0f,%.0f,%.0f;", n.Tag, n.Kind, n.Selector, n.Rect.X, n.Rect.Y, n.Rect.Width, n.Rect.Height)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// Measurement is how bad a measured defect is. A larger Size or Count is worse,
// so a baseline waiver can tell an accepted defect from one that has grown.
type Measurement struct {
	Metric string  `json:"metric"`          // what was measured, such as shift_px or min_width_px
	Size   float64 `json:"size,omitempty"`  // in the metric's unit; past the limit for a rule that has one
	Count  int     `json:"count,omitempty"` // elements with this defect
}

// AuditFinding is one verified, actionable UI/UX defect or advisory taste note.
type AuditFinding struct {
	RuleID         string          `json:"rule_id"`
	Kind           string          `json:"kind,omitempty"`     // defect (default) | taste
	Advisory       bool            `json:"advisory,omitempty"` // true => reported without failing CI exit code
	Severity       Severity        `json:"severity"`
	Route          string          `json:"route"`
	Viewport       string          `json:"viewport"`
	Scheme         string          `json:"scheme"`
	NodeSlot       string          `json:"node_slot,omitempty"`
	Selector       string          `json:"selector,omitempty"`
	SourceFile     string          `json:"source_file,omitempty"`
	Summary        string          `json:"summary"`
	Evidence       string          `json:"evidence"`
	Measured       *Measurement    `json:"measured,omitempty"`
	FixHint        string          `json:"fix_hint"`
	Stage          ProvenanceStage `json:"stage"`
	Confidence     float64         `json:"confidence"`
	LayoutHash     string          `json:"layout_hash,omitempty"`
	Waived         bool            `json:"waived,omitempty"`
	ScreenshotPath string          `json:"screenshot_path,omitempty"`
}

// AuditTrace records one decision step in the 3-tier pipeline for auditability and replay.
type AuditTrace struct {
	Stage         ProvenanceStage    `json:"stage"`
	Model         string             `json:"model,omitempty"`
	Decision      string             `json:"decision"`
	Confidence    float64            `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	LatencyMs     int64              `json:"latency_ms"`
	Reason        string             `json:"reason,omitempty"`
}

// AuditNode represents one audited (route × viewport × scheme) vertex in AuditGraph.
type AuditNode struct {
	ID            string           `json:"id"`
	Route         string           `json:"route"`
	Viewport      string           `json:"viewport"`
	Scheme        string           `json:"scheme"`
	Status        AuditStatus      `json:"status"`
	Stage         ProvenanceStage  `json:"stage"`
	Confidence    float64          `json:"confidence"`
	LayoutHash    string           `json:"layout_hash"`
	Findings      []AuditFinding   `json:"findings,omitempty"`
	Taste         *TasteAssessment `json:"taste,omitempty"`
	CritiqueNotes []CritiqueNote   `json:"critique_notes,omitempty"`
	Traces        []AuditTrace     `json:"traces,omitempty"`
	NotChecked    []NotChecked     `json:"not_checked,omitempty"`
	Prompt        string           `json:"-"`
	Snapshot      *PageSnapshot    `json:"-"`
}

// AuditEdge links state transitions or escalations inside AuditGraph.
type AuditEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
	Kind string `json:"kind"` // probe_transition | escalate_to_s1 | escalate_to_llm
}

// AuditGraph is the complete IR produced by one `gofastr audit ui` run.
type AuditGraph struct {
	BaseURL     string         `json:"base_url"`
	Discovery   string         `json:"discovery"` // mcp_introspection | sitemap | explicit
	Pages       []PageContext  `json:"pages"`
	Nodes       []AuditNode    `json:"nodes"`
	Edges       []AuditEdge    `json:"edges,omitempty"`
	Findings    []AuditFinding `json:"findings"`
	Unreachable []Unreachable  `json:"unreachable,omitempty"`
	NotChecked  []NotChecked   `json:"not_checked,omitempty"` // checks that ran on no page; each node lists its own
	Escalations int            `json:"escalations"`
	WaivedCount int            `json:"waived_count,omitempty"`
	DurationMs  int64          `json:"duration_ms"`
}

// Unreachable records a route that redirected or failed before probing.
type Unreachable struct {
	Route  string `json:"route"`
	Reason string `json:"reason"`
}

// NotChecked records a check that was asked for and did not run, so a run
// never reads as clean when it judged less than it was told to.
type NotChecked struct {
	Check    string `json:"check"` // a rule ID, or the step that failed
	Route    string `json:"route,omitempty"`
	Viewport string `json:"viewport,omitempty"`
	Scheme   string `json:"scheme,omitempty"`
	Reason   string `json:"reason"`
	Blocking bool   `json:"blocking,omitempty"` // true => the run fails
}

// AllNotChecked returns the run's unchecked items followed by each node's.
func (g *AuditGraph) AllNotChecked() []NotChecked {
	out := slices.Clone(g.NotChecked)
	for _, n := range g.Nodes {
		out = append(out, n.NotChecked...)
	}
	return out
}

// ActiveFindings returns all non-waived findings.
func (g *AuditGraph) ActiveFindings() []AuditFinding {
	out := make([]AuditFinding, 0, len(g.Findings))
	for _, f := range g.Findings {
		if !f.Waived {
			out = append(out, f)
		}
	}
	return out
}

// HasBlockingFailures reports whether the run found a blocking defect that is
// not waived, could not reach a page, could not run a blocking check, or
// checked no page at all.
func (g *AuditGraph) HasBlockingFailures() bool {
	if len(g.Nodes) == 0 || len(g.Unreachable) > 0 || slices.ContainsFunc(g.AllNotChecked(), func(n NotChecked) bool { return n.Blocking }) {
		return true
	}
	for _, f := range g.Findings {
		if !f.Waived && !f.Advisory {
			return true
		}
	}
	return false
}
