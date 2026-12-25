package uiaudit

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// AuditPromptVersion identifies the canonical wire format shared across Go serving,
// synthetic data generation, and Colab evaluation (single source of truth).
const AuditPromptVersion = "audit-prompt-v1"

// AuditOutputVersion identifies the strict 4-tag local neural output format.
const AuditOutputVersion = "audit-output-v1"

// SystemPrompt is the constant system instruction used for KV-cache prefix warmup
// during local GGUF inference and identical in Colab LoRA training.
const SystemPrompt = "Audit the masked GoFastr UI layout snapshot in audit-prompt-v1 and reply in strict audit-output-v1 format (PASS:, ISSUE:, PROBE:, or ESCALATE:) citing only provided $NODEk slots and measured metrics."

// NodeMask maps deterministic indexed slots ($NODE0, $ROUTE0) back to live DOM metadata.
type NodeMask struct {
	RouteSlot   string
	RouteValue  string
	SlotToIndex map[string]int
	IndexToSlot map[int]string
	Nodes       []LayoutNode
}

// LookupNode resolves a masked slot (e.g. "$NODE3") back to its live LayoutNode.
func (m *NodeMask) LookupNode(slot string) (LayoutNode, int, bool) {
	if m == nil {
		return LayoutNode{}, -1, false
	}
	idx, ok := m.SlotToIndex[slot]
	if !ok || idx < 0 || idx >= len(m.Nodes) {
		return LayoutNode{}, -1, false
	}
	return m.Nodes[idx], idx, true
}

