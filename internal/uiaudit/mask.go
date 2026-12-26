package uiaudit

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// AuditPromptVersion identifies the canonical wire format shared across serving and training.
const AuditPromptVersion = "audit-prompt-v1"

// AuditOutputVersion identifies the strict 4-tag local neural output format.
const AuditOutputVersion = "audit-output-v1"

// SystemPrompt is the constant system instruction used for KV-cache prefix warmup.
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

// MaskLayoutSnapshot deterministically masks a PageSnapshot into audit-prompt-v1 text and a NodeMask.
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
	writeMaskHeader(&b, snap, mask)
	writeMaskTelemetry(&b, snap, mask)
	writeMaskShifts(&b, snap.Shifts, mask)
	writeMaskNodes(&b, snap.Nodes, selected)
	return strings.TrimRight(b.String(), "\n"), mask
}

func writeMaskHeader(b *strings.Builder, snap *PageSnapshot, mask *NodeMask) {
	pageKind := nonEmpty(snap.Context.PageKind, "custom")
	fmt.Fprintf(b, "ROUTE: %s kind=%s", mask.RouteSlot, pageKind)
	if snap.Context.EntityName != "" {
		b.WriteString(" entity=yes")
	}
	b.WriteByte('\n')
	fmt.Fprintf(b, "VIEWPORT: %s %dx%d mobile=%t scheme=%s\n",
		snap.Viewport.Name, snap.Viewport.Width, snap.Viewport.Height, snap.Viewport.Mobile, snap.Scheme)
}

func writeMaskTelemetry(b *strings.Builder, snap *PageSnapshot, mask *NodeMask) {
	fmt.Fprintf(b, "OVERFLOW: doc_px=%.0f offender=%s\n",
		math.Round(snap.Overflow.OverflowPx), lookupFirstSlot(mask, snap.Overflow.OffenderIdx))

	if snap.Sidebar.Present {
		fmt.Fprintf(b, "SIDEBAR: node=%s pos=%s scroll_dy=%.0f vis_after=%.2f lost=%t indep=%t\n",
			lookupFirstSlot(mask, snap.Sidebar.NodeIdx), nonEmpty(snap.Sidebar.Position, "static"), snap.Sidebar.ScrollDeltaY,
			snap.Sidebar.VisibleRatioAfter, snap.Sidebar.ScrolledOutOfView, snap.Sidebar.IndependentScroller)
	} else {
		b.WriteString("SIDEBAR: none\n")
	}

	h := snap.Hierarchy
	fmt.Fprintf(b, "HIERARCHY: bands=%d fold=%.2f ctrl_h=%.0f primary=%s primary_y=%.0f filter=%s search=%d filters=%d forms=%d data=%t orphans=%d tiny_touch=%d ios_zoom=%d\n",
		h.ControlBandsAbove, h.ControlsFoldRatio, h.ControlsHeightPx,
		lookupFirstSlot(mask, h.PrimaryContentIdx), h.PrimaryContentTop,
		lookupFirstSlot(mask, h.FilterContainerIdx),
		h.SearchControlCount, h.FilterControlCount, h.FormControlCount,
		h.HasDataDisplay, h.OrphanWrapCount, h.TinyTouchTargetCount, h.IOSZoomInputCount,
	)

	fmt.Fprintf(b, "GEOMETRY: crushed=%d occlusions=%d overlay=%.2f squeezed_in=%d desk_clip=%.0f desk_clip_act=%t text_clip=%d\n",
		h.CrushedTextCount, h.OcclusionCount, h.OverlayCoverageRatio,
		h.SqueezedInputCount, math.Round(h.DesktopTableClipPx), h.DesktopTableClipActs, h.TextClipCount,
	)
}

func writeMaskShifts(b *strings.Builder, shifts []ShiftMeasurement, mask *NodeMask) {
	if len(shifts) == 0 {
		b.WriteString("SHIFT: none\n")
		return
	}
	for _, sh := range shifts {
		fmt.Fprintf(b, "SHIFT: action=%s trigger=%s shifted=%s cls=%.3f max_px=%.0f feedback=%t\n",
			sh.ActionKind, lookupFirstSlot(mask, sh.TriggerNodeIdx), lookupFirstSlot(mask, sh.ShiftedNodeIdx),
			sh.CLSScore, sh.MaxShiftPx, sh.FeedbackAppeared)
	}
}

