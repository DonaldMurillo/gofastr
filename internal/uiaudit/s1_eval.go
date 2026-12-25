package uiaudit

import (
	"context"
	"fmt"
	"math"
	"time"
)

// NeuralAuditResult is the raw output produced by a Pass 2 local GGUF model or Tier 2 BYO-LLM.
type NeuralAuditResult struct {
	RawText    string
	Confidence float64
	ModelName  string
	LatencyMs  int64
}

// NeuralAuditor is implemented by the lazy-loaded pure-Go GGUF engine (internal/auditgguf)
// and optional BYO-LLM adapters.
type NeuralAuditor interface {
	AuditLayout(ctx context.Context, prompt string, snap *PageSnapshot) (NeuralAuditResult, error)
}

// LocalS1Result is the calibrated output of the zero-token built-in System One engine.
type LocalS1Result struct {
	Parsed        ParsedAuditOutput
	Confidence    float64
	Probabilities map[string]float64 // keys: pass, issue, escalate (sum to 1.0)
	Trace         AuditTrace
}

// NeedsS1Judgment reports whether a snapshot has borderline visual hierarchy or
// structural ambiguity that Tier 0 hard invariants did not already settle.
func NeedsS1Judgment(snap *PageSnapshot, tier0Findings []AuditFinding) bool {
	if snap == nil {
		return false
	}
	alreadyFlagged := func(rule string) bool {
		for _, f := range tier0Findings {
			if f.RuleID == rule {
				return true
			}
		}
		return false
	}
	h := snap.Hierarchy
	// Borderline filter/control stacking or visual hierarchy complexity above content.
	// Skip dedicated form pages that have no search/filter controls (vertical fields are intentional).
	isDedicatedForm := snap.Context.PageKind == "form" && h.SearchControlCount == 0 && h.FilterControlCount == 0
	if !isDedicatedForm && !alreadyFlagged(RuleFilterChromeBloat) && !alreadyFlagged(RuleBrokenHierarchy) {
		if h.ControlBandsAbove >= 3 || h.ControlsFoldRatio >= 0.24 || h.OrphanWrapCount > 0 {
			return true
		}
	}
	// Borderline sidebar behavior (present and moved partially, or tall page without sticky).
	if !alreadyFlagged(RuleSidebarScrollOut) && snap.Sidebar.Present && snap.Sidebar.ScrollDeltaY > 0 && snap.Sidebar.VisibleRatioAfter < 0.75 {
		return true
	}
	// Borderline shift (4px..7px or CLS 0.02..0.049).
	if !alreadyFlagged(RuleLayoutShiftFeedback) {
		for _, sh := range snap.Shifts {
			if sh.MaxShiftPx >= 4 || sh.CLSScore >= 0.02 {
				return true
			}
		}
	}
	return false
}

