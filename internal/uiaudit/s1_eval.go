package uiaudit

import (
	"context"
	"fmt"
	"math"
	"time"
)

// NeuralAuditResult is the raw output from a local GGUF model or Tier 2 BYO-LLM.
type NeuralAuditResult struct {
	RawText    string
	Confidence float64
	ModelName  string
	LatencyMs  int64
}

// NeuralAuditor is implemented by the lazy-loaded GGUF engine and BYO-LLM adapters.
type NeuralAuditor interface {
	AuditLayout(ctx context.Context, prompt string, snap *PageSnapshot) (NeuralAuditResult, error)
}

// LocalS1Result is the calibrated output of the built-in System One engine.
type LocalS1Result struct {
	Parsed        ParsedAuditOutput
	Confidence    float64
	Probabilities map[string]float64
	Trace         AuditTrace
}

// NeedsS1Judgment reports whether a snapshot has borderline ambiguity not settled by Tier 0.
func NeedsS1Judgment(snap *PageSnapshot, tier0Findings []AuditFinding) bool {
	if snap == nil {
		return false
	}
	return hasBorderlineHierarchy(snap, tier0Findings) ||
		hasBorderlineSidebar(snap, tier0Findings) ||
		hasBorderlineShift(snap, tier0Findings)
}

func hasFindingRule(findings []AuditFinding, rule string) bool {
	for _, f := range findings {
		if f.RuleID == rule {
			return true
		}
	}
	return false
}

func hasBorderlineHierarchy(snap *PageSnapshot, tier0 []AuditFinding) bool {
	h := snap.Hierarchy
	if snap.Context.PageKind == "form" && h.SearchControlCount == 0 && h.FilterControlCount == 0 {
		return false
	}
	if hasFindingRule(tier0, RuleFilterChromeBloat) || hasFindingRule(tier0, RuleBrokenHierarchy) {
		return false
	}
	return h.ControlBandsAbove >= 3 || h.ControlsFoldRatio >= 0.24 || h.OrphanWrapCount > 0
}

func hasBorderlineSidebar(snap *PageSnapshot, tier0 []AuditFinding) bool {
	if hasFindingRule(tier0, RuleSidebarScrollOut) {
		return false
	}
	return snap.Sidebar.Present && snap.Sidebar.ScrollDeltaY > 0 && snap.Sidebar.VisibleRatioAfter < 0.75
}

func hasBorderlineShift(snap *PageSnapshot, tier0 []AuditFinding) bool {
	if hasFindingRule(tier0, RuleLayoutShiftFeedback) {
		return false
	}
	for _, sh := range snap.Shifts {
		if sh.MaxShiftPx >= 4 || sh.CLSScore >= 0.02 {
			return true
		}
	}
	return false
}

// EvaluateLocalS1 computes calibrated zero-token System One layout decisions.
func EvaluateLocalS1(snap *PageSnapshot, mask *NodeMask) LocalS1Result {
	return evaluateLocalS1(snap, mask, nil)
}

func evaluateLocalS1(snap *PageSnapshot, mask *NodeMask, tier0Findings []AuditFinding) LocalS1Result {
	t0 := time.Now()
	if snap == nil {
		return emptySnapshotS1Result()
	}

	if !hasFindingRule(tier0Findings, RuleLayoutShiftFeedback) {
		if sh := findBorderlineShift(snap.Shifts); sh != nil {
			return buildShiftS1Result(sh, mask, t0)
		}
	}

	h := snap.Hierarchy
	pageKind := snap.Context.PageKind
	pIssue := sigmoid(scoreHierarchyLogit(h, pageKind))
	pPass := 1.0 - pIssue

	switch {
	case pIssue >= 0.72:
		return buildIssueS1Result(h, mask, pIssue, t0)
	case pIssue >= 0.42:
		return buildEscalateS1Result(h, pageKind, pIssue, pPass, t0)
	default:
		return buildPassS1Result(h, pPass, t0)
	}
}

func emptySnapshotS1Result() LocalS1Result {
	return LocalS1Result{
		Parsed:        ParsedAuditOutput{Tag: TagPass, Reason: "empty snapshot"},
		Confidence:    1.0,
		Probabilities: map[string]float64{"pass": 1.0, "issue": 0.0, "escalate": 0.0},
		Trace: AuditTrace{
			Stage:      StageCalibratedS1,
			Model:      "local:system-one",
			Decision:   "PASS",
			Confidence: 1.0,
		},
	}
}

func scoreHierarchyLogit(h HierarchyMeasurement, pageKind string) float64 {
	logit := -2.15 + bandLogitDelta(h.ControlBandsAbove) + foldLogitDelta(h.ControlsFoldRatio) + pageKindLogitDelta(pageKind)
	if h.HasDataDisplay {
		logit += 0.70
	}
	if h.OrphanWrapCount > 0 {
		logit += 1.25
	}
	if h.SearchControlCount > 0 && h.ControlBandsAbove >= 3 && h.PrimaryContentTop > h.ViewportHeight*0.48 {
		logit += 0.90
	}
	return logit
}

func bandLogitDelta(bands int) float64 {
	switch {
	case bands >= 4:
		return 2.40
	case bands == 3:
		return 1.65
	case bands == 2:
		return 0.55
	default:
		return 0
	}
}

func foldLogitDelta(fold float64) float64 {
	switch {
	case fold >= 0.45:
		return 2.50
	case fold >= 0.34:
		return 1.45
	case fold >= 0.25:
		return 0.55
	case fold < 0.16:
		return -1.10
	default:
		return 0
	}
}

func pageKindLogitDelta(pageKind string) float64 {
	switch pageKind {
	case "form":
		return -1.85
	case "entity_list", "dashboard":
		return 0.45
	case "docs":
		return -0.40
	default:
		return 0
	}
}