func writeMaskNodes(b *strings.Builder, nodes []LayoutNode, selected []int) {
	b.WriteString("NODES:\n")
	for slotNum, idx := range selected {
		n := nodes[idx]
		fmt.Fprintf(b, "  $NODE%d tag=%s kind=%s box=%.0f,%.0f,%.0f,%.0f",
			slotNum, n.Tag, nonEmpty(n.Kind, n.Tag),
			math.Round(n.Rect.X), math.Round(n.Rect.Y), math.Round(n.Rect.Width), math.Round(n.Rect.Height))
		if n.Position != "" && n.Position != "static" {
			fmt.Fprintf(b, " pos=%s", n.Position)
		}
		if n.InScrollStrip {
			b.WriteString(" scroll_strip=true")
		}
		if n.FontSize > 0 && isFormFieldTag(n.Tag) {
			fmt.Fprintf(b, " font=%.0f", n.FontSize)
		}
		b.WriteByte('\n')
	}
}

func isFormFieldTag(tag string) bool {
	return tag == "input" || tag == "select" || tag == "textarea"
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
	priority := scoreSalientNodePriorities(snap)
	indices := make([]int, len(snap.Nodes))
	for i := range snap.Nodes {
		indices[i] = i
	}
	sortIndicesByPriority(indices, priority, snap.Nodes)
	if len(indices) > maxNodes {
		indices = indices[:maxNodes]
	}
	sortIndicesByReadingOrder(indices, snap.Nodes)
	return indices
}

func scoreSalientNodePriorities(snap *PageSnapshot) map[int]int {
	priority := make(map[int]int)
	bump := func(idx, score int) {
		if idx >= 0 && idx < len(snap.Nodes) && score > priority[idx] {
			priority[idx] = score
		}
	}
	bumpHierarchyPriorities(snap, bump)
	for _, sh := range snap.Shifts {
		bump(sh.TriggerNodeIdx, 92)
		bump(sh.ShiftedNodeIdx, 94)
	}
	for i, n := range snap.Nodes {
		bump(i, baseKindPriority(n.Kind))
	}
	return priority
}

func bumpHierarchyPriorities(snap *PageSnapshot, bump func(idx, score int)) {
	h := snap.Hierarchy
	bump(snap.Overflow.OffenderIdx, 100)
	bumpIf(h.CrushedTextCount > 0, h.FirstCrushedTextIdx, 97, bump)
	bumpIf(h.OcclusionCount > 0 || h.OverlayCoverageRatio >= 0.12, h.FirstOcclusionIdx, 96, bump)
	bump(snap.Sidebar.NodeIdx, 95)
	bump(h.PrimaryContentIdx, 90)
	bump(h.FilterContainerIdx, 88)
	bumpIf(h.SqueezedInputCount > 0, h.FirstSqueezedInputIdx, 87, bump)
	bump(h.FirstOrphanIdx, 86)
	bumpIf(h.DesktopTableClipPx >= 24, h.DesktopTableClipIdx, 85, bump)
	bump(h.FirstTinyTargetIdx, 84)
	bump(h.FirstIOSZoomIdx, 82)
	bumpIf(h.TextClipCount > 0, h.FirstTextClipIdx, 80, bump)
}

func bumpIf(cond bool, idx, score int, bump func(idx, score int)) {
	if cond {
		bump(idx, score)
	}
}

func baseKindPriority(kind string) int {
	switch kind {
	case "sidebar", "main", "table", "list", "filter", "search":
		return 70
	case "header", "nav", "form", "banner":
		return 60
	case "button", "input", "select":
		return 45
	default:
		return 20
	}
}

