package codeaudit

import (
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

// ProvenanceStage records which tier settled a code audit finding.
type ProvenanceStage string

const (
	StageContractAST  ProvenanceStage = "contract_ast"
	StageCustomRule   ProvenanceStage = "custom_rule"
	StageCalibratedS1 ProvenanceStage = "calibrated_s1"
	StageNeuralGGUF   ProvenanceStage = "neural_gguf"
	StageBYOLLM       ProvenanceStage = "byo_llm"
)

// Lane separates blocking `gofastr verify` errors from optional `gofastr audit code`
// best-practice nudges. Rules move cleanly between lanes via gofastr.settings.yml.
type Lane string

const (
	LaneVerify Lane = "verify" // blocking error lane (fails CI)
	LaneAudit  Lane = "audit"  // optional best-practice & recipe nudge lane (advisory)
)

// CodeFinding is one verified contract error, hygiene issue, or recipe nudge.
type CodeFinding struct {
	RuleID     string          `json:"rule_id"`
	Lane       Lane            `json:"lane"`               // verify (blocking) | audit (advisory)
	Kind       string          `json:"kind"`               // security | hygiene | recipe | testing | style
	Advisory   bool            `json:"advisory,omitempty"` // true => audit best-practice lane (does not fail exit code)
	Severity   string          `json:"severity"`           // error | warn | info
	File       string          `json:"file"`
	Line       int             `json:"line,omitempty"`
	SymbolSlot string          `json:"symbol_slot,omitempty"`
	RecipeID   string          `json:"recipe_id,omitempty"`
	Summary    string          `json:"summary"`
	Evidence   string          `json:"evidence,omitempty"`
	FixHint    string          `json:"fix_hint"`
	LaneHint   string          `json:"lane_hint,omitempty"` // exact settings snippet to promote/demote between verify & audit
	Stage      ProvenanceStage `json:"stage"`
	Confidence float64         `json:"confidence"`
}

// CodeTrace records one decision step in the 3-tier code audit pipeline.
type CodeTrace struct {
	Stage      ProvenanceStage    `json:"stage"`
	Model      string             `json:"model,omitempty"`
	Decision   string             `json:"decision"`
	Confidence float64            `json:"confidence"`
	Probs      map[string]float64 `json:"probabilities,omitempty"`
	LatencyMs  int64              `json:"latency_ms"`
	Reason     string             `json:"reason,omitempty"`
}

// CodeEscalation records one genuinely borderline route or file flagged ESCALATE by Tier 1.
type CodeEscalation struct {
	Slot   string `json:"slot"`
	File   string `json:"file"`
	Line   int    `json:"line,omitempty"`
	Target string `json:"target"`
	Reason string `json:"reason"`
}

// CodeGraph is the complete IR produced by `gofastr audit code` and MCP `dev_verify`.
type CodeGraph struct {
	Root           string           `json:"root"`
	Usage          analyzers.Usage  `json:"usage"`
	VerifyFindings []CodeFinding    `json:"verify_findings"`          // blocking lane (gofastr verify errors)
	AuditFindings  []CodeFinding    `json:"audit_findings"`           // optional best practices & recipe nudges
	Escalations    []CodeEscalation `json:"escalations,omitempty"`    // borderline items needing visual/LLM review
	PromotedRules  []string         `json:"promoted_rules,omitempty"` // audit -> verify
	DemotedRules   []string         `json:"demoted_rules,omitempty"`  // verify -> audit
	Errors         []string         `json:"errors,omitempty"`         // contract analyzers that did not run, with the reason
	HygieneScore   float64          `json:"hygiene_score"`            // 0..100
	RecipeScore    float64          `json:"recipe_score"`             // 0..100
	Traces         []CodeTrace      `json:"traces,omitempty"`
	DurationMs     int64            `json:"duration_ms"`
}

// HasBlockingFailures reports whether any non-advisory VerifyFindings exist,
// or a contract analyzer did not run, which leaves its findings unknown.
func (g *CodeGraph) HasBlockingFailures() bool {
	if len(g.Errors) > 0 {
		return true
	}
	for _, f := range g.VerifyFindings {
		if !f.Advisory {
			return true
		}
	}
	return false
}