// EvaluateLocalS1 is the built-in zero-token System One evaluator (<1 ms, 0 MB download).
// It computes calibrated probabilities over structured layout-hierarchy signals so
// `gofastr audit ui` works offline out of the box even without a downloaded GGUF file,
// and serves as the automatic calibrated fallback when a GGUF model is unavailable or OOV.
func EvaluateLocalS1(snap *PageSnapshot, mask *NodeMask) LocalS1Result {
	t0 := time.Now()
	if snap == nil {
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

	h := snap.Hierarchy
	pageKind := snap.Context.PageKind

	// Feature scoring for visual hierarchy / filter chrome bloat.
	// Positive logit pushes toward ISSUE; negative toward PASS.
	logit := -2.15

	// 1. Distinct vertical bands of search/button/filter controls above primary content.
	if h.ControlBandsAbove >= 4 {
		logit += 2.40
	} else if h.ControlBandsAbove == 3 {
		logit += 1.65
	} else if h.ControlBandsAbove == 2 {
		logit += 0.55
	}

	// 2. Fraction of the viewport height consumed by controls before primary content starts.
	if h.ControlsFoldRatio >= 0.45 {
		logit += 2.50
	} else if h.ControlsFoldRatio >= 0.34 {
		logit += 1.45
	} else if h.ControlsFoldRatio >= 0.25 {
		logit += 0.55
	} else if h.ControlsFoldRatio < 0.16 {
		logit -= 1.10
	}

	// 3. Primary data display presence (lists/dashboards should keep data visible above the fold;
	// dedicated form pages naturally have vertical form controls).
	if h.HasDataDisplay {
		logit += 0.70
	}
	switch pageKind {
	case "form":
		// Dedicated forms (login, signup, create, settings) intentionally stack controls vertically.
		logit -= 1.85
	case "entity_list", "dashboard":
		logit += 0.45
	case "docs":
		logit -= 0.40
	}

	// 4. Orphan wraps and fragmented search+filter separation.
	if h.OrphanWrapCount > 0 {
		logit += 1.25
	}
	if h.SearchControlCount > 0 && h.ControlBandsAbove >= 3 && h.PrimaryContentTop > h.ViewportHeight*0.48 {
		logit += 0.90
	}

	// 5. Borderline feedback shifts (6px..7.9px or CLS 0.04..0.049).
	var borderlineShift *ShiftMeasurement
	for i := range snap.Shifts {
		sh := &snap.Shifts[i]
		if sh.MaxShiftPx >= 6 || sh.CLSScore >= 0.04 {
			borderlineShift = sh
			break
		}
	}

	pIssue := sigmoid(logit)
	pPass := 1.0 - pIssue

	// Calibrated 3-way distribution (pass / issue / escalate) using entropy in the uncertain band.
	var parsed ParsedAuditOutput
	var decision string
	var reason string
	var conf float64
	probs := map[string]float64{}

	switch {
	case borderlineShift != nil:
		slot := "none"
		if mask != nil {
			if s, ok := mask.IndexToSlot[borderlineShift.ShiftedNodeIdx]; ok {
				slot = s
			}
		}
		conf = 0.86
		probs = map[string]float64{"issue": conf, "pass": 0.08, "escalate": 0.06}
		decision = "ISSUE"
		reason = fmt.Sprintf("feedback shift of %.0fpx (CLS %.3f) on %s", borderlineShift.MaxShiftPx, borderlineShift.CLSScore, borderlineShift.ActionKind)
		parsed = ParsedAuditOutput{
			Tag: TagIssue,
			Issues: []ParsedIssue{{
				RuleID:   RuleLayoutShiftFeedback,
				NodeSlot: slot,
				Severity: SeverityMedium,
				Reason:   reason,
			}},
		}

	case pIssue >= 0.72:
		ruleID := RuleFilterChromeBloat
		if h.ControlsFoldRatio < 0.30 && h.ControlBandsAbove < 3 {
			ruleID = RuleBrokenHierarchy
		}
		slot := "none"
		if mask != nil {
			if s, ok := mask.IndexToSlot[h.FilterContainerIdx]; ok {
				slot = s
			} else if s, ok := mask.IndexToSlot[h.FirstOrphanIdx]; ok {
				slot = s
			}
		}
		sev := SeverityMedium
		if pIssue >= 0.88 || h.ControlsFoldRatio >= 0.45 {
			sev = SeverityHigh
		}
		conf = clampProb(pIssue)
		pEsc := clampProb((1.0 - conf) * 0.4)
		pP := clampProb(1.0 - conf - pEsc)
		probs = normalizeProbs(map[string]float64{"issue": conf, "pass": pP, "escalate": pEsc})
		decision = "ISSUE"
		reason = fmt.Sprintf("controls stack across %d rows (%.0f%% of viewport before content)", h.ControlBandsAbove, h.ControlsFoldRatio*100)
		parsed = ParsedAuditOutput{
			Tag: TagIssue,
			Issues: []ParsedIssue{{
				RuleID:   ruleID,
				NodeSlot: slot,
				Severity: sev,
				Reason:   reason,
			}},
		}

	case pIssue >= 0.42 && pIssue < 0.72:
		// Honest uncertainty band: refuse to silently guess; mark ESCALATE for Tier 2/BYO-LLM.
		pEsc := 0.50 + (0.15 - math.Abs(pIssue-0.57))
		pEsc = clampProb(pEsc)
		rem := 1.0 - pEsc
		probs = normalizeProbs(map[string]float64{
			"escalate": pEsc,
			"issue":    rem * pIssue,
			"pass":     rem * pPass,
		})
		conf = probs["escalate"]
		decision = "ESCALATE"
		reason = fmt.Sprintf("borderline control hierarchy (bands=%d fold=%.0f%% page_kind=%s p_issue=%.2f)",
			h.ControlBandsAbove, h.ControlsFoldRatio*100, nonEmpty(pageKind, "custom"), pIssue)
		parsed = ParsedAuditOutput{
			Tag:    TagEscalate,
			Reason: reason,
		}

	default:
		conf = clampProb(pPass)
		pEsc := clampProb((1.0 - conf) * 0.35)
		pI := clampProb(1.0 - conf - pEsc)
		probs = normalizeProbs(map[string]float64{"pass": conf, "issue": pI, "escalate": pEsc})
		decision = "PASS"
		reason = fmt.Sprintf("compact hierarchy (bands=%d fold=%.0f%%)", h.ControlBandsAbove, h.ControlsFoldRatio*100)
		parsed = ParsedAuditOutput{
			Tag:    TagPass,
			Reason: reason,
		}
	}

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