func findBorderlineShift(shifts []ShiftMeasurement) *ShiftMeasurement {
	for i := range shifts {
		sh := &shifts[i]
		if sh.MaxShiftPx >= 6 || sh.CLSScore >= 0.04 {
			return sh
		}
	}
	return nil
}

func lookupFirstSlot(mask *NodeMask, indices ...int) string {
	if mask == nil {
		return "none"
	}
	for _, idx := range indices {
		if s, ok := mask.IndexToSlot[idx]; ok {
			return s
		}
	}
	return "none"
}

func makeS1Result(parsed ParsedAuditOutput, decision, reason string, conf float64, probs map[string]float64, t0 time.Time) LocalS1Result {
	return LocalS1Result{
		Parsed:        parsed,
		Confidence:    conf,
		Probabilities: probs,
		Trace: AuditTrace{
			Stage:         StageCalibratedS1,
			Model:         "local:system-one",
			Decision:      decision,
			Confidence:    conf,
			Probabilities: probs,
			LatencyMs:     time.Since(t0).Milliseconds(),
			Reason:        reason,
		},
	}
}

func buildShiftS1Result(sh *ShiftMeasurement, mask *NodeMask, t0 time.Time) LocalS1Result {
	slot := lookupFirstSlot(mask, sh.ShiftedNodeIdx)
	conf := 0.86
	probs := map[string]float64{"issue": conf, "pass": 0.08, "escalate": 0.06}
	reason := fmt.Sprintf("feedback shift of %.0fpx (CLS %.3f) on %s", sh.MaxShiftPx, sh.CLSScore, sh.ActionKind)
	parsed := ParsedAuditOutput{
		Tag: TagIssue,
		Issues: []ParsedIssue{{
			RuleID:   RuleLayoutShiftFeedback,
			NodeSlot: slot,
			Severity: SeverityMedium,
			Reason:   reason,
		}},
	}
	return makeS1Result(parsed, "ISSUE", reason, conf, probs, t0)
}

func buildIssueS1Result(h HierarchyMeasurement, mask *NodeMask, pIssue float64, t0 time.Time) LocalS1Result {
	ruleID := RuleFilterChromeBloat
	if h.ControlsFoldRatio < 0.30 && h.ControlBandsAbove < 3 {
		ruleID = RuleBrokenHierarchy
	}
	sev := SeverityMedium
	if pIssue >= 0.88 || h.ControlsFoldRatio >= 0.45 {
		sev = SeverityHigh
	}
	conf := clampProb(pIssue)
	pEsc := clampProb((1.0 - conf) * 0.4)
	pP := clampProb(1.0 - conf - pEsc)
	probs := normalizeProbs(map[string]float64{"issue": conf, "pass": pP, "escalate": pEsc})
	reason := fmt.Sprintf("controls stack across %d rows (%.0f%% of viewport before content)", h.ControlBandsAbove, h.ControlsFoldRatio*100)
	parsed := ParsedAuditOutput{
		Tag: TagIssue,
		Issues: []ParsedIssue{{
			RuleID:   ruleID,
			NodeSlot: lookupFirstSlot(mask, h.FilterContainerIdx, h.FirstOrphanIdx),
			Severity: sev,
			Reason:   reason,
		}},
	}
	return makeS1Result(parsed, "ISSUE", reason, conf, probs, t0)
}

func buildEscalateS1Result(h HierarchyMeasurement, pageKind string, pIssue, pPass float64, t0 time.Time) LocalS1Result {
	pEsc := clampProb(0.50 + (0.15 - math.Abs(pIssue-0.57)))
	rem := 1.0 - pEsc
	probs := normalizeProbs(map[string]float64{
		"escalate": pEsc,
		"issue":    rem * pIssue,
		"pass":     rem * pPass,
	})
	reason := fmt.Sprintf("borderline control hierarchy (bands=%d fold=%.0f%% page_kind=%s p_issue=%.2f)",
		h.ControlBandsAbove, h.ControlsFoldRatio*100, nonEmpty(pageKind, "custom"), pIssue)
	return makeS1Result(ParsedAuditOutput{Tag: TagEscalate, Reason: reason}, "ESCALATE", reason, probs["escalate"], probs, t0)
}

func buildPassS1Result(h HierarchyMeasurement, pPass float64, t0 time.Time) LocalS1Result {
	conf := clampProb(pPass)
	pEsc := clampProb((1.0 - conf) * 0.35)
	pI := clampProb(1.0 - conf - pEsc)
	probs := normalizeProbs(map[string]float64{"pass": conf, "issue": pI, "escalate": pEsc})
	reason := fmt.Sprintf("compact hierarchy (bands=%d fold=%.0f%%)", h.ControlBandsAbove, h.ControlsFoldRatio*100)
	return makeS1Result(ParsedAuditOutput{Tag: TagPass, Reason: reason}, "PASS", reason, conf, probs, t0)
}

func sigmoid(x float64) float64 {
	if x >= 0 {
		z := math.Exp(-x)
		return 1.0 / (1.0 + z)
	}
	z := math.Exp(x)
	return z / (1.0 + z)
}

func clampProb(p float64) float64 {
	if p < 0.01 {
		return 0.01
	}
	if p > 0.99 {
		return 0.99
	}
	return p
}

func normalizeProbs(in map[string]float64) map[string]float64 {
	sum := 0.0
	for _, v := range in {
		if v > 0 {
			sum += v
		}
	}
	if sum <= 0 {
		return map[string]float64{"pass": 1.0, "issue": 0.0, "escalate": 0.0}
	}
	out := make(map[string]float64, len(in))
	for k, v := range in {
		if v < 0 {
			v = 0
		}
		out[k] = math.Round((v/sum)*1000) / 1000
	}
	return out
}