// MaskLayoutSnapshot deterministically masks a PageSnapshot into a compact
// audit-prompt-v1 string and returns the unmasking table.
//
// Only structurally salient nodes (up to maxNodes=24, prioritizing offenders,
// sidebar, header, filter/search controls, forms, and primary content) are
// serialized so prompts stay within ~120-280 tokens for fast 360M CPU inference.
func MaskLayoutSnapshot(snap *PageSnapshot) (string, *NodeMask) {
	mask := &NodeMask{
		RouteSlot:   "$ROUTE0",
		RouteValue:  snap.Context.Path,
		SlotToIndex: make(map[string]int),
		IndexToSlot: make(map[int]string),
		Nodes:       snap.Nodes,
	}

	selected := selectSalientNodes(snap, 24)
	for slotNum, idx := range selected {
		slot := fmt.Sprintf("$NODE%d", slotNum)
		mask.SlotToIndex[slot] = idx
		mask.IndexToSlot[idx] = slot
	}

	var b strings.Builder
	pageKind := snap.Context.PageKind
	if pageKind == "" {
		pageKind = "custom"
	}
	fmt.Fprintf(&b, "ROUTE: %s kind=%s", mask.RouteSlot, pageKind)
	if snap.Context.EntityName != "" {
		fmt.Fprintf(&b, " entity=yes")
	}
	b.WriteByte('\n')

	fmt.Fprintf(&b, "VIEWPORT: %s %dx%d mobile=%t scheme=%s\n",
		snap.Viewport.Name, snap.Viewport.Width, snap.Viewport.Height, snap.Viewport.Mobile, snap.Scheme)

	// Overflow telemetry line
	offSlot := "none"
	if s, ok := mask.IndexToSlot[snap.Overflow.OffenderIdx]; ok {
		offSlot = s
	}
	fmt.Fprintf(&b, "OVERFLOW: doc_px=%.0f offender=%s\n", math.Round(snap.Overflow.OverflowPx), offSlot)

	// Sidebar telemetry line
	if snap.Sidebar.Present {
		sbSlot := "none"
		if s, ok := mask.IndexToSlot[snap.Sidebar.NodeIdx]; ok {
			sbSlot = s
		}
		fmt.Fprintf(&b, "SIDEBAR: node=%s pos=%s scroll_dy=%.0f vis_after=%.2f lost=%t indep=%t\n",
			sbSlot, nonEmpty(snap.Sidebar.Position, "static"), snap.Sidebar.ScrollDeltaY,
			snap.Sidebar.VisibleRatioAfter, snap.Sidebar.ScrolledOutOfView, snap.Sidebar.IndependentScroller)
	} else {
		b.WriteString("SIDEBAR: none\n")
	}

	// Hierarchy telemetry line
	primarySlot := "none"
	if s, ok := mask.IndexToSlot[snap.Hierarchy.PrimaryContentIdx]; ok {
		primarySlot = s
	}
	filterSlot := "none"
	if s, ok := mask.IndexToSlot[snap.Hierarchy.FilterContainerIdx]; ok {
		filterSlot = s
	}
	fmt.Fprintf(&b, "HIERARCHY: bands=%d fold=%.2f ctrl_h=%.0f primary=%s primary_y=%.0f filter=%s search=%d filters=%d forms=%d data=%t orphans=%d tiny_touch=%d ios_zoom=%d\n",
		snap.Hierarchy.ControlBandsAbove,
		snap.Hierarchy.ControlsFoldRatio,
		snap.Hierarchy.ControlsHeightPx,
		primarySlot,
		snap.Hierarchy.PrimaryContentTop,
		filterSlot,
		snap.Hierarchy.SearchControlCount,
		snap.Hierarchy.FilterControlCount,
		snap.Hierarchy.FormControlCount,
		snap.Hierarchy.HasDataDisplay,
		snap.Hierarchy.OrphanWrapCount,
		snap.Hierarchy.TinyTouchTargetCount,
		snap.Hierarchy.IOSZoomInputCount,
	)

	fmt.Fprintf(&b, "GEOMETRY: crushed=%d occlusions=%d overlay=%.2f squeezed_in=%d desk_clip=%.0f desk_clip_act=%t text_clip=%d\n",
		snap.Hierarchy.CrushedTextCount,
		snap.Hierarchy.OcclusionCount,
		snap.Hierarchy.OverlayCoverageRatio,
		snap.Hierarchy.SqueezedInputCount,
		math.Round(snap.Hierarchy.DesktopTableClipPx),
		snap.Hierarchy.DesktopTableClipActs,
		snap.Hierarchy.TextClipCount,
	)

	// Shift telemetry lines (sorted deterministically)
	if len(snap.Shifts) > 0 {
		for _, sh := range snap.Shifts {
			trigSlot := "none"
			if s, ok := mask.IndexToSlot[sh.TriggerNodeIdx]; ok {
				trigSlot = s
			}
			shSlot := "none"
			if s, ok := mask.IndexToSlot[sh.ShiftedNodeIdx]; ok {
				shSlot = s
			}
			fmt.Fprintf(&b, "SHIFT: action=%s trigger=%s shifted=%s cls=%.3f max_px=%.0f feedback=%t\n",
				sh.ActionKind, trigSlot, shSlot, sh.CLSScore, sh.MaxShiftPx, sh.FeedbackAppeared)
		}
	} else {
		b.WriteString("SHIFT: none\n")
	}

	// Masked structural layout nodes
	b.WriteString("NODES:\n")
	for slotNum, idx := range selected {
		n := snap.Nodes[idx]
		slot := fmt.Sprintf("$NODE%d", slotNum)
		kind := nonEmpty(n.Kind, n.Tag)
		fmt.Fprintf(&b, "  %s tag=%s kind=%s box=%.0f,%.0f,%.0f,%.0f",
			slot, n.Tag, kind,
			math.Round(n.Rect.X), math.Round(n.Rect.Y), math.Round(n.Rect.Width), math.Round(n.Rect.Height))
		if n.Position != "" && n.Position != "static" {
			fmt.Fprintf(&b, " pos=%s", n.Position)
		}
		if n.InScrollStrip {
			b.WriteString(" scroll_strip=true")
		}
		if n.FontSize > 0 && (n.Tag == "input" || n.Tag == "select" || n.Tag == "textarea") {
			fmt.Fprintf(&b, " font=%.0f", n.FontSize)
		}
		b.WriteByte('\n')
	}

	return strings.TrimRight(b.String(), "\n"), mask
}

// FormatAuditPrompt wraps MaskLayoutSnapshot and returns the canonical prompt text.
func FormatAuditPrompt(snap *PageSnapshot) string {
	prompt, _ := MaskLayoutSnapshot(snap)
	return prompt
}