func sortIndicesByPriority(indices []int, priority map[int]int, nodes []LayoutNode) {
	sort.SliceStable(indices, func(a, b int) bool {
		pa, pb := priority[indices[a]], priority[indices[b]]
		if pa != pb {
			return pa > pb
		}
		na, nb := nodes[indices[a]], nodes[indices[b]]
		if na.Rect.Y != nb.Rect.Y {
			return na.Rect.Y < nb.Rect.Y
		}
		return na.Rect.X < nb.Rect.X
	})
}

func sortIndicesByReadingOrder(indices []int, nodes []LayoutNode) {
	sort.SliceStable(indices, func(a, b int) bool {
		na, nb := nodes[indices[a]], nodes[indices[b]]
		if math.Abs(na.Rect.Y-nb.Rect.Y) > 4 {
			return na.Rect.Y < nb.Rect.Y
		}
		if na.Rect.X != nb.Rect.X {
			return na.Rect.X < nb.Rect.X
		}
		return indices[a] < indices[b]
	})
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
	Op       string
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

// ParseAuditOutput parses strict audit-output-v1 responses (PASS, ISSUE, PROBE, ESCALATE).
func ParseAuditOutput(raw string) (ParsedAuditOutput, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ParsedAuditOutput{}, fmt.Errorf("empty audit output")
	}
	lines := strings.Split(text, "\n")
	head := strings.TrimSpace(lines[0])

	switch {
	case strings.HasPrefix(head, "PASS:"):
		return parsePassOutput(head, lines[1:])
	case strings.HasPrefix(head, "ESCALATE:"):
		return parseEscalateOutput(head, lines[1:])
	case strings.HasPrefix(head, "ISSUE:"):
		issues, err := parseAuditBlock(head, "ISSUE:", "ISSUE:", "ISSUE block contained no issue lines", lines[1:], parseIssueLine)
		if err != nil {
			return ParsedAuditOutput{}, err
		}
		return ParsedAuditOutput{Tag: TagIssue, Issues: issues}, nil
	case strings.HasPrefix(head, "PROBE:"):
		probes, err := parseAuditBlock(head, "PROBE:", "", "PROBE block contained no action lines", lines[1:], parseProbeLine)
		if err != nil {
			return ParsedAuditOutput{}, err
		}
		return ParsedAuditOutput{Tag: TagProbe, Probes: probes}, nil
	default:
		return ParsedAuditOutput{}, fmt.Errorf("unexpected audit-output-v1 header %q", head)
	}
}

func parsePassOutput(head string, rest []string) (ParsedAuditOutput, error) {
	for _, ln := range rest {
		if trimmed := strings.TrimSpace(ln); trimmed != "" {
			return ParsedAuditOutput{}, fmt.Errorf("unexpected trailing content after PASS header: %q", trimmed)
		}
	}
	return ParsedAuditOutput{
		Tag:    TagPass,
		Reason: strings.TrimSpace(strings.TrimPrefix(head, "PASS:")),
	}, nil
}

func parseEscalateOutput(head string, rest []string) (ParsedAuditOutput, error) {
	reason := strings.TrimSpace(strings.TrimPrefix(head, "ESCALATE:"))
	if reason == "" && len(rest) > 0 {
		reason = strings.TrimSpace(rest[0])
	}
	if reason == "" {
		return ParsedAuditOutput{}, fmt.Errorf("ESCALATE requires a reason")
	}
	return ParsedAuditOutput{Tag: TagEscalate, Reason: reason}, nil
}

func parseAuditBlock[T any](head, prefix, stripPrefix, emptyErr string, rest []string, parse func(string) (T, error)) ([]T, error) {
	var out []T
	for _, ln := range collectBlockLines(strings.TrimPrefix(head, prefix), rest, stripPrefix) {
		item, err := parse(ln)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s", emptyErr)
	}
	return out, nil
}

func collectBlockLines(inline string, rest []string, stripPrefix string) []string {
	var out []string
	if s := strings.TrimSpace(inline); s != "" {
		out = append(out, s)
	}
	for _, ln := range rest {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		if stripPrefix != "" {
			ln = strings.TrimSpace(strings.TrimPrefix(ln, stripPrefix))
		}
		out = append(out, ln)
	}
	return out
}

func parseIssueLine(line string) (ParsedIssue, error) {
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