func selectSalientNodes(snap *PageSnapshot, maxNodes int) []int {
	if len(snap.Nodes) == 0 {
		return nil
	}
	priority := make(map[int]int)
	bump := func(idx, score int) {
		if idx >= 0 && idx < len(snap.Nodes) && score > priority[idx] {
			priority[idx] = score
		}
	}
	bump(snap.Overflow.OffenderIdx, 100)
	if snap.Hierarchy.CrushedTextCount > 0 {
		bump(snap.Hierarchy.FirstCrushedTextIdx, 97)
	}
	if snap.Hierarchy.OcclusionCount > 0 || snap.Hierarchy.OverlayCoverageRatio >= 0.12 {
		bump(snap.Hierarchy.FirstOcclusionIdx, 96)
	}
	bump(snap.Sidebar.NodeIdx, 95)
	bump(snap.Hierarchy.PrimaryContentIdx, 90)
	bump(snap.Hierarchy.FilterContainerIdx, 88)
	if snap.Hierarchy.SqueezedInputCount > 0 {
		bump(snap.Hierarchy.FirstSqueezedInputIdx, 87)
	}
	bump(snap.Hierarchy.FirstOrphanIdx, 86)
	if snap.Hierarchy.DesktopTableClipPx >= 24 {
		bump(snap.Hierarchy.DesktopTableClipIdx, 85)
	}
	bump(snap.Hierarchy.FirstTinyTargetIdx, 84)
	bump(snap.Hierarchy.FirstIOSZoomIdx, 82)
	if snap.Hierarchy.TextClipCount > 0 {
		bump(snap.Hierarchy.FirstTextClipIdx, 80)
	}
	for _, sh := range snap.Shifts {
		bump(sh.TriggerNodeIdx, 92)
		bump(sh.ShiftedNodeIdx, 94)
	}
	for i, n := range snap.Nodes {
		switch n.Kind {
		case "sidebar", "main", "table", "list", "filter", "search":
			bump(i, 70)
		case "header", "nav", "form", "banner":
			bump(i, 60)
		case "button", "input", "select":
			bump(i, 45)
		default:
			bump(i, 20)
		}
	}

	indices := make([]int, len(snap.Nodes))
	for i := range snap.Nodes {
		indices[i] = i
	}
	sort.SliceStable(indices, func(a, b int) bool {
		pa, pb := priority[indices[a]], priority[indices[b]]
		if pa != pb {
			return pa > pb
		}
		na, nb := snap.Nodes[indices[a]], snap.Nodes[indices[b]]
		if na.Rect.Y != nb.Rect.Y {
			return na.Rect.Y < nb.Rect.Y
		}
		return na.Rect.X < nb.Rect.X
	})
	if len(indices) > maxNodes {
		indices = indices[:maxNodes]
	}
	// Re-sort selected slice in top-to-bottom reading order for stable prompt positions.
	sort.SliceStable(indices, func(a, b int) bool {
		na, nb := snap.Nodes[indices[a]], snap.Nodes[indices[b]]
		if math.Abs(na.Rect.Y-nb.Rect.Y) > 4 {
			return na.Rect.Y < nb.Rect.Y
		}
		if na.Rect.X != nb.Rect.X {
			return na.Rect.X < nb.Rect.X
		}
		return indices[a] < indices[b]
	})
	return indices
}

// OutputTag is the strict 4-tag protocol for audit-output-v1.
type OutputTag string

const (
	TagPass     OutputTag = "PASS"
	TagIssue    OutputTag = "ISSUE"
	TagProbe    OutputTag = "PROBE"
	TagEscalate OutputTag = "ESCALATE"
)

// ParsedIssue is one ISSUE line parsed from audit-output-v1.
type ParsedIssue struct {
	RuleID   string
	NodeSlot string
	Severity Severity
	Reason   string
}

// ParsedProbe is one constrained browser action emitted under PROBE:.
type ParsedProbe struct {
	Op       string // CLICK | FILL | SUBMIT | SCROLL | TOGGLE
	NodeSlot string
	Arg      string
}

// ParsedAuditOutput holds the structured parse result of a Tier 1 / Tier 2 output.
type ParsedAuditOutput struct {
	Tag    OutputTag
	Reason string
	Issues []ParsedIssue
	Probes []ParsedProbe
}

// ParseAuditOutput parses strict audit-output-v1 responses.
//
// Supported forms:
//
//	PASS: <reason>
//
//	ISSUE:
//	rule=<rule_id> node=<$NODEk|none> severity=<high|medium|low> reason=<short text>
//
//	PROBE:
//	<FILL|SUBMIT|CLICK|SCROLL|TOGGLE> <$NODEk> [arg]
//
//	ESCALATE: <reason>
func ParseAuditOutput(raw string) (ParsedAuditOutput, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ParsedAuditOutput{}, fmt.Errorf("empty audit output")
	}
	lines := strings.Split(text, "\n")
	head := strings.TrimSpace(lines[0])

	switch {
	case strings.HasPrefix(head, "PASS:"):
		return ParsedAuditOutput{
			Tag:    TagPass,
			Reason: strings.TrimSpace(strings.TrimPrefix(head, "PASS:")),
		}, nil

	case strings.HasPrefix(head, "ESCALATE:"):
		reason := strings.TrimSpace(strings.TrimPrefix(head, "ESCALATE:"))
		if reason == "" && len(lines) > 1 {
			reason = strings.TrimSpace(lines[1])
		}
		if reason == "" {
			return ParsedAuditOutput{}, fmt.Errorf("ESCALATE requires a reason")
		}
		return ParsedAuditOutput{
			Tag:    TagEscalate,
			Reason: reason,
		}, nil

	case strings.HasPrefix(head, "ISSUE:"):
		var issues []ParsedIssue
		inline := strings.TrimSpace(strings.TrimPrefix(head, "ISSUE:"))
		if inline != "" {
			iss, err := parseIssueLine(inline)
			if err != nil {
				return ParsedAuditOutput{}, err
			}
			issues = append(issues, iss)
		}
		for _, ln := range lines[1:] {
			ln = strings.TrimSpace(ln)
			if ln == "" {
				continue
			}
			ln = strings.TrimPrefix(ln, "ISSUE:")
			ln = strings.TrimSpace(ln)
			iss, err := parseIssueLine(ln)
			if err != nil {
				return ParsedAuditOutput{}, err
			}
			issues = append(issues, iss)
		}
		if len(issues) == 0 {
			return ParsedAuditOutput{}, fmt.Errorf("ISSUE block contained no issue lines")
		}
		return ParsedAuditOutput{Tag: TagIssue, Issues: issues}, nil

	case strings.HasPrefix(head, "PROBE:"):
		var probes []ParsedProbe
		inline := strings.TrimSpace(strings.TrimPrefix(head, "PROBE:"))
		if inline != "" {
			p, err := parseProbeLine(inline)
			if err != nil {
				return ParsedAuditOutput{}, err
			}
			probes = append(probes, p)
		}
		for _, ln := range lines[1:] {
			ln = strings.TrimSpace(ln)
			if ln == "" {
				continue
			}
			p, err := parseProbeLine(ln)
			if err != nil {
				return ParsedAuditOutput{}, err
			}
			probes = append(probes, p)
		}
		if len(probes) == 0 {
			return ParsedAuditOutput{}, fmt.Errorf("PROBE block contained no action lines")
		}
		return ParsedAuditOutput{Tag: TagProbe, Probes: probes}, nil

	default:
		return ParsedAuditOutput{}, fmt.Errorf("unexpected audit-output-v1 header %q", head)
	}
}

func parseIssueLine(line string) (ParsedIssue, error) {
	// Format: rule=<id> node=<$NODEk|none> severity=<high|medium|low> reason=<rest>
	var out ParsedIssue
	reasonIdx := strings.Index(line, "reason=")
	head := line
	if reasonIdx >= 0 {
		out.Reason = strings.TrimSpace(line[reasonIdx+len("reason="):])
		head = strings.TrimSpace(line[:reasonIdx])
	}
	for _, tok := range strings.Fields(head) {
		k, v, ok := strings.Cut(tok, "=")
		if !ok {
			continue
		}
		switch k {
		case "rule":
			out.RuleID = v
		case "node":
			out.NodeSlot = v
		case "severity":
			out.Severity = Severity(strings.ToLower(v))
		}
	}
	if !ValidRuleID(out.RuleID) {
		return ParsedIssue{}, fmt.Errorf("unknown rule id %q", out.RuleID)
	}
	if out.Severity == "" {
		out.Severity = SeverityMedium
	}
	switch out.Severity {
	case SeverityHigh, SeverityMedium, SeverityLow:
	default:
		return ParsedIssue{}, fmt.Errorf("invalid severity %q", out.Severity)
	}
	if out.NodeSlot == "" {
		out.NodeSlot = "none"
	}
	if out.NodeSlot != "none" && !isValidNodeSlotSyntax(out.NodeSlot) {
		return ParsedIssue{}, fmt.Errorf("invalid node slot %q", out.NodeSlot)
	}
	return out, nil
}

func parseProbeLine(line string) (ParsedProbe, error) {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return ParsedProbe{}, fmt.Errorf("probe line %q requires OP and $NODEk", line)
	}
	op := strings.ToUpper(fields[0])
	switch op {
	case "CLICK", "FILL", "SUBMIT", "SCROLL", "TOGGLE":
	default:
		return ParsedProbe{}, fmt.Errorf("unknown probe op %q", op)
	}
	slot := fields[1]
	if !isValidNodeSlotSyntax(slot) {
		return ParsedProbe{}, fmt.Errorf("invalid probe target slot %q", slot)
	}
	arg := ""
	if len(fields) > 2 {
		arg = strings.Join(fields[2:], " ")
	}
	return ParsedProbe{Op: op, NodeSlot: slot, Arg: arg}, nil
}

func isValidNodeSlotSyntax(s string) bool {
	if !strings.HasPrefix(s, "$NODE") {
		return false
	}
	_, err := strconv.Atoi(strings.TrimPrefix(s, "$NODE"))
	return err == nil
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}
