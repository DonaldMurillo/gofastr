package uiaudit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
)

// RunConfig configures one complete 3-tier `gofastr audit ui` execution.
type RunConfig struct {
	Introspection  IntrospectionOptions
	Viewports      []ViewportSpec
	Schemes        []string
	Email          string
	Password       string
	IncludeA11y    bool
	ProbeMutations bool
	ScreenshotDir  string
	// LocalNeural is an optional Pass 2 pure-Go GGUF auditor (lazy-loaded only when needed).
	LocalNeural NeuralAuditor
	// DisableS1 turns off Pass 2 + built-in calibrated S1 (Tier 0 geometry invariants only).
	DisableS1 bool
	// MinConfidence is the local neural acceptance threshold (default 0.85).
	MinConfidence float64
	// BYOLLM is an optional Tier 2 external LLM escalator invoked only on ESCALATE / low-confidence nodes.
	BYOLLM NeuralAuditor
	// BaselinePath optionally loads hash-pinned waivers.
	BaselinePath string
	// WriteBaselinePath optionally saves current findings as a new baseline lock.
	WriteBaselinePath string
	// RulesFile optionally loads a standalone custom UI rules YAML file.
	// When empty, Run auto-loads `ui_audit:` from gofastr.settings.yml if ProjectDir is set.
	RulesFile string
	// RuleSet optionally passes a pre-parsed declarative custom rule set directly.
	RuleSet *RuleSetConfig
	// CustomRules runs programmatic Go rules over every captured PageSnapshot.
	CustomRules []CustomRule
	// Thresholds optionally overrides built-in Tier 0 geometry thresholds.
	Thresholds AuditThresholds
	// DisableTaste skips Tier 0.5/1a/1b aesthetic telemetry and scoring.
	DisableTaste bool
	// TasteProfileSpec selects a built-in preset or YAML file path (default: project settings or default-product).
	TasteProfileSpec string
	// TasteProfile optionally passes a pre-resolved TasteProfile directly.
	TasteProfile *TasteProfile
	// TasteModel optionally overrides the embedded Bradley-Terry weights model.
	TasteModel *BradleyTerryModel
	// VisionEmbedder is an optional Tier 1b local/HTTP frozen vision embedding sidecar.
	VisionEmbedder VisionEmbedder
	// VisionProbe is an optional Tier 1b linear Bradley-Terry head over VisionEmbedder outputs.
	VisionProbe *VisionLinearProbe
}

// Run executes Discovery -> Tier 0 Probes -> Tier 0.5/1a Taste Engine -> Custom Rules -> Pass 2 GGUF / Pass 3 Calibrated S1 -> Tier 2 BYO-LLM.
func Run(ctx context.Context, cfg RunConfig) (*AuditGraph, error) {
	t0 := time.Now()
	if cfg.MinConfidence <= 0 {
		cfg.MinConfidence = 0.85
	}
	if len(cfg.Viewports) == 0 {
		cfg.Viewports = DefaultViewports()
	}
	if len(cfg.Schemes) == 0 {
		cfg.Schemes = []string{"light"}
	}
	if cfg.RuleSet == nil {
		if cfg.RulesFile != "" {
			rs, err := LoadRuleSetFile(cfg.RulesFile)
			if err != nil {
				return nil, err
			}
			cfg.RuleSet = rs
		} else if cfg.Introspection.ProjectDir != "" {
			rs, _, err := LoadRuleSetFromProject(cfg.Introspection.ProjectDir)
			if err != nil {
				return nil, err
			}
			cfg.RuleSet = rs
		}
	}
	if cfg.RuleSet != nil {
		if cfg.Thresholds.TableClipMinViewportPx == 0 {
			cfg.Thresholds.TableClipMinViewportPx = cfg.RuleSet.Thresholds.TableClipMinViewportPx
		}
		if cfg.Thresholds.MaxControlsFoldRatio == 0 {
			cfg.Thresholds.MaxControlsFoldRatio = cfg.RuleSet.Thresholds.MaxControlsFoldRatio
		}
	}
	if !cfg.DisableTaste && cfg.TasteProfile == nil {
		tp, _, err := ResolveTasteProfile(cfg.TasteProfileSpec, cfg.Introspection.ProjectDir, cfg.RuleSet)
		if err != nil {
			return nil, err
		}
		cfg.TasteProfile = tp
	}
	if !cfg.DisableTaste && cfg.TasteModel == nil && cfg.TasteProfile != nil && cfg.TasteProfile.CalibrationWeights != "" {
		if loaded, err := LoadBradleyTerryModel(cfg.TasteProfile.CalibrationWeights); err == nil {
			cfg.TasteModel = loaded
		}
	}

	disc, err := DiscoverApp(ctx, cfg.Introspection)
	if err != nil {
		return nil, err
	}

	var declRules []DeclarativeRule
	if cfg.RuleSet != nil {
		declRules = cfg.RuleSet.Rules
	}

	probeOpts := ProbeOptions{
		BaseURL:        disc.BaseURL,
		Viewports:      cfg.Viewports,
		Schemes:        cfg.Schemes,
		Email:          cfg.Email,
		Password:       cfg.Password,
		DevCookie:      disc.Cookie,
		IncludeA11y:    cfg.IncludeA11y,
		ProbeMutations: cfg.ProbeMutations,
		ScreenshotDir:  cfg.ScreenshotDir,
		CustomRules:    declRules,
		DisableTaste:   cfg.DisableTaste,
	}

	sess, err := NewProbeSession(ctx, probeOpts)
	if err != nil {
		return nil, err
	}
	defer sess.Close()

	graph := &AuditGraph{
		BaseURL:   disc.BaseURL,
		Discovery: disc.Source,
		Pages:     disc.Pages,
		Findings:  []AuditFinding{},
	}

	for _, pageCtx := range disc.Pages {
		routeStart := len(graph.Nodes)
		for _, vp := range cfg.Viewports {
			for _, scheme := range cfg.Schemes {
				snap, axeViols, err := sess.ProbePage(pageCtx, vp, scheme)
				if err != nil {
					if errors.Is(err, errSkipGuestRoute) {
						break
					}
					graph.Unreachable = append(graph.Unreachable, Unreachable{
						Route:  pageCtx.Path,
						Reason: err.Error(),
					})
					break
				}
				node := EvaluateSnapshot(ctx, snap, axeViols, cfg)
				graph.Nodes = append(graph.Nodes, node)
				graph.Findings = append(graph.Findings, node.Findings...)
				if node.Status == AuditEscalate {
					graph.Escalations++
				}
			}
		}

		// Tier 2 composite contact-sheet critic: invoked at most once per escalated route.
		if !cfg.DisableTaste && cfg.BYOLLM != nil {
			if critic, ok := cfg.BYOLLM.(TasteContactSheetCritic); ok {
				escalateIdx := -1
				for i := routeStart; i < len(graph.Nodes); i++ {
					if graph.Nodes[i].Taste != nil && graph.Nodes[i].Taste.Escalate {
						escalateIdx = i
						break
					}
				}
				if escalateIdx >= 0 {
					anchors := TasteAnchors{}
					if cfg.TasteProfile != nil {
						anchors = cfg.TasteProfile.Anchors
					}
					if sheetPNG, labels, serr := BuildRouteContactSheet(graph.Nodes[routeStart:], pageCtx.Path, anchors); serr == nil {
						target := &graph.Nodes[escalateIdx]
						_, mask := MaskLayoutSnapshot(target.Snapshot)
						vFindings, notes, trace, cerr := critic.AuditTasteContactSheet(ctx, sheetPNG, labels, cfg.TasteProfile, target.Snapshot, mask)
						target.Traces = append(target.Traces, trace)
						if cerr == nil {
							beforeLen := len(target.Findings)
							target.Findings = appendUniqueFindings(target.Findings, vFindings)
							if len(target.Findings) > beforeLen {
								graph.Findings = append(graph.Findings, target.Findings[beforeLen:]...)
							}
							target.CritiqueNotes = append(target.CritiqueNotes, notes...)
						}
					}
				}
			}
		}
	}

	if cfg.BaselinePath != "" {
		if b, err := LoadBaseline(cfg.BaselinePath); err == nil {
			ApplyBaseline(graph, b)
		} else {
			return nil, err
		}
	}
	if cfg.WriteBaselinePath != "" {
		if err := SaveBaseline(cfg.WriteBaselinePath, graph); err != nil {
			return nil, err
		}
	}

	graph.DurationMs = time.Since(t0).Milliseconds()
	return graph, nil
}

// EvaluateSnapshot runs the complete 3-tier pipeline over a single captured PageSnapshot.
// Exported so cmd/auditeval and tests can run identical settlement logic without a browser.
func EvaluateSnapshot(ctx context.Context, snap *PageSnapshot, axeViols []axetest.Violation, cfg RunConfig) AuditNode {
	if cfg.MinConfidence <= 0 {
		cfg.MinConfidence = 0.85
	}
	prompt, mask := MaskLayoutSnapshot(snap)
	hash := snap.LayoutHash()
	node := AuditNode{
		ID:         fmt.Sprintf("%s@%s:%s", snap.Context.Path, snap.Viewport.Name, snap.Scheme),
		Route:      snap.Context.Path,
		Viewport:   snap.Viewport.Name,
		Scheme:     snap.Scheme,
		Status:     AuditPass,
		Stage:      StageGeometryInvariant,
		Confidence: 1.0,
		LayoutHash: hash,
		Prompt:     prompt,
		Snapshot:   snap,
	}

	// Tier 0: deterministic browser-geometry invariants (0.0s, 0 MB model RAM).
	t0 := time.Now()
	tier0Findings := EvaluateTier0InvariantsWithConfig(snap, mask, cfg.Thresholds)
	node.Findings = append(node.Findings, tier0Findings...)
	node.Traces = append(node.Traces, AuditTrace{
		Stage:      StageGeometryInvariant,
		Model:      "tier0:geometry",
		Decision:   tier0Decision(len(tier0Findings)),
		Confidence: 0.99,
		LatencyMs:  time.Since(t0).Milliseconds(),
		Reason:     fmt.Sprintf("%d deterministic geometry invariant finding(s)", len(tier0Findings)),
	})

	// Tier 0.5 / Tier 1a / Tier 1b: non-blocking advisory taste engine.
	if !cfg.DisableTaste && snap.Taste != nil {
		tTaste := time.Now()
		tp := cfg.TasteProfile
		if tp == nil && cfg.RuleSet != nil && cfg.RuleSet.Taste != nil {
			tp = cfg.RuleSet.Taste
		}
		if tp == nil {
			tp, _ = BuiltinTasteProfile("default-product")
		}
		assessment, tasteFindings := EvaluateTasteProfile(snap, mask, tp, cfg.TasteModel)
		if assessment != nil && cfg.VisionEmbedder != nil && cfg.VisionProbe != nil && len(snap.ScreenshotPNG) > 0 {
			if emb, verr := cfg.VisionEmbedder.EmbedImage(ctx, snap.ScreenshotPNG); verr == nil {
				if vScore, serr := cfg.VisionProbe.Score(emb, snap.Scheme); serr == nil {
					FuseTasteAndVision(assessment, vScore)
				}
			}
		}
		node.Taste = assessment
		node.Findings = appendUniqueFindings(node.Findings, tasteFindings)
		if assessment != nil {
			decision := fmt.Sprintf("TASTE(%.1f/100)", assessment.Score)
			if assessment.Escalate {
				decision = "ESCALATE_TASTE"
			}
			node.Traces = append(node.Traces, AuditTrace{
				Stage:      StageTasteEngine,
				Model:      "taste:" + assessment.Profile,
				Decision:   decision,
				Confidence: assessment.Confidence,
				LatencyMs:  time.Since(tTaste).Milliseconds(),
				Reason:     nonEmpty(assessment.EscalateWhy, fmt.Sprintf("%d weak decision(s)", len(assessment.WeakDecisions))),
			})
		}
	}

	// User-defined custom rules (declarative YAML + programmatic Go CustomRule).
	if cfg.RuleSet != nil && len(cfg.RuleSet.Rules) > 0 {
		tCustom := time.Now()
		declFindings := EvaluateDeclarativeRules(cfg.RuleSet.Rules, snap, mask)
		node.Findings = appendUniqueFindings(node.Findings, declFindings)
		node.Traces = append(node.Traces, AuditTrace{
			Stage:      StageCustomRule,
			Model:      "custom:declarative",
			Decision:   tier0Decision(len(declFindings)),
			Confidence: 1.0,
			LatencyMs:  time.Since(tCustom).Milliseconds(),
			Reason:     fmt.Sprintf("%d declarative custom rule finding(s)", len(declFindings)),
		})
		promptFindings, promptTraces := evaluateCustomPromptRules(ctx, cfg.RuleSet.Rules, snap, mask, prompt, cfg.BYOLLM)
		node.Findings = appendUniqueFindings(node.Findings, promptFindings)
		node.Traces = append(node.Traces, promptTraces...)
	}
	for _, cr := range cfg.CustomRules {
		if cr == nil {
			continue
		}
		tRule := time.Now()
		got := cr.Evaluate(snap, mask)
		for i := range got {
			if got[i].RuleID == "" {
				got[i].RuleID = cr.ID()
			}
			if got[i].Route == "" {
				got[i].Route = snap.Context.Path
			}
			if got[i].Viewport == "" {
				got[i].Viewport = snap.Viewport.Name
			}
			if got[i].Scheme == "" {
				got[i].Scheme = snap.Scheme
			}
			if got[i].Severity == "" {
				got[i].Severity = SeverityMedium
			}
			if got[i].Stage == "" {
				got[i].Stage = StageCustomRule
			}
			if got[i].Confidence == 0 {
				got[i].Confidence = 1.0
			}
			if got[i].LayoutHash == "" {
				got[i].LayoutHash = hash
			}
			if got[i].ScreenshotPath == "" {
				got[i].ScreenshotPath = snap.ScreenshotPath
			}
		}
		node.Findings = appendUniqueFindings(node.Findings, got)
		node.Traces = append(node.Traces, AuditTrace{
			Stage:      StageCustomRule,
			Model:      "custom:" + cr.ID(),
			Decision:   tier0Decision(len(got)),
			Confidence: 1.0,
			LatencyMs:  time.Since(tRule).Milliseconds(),
			Reason:     fmt.Sprintf("%d programmatic custom rule finding(s)", len(got)),
		})
	}

	// Optional axe-core accessibility findings.
	for _, v := range axeViols {
		targets := ""
		if len(v.Nodes) > 0 && len(v.Nodes[0].Target) > 0 {
			targets = strings.Join(v.Nodes[0].Target, " ")
		}
		sev := SeverityMedium
		if v.Impact == "critical" || v.Impact == "serious" {
			sev = SeverityHigh
		} else if v.Impact == "minor" {
			sev = SeverityLow
		}
		node.Findings = append(node.Findings, AuditFinding{
			RuleID:         RuleA11yViolation,
			Severity:       sev,
			Route:          snap.Context.Path,
			Viewport:       snap.Viewport.Name,
			Scheme:         snap.Scheme,
			Selector:       targets,
			SourceFile:     snap.Context.SourceFile,
			Summary:        fmt.Sprintf("[%s] %s", v.ID, v.Help),
			Evidence:       fmt.Sprintf("axe impact=%s nodes=%d (%s)", v.Impact, len(v.Nodes), v.HelpURL),
			FixHint:        v.Help,
			Stage:          StageAxeCore,
			Confidence:     1.0,
			LayoutHash:     hash,
			ScreenshotPath: snap.ScreenshotPath,
		})
	}

	// Pass 2 / Pass 3: only invoked when borderline hierarchy/shift ambiguity remains.
	if !cfg.DisableS1 && NeedsS1Judgment(snap, tier0Findings) {
		settledByNeural := false
		needsEscalation := false

		// Pass 2: Lazy-loaded pure-Go GGUF model (if configured).
		if cfg.LocalNeural != nil {
			res, err := cfg.LocalNeural.AuditLayout(ctx, prompt, snap)
			if err != nil {
				node.Traces = append(node.Traces, AuditTrace{
					Stage:    StageNeuralGGUF,
					Model:    "gguf",
					Decision: "FALLBACK",
					Reason:   err.Error(),
				})
			} else if res.RawText != "" {
				parsed, perr := ParseAuditOutput(res.RawText)
				if perr == nil {
					verified, verr := verifyParsedOutputWithThresholds(parsed, snap, mask, StageNeuralGGUF, res.Confidence, cfg.Thresholds)
					if verr == nil && res.Confidence >= cfg.MinConfidence && parsed.Tag != TagEscalate {
						node.Findings = appendUniqueFindings(node.Findings, verified)
						node.Stage = StageNeuralGGUF
						node.Confidence = res.Confidence
						node.Traces = append(node.Traces, AuditTrace{
							Stage:      StageNeuralGGUF,
							Model:      res.ModelName,
							Decision:   string(parsed.Tag),
							Confidence: res.Confidence,
							LatencyMs:  res.LatencyMs,
							Reason:     parsed.Reason,
						})
						settledByNeural = true
					} else {
						if parsed.Tag == TagEscalate || res.Confidence < cfg.MinConfidence {
							needsEscalation = true
						}
						reason := parsed.Reason
						if verr != nil {
							reason = "verifier rejected: " + verr.Error()
						}
						node.Traces = append(node.Traces, AuditTrace{
							Stage:      StageNeuralGGUF,
							Model:      res.ModelName,
							Decision:   string(parsed.Tag),
							Confidence: res.Confidence,
							LatencyMs:  res.LatencyMs,
							Reason:     reason,
						})
					}
				} else {
					node.Traces = append(node.Traces, AuditTrace{
						Stage:      StageNeuralGGUF,
						Model:      res.ModelName,
						Decision:   "FALLBACK",
						Confidence: res.Confidence,
						LatencyMs:  res.LatencyMs,
						Reason:     "parse failed: " + perr.Error(),
					})
				}
			}
		}

		// Pass 3: Built-in Zero-Token Calibrated System One Engine (<1 ms, zero downloads).
		if !settledByNeural {
			s1 := EvaluateLocalS1(snap, mask)
			node.Traces = append(node.Traces, s1.Trace)
			switch s1.Parsed.Tag {
			case TagIssue:
				if verified, err := verifyParsedOutputWithThresholds(s1.Parsed, snap, mask, StageCalibratedS1, s1.Confidence, cfg.Thresholds); err == nil {
					node.Findings = appendUniqueFindings(node.Findings, verified)
					node.Stage = StageCalibratedS1
					node.Confidence = s1.Confidence
				}
			case TagEscalate:
				needsEscalation = true
				node.Status = AuditEscalate
				node.Stage = StageCalibratedS1
				node.Confidence = s1.Confidence
			case TagPass:
				node.Stage = StageCalibratedS1
				node.Confidence = s1.Confidence
			}
		}

		// Tier 2: Optional BYO-LLM Escalation — ONLY for nodes still marked ESCALATE.
		if needsEscalation && cfg.BYOLLM != nil {
			res, err := cfg.BYOLLM.AuditLayout(ctx, prompt, snap)
			if err == nil && res.RawText != "" {
				if parsed, perr := ParseAuditOutput(res.RawText); perr == nil {
					if verified, verr := verifyParsedOutputWithThresholds(parsed, snap, mask, StageBYOLLM, res.Confidence, cfg.Thresholds); verr == nil {
						node.Findings = appendUniqueFindings(node.Findings, verified)
						node.Stage = StageBYOLLM
						node.Confidence = res.Confidence
						if len(verified) > 0 {
							node.Status = AuditFail
						} else {
							node.Status = AuditPass
						}
						node.Traces = append(node.Traces, AuditTrace{
							Stage:      StageBYOLLM,
							Model:      res.ModelName,
							Decision:   string(parsed.Tag),
							Confidence: res.Confidence,
							LatencyMs:  res.LatencyMs,
							Reason:     parsed.Reason,
						})
					}
				}
			}
		}
	}

	for _, f := range node.Findings {
		if !f.Advisory {
			node.Status = AuditFail
			break
		}
	}
	return node
}

func tier0Decision(n int) string {
	if n > 0 {
		return "ISSUE"
	}
	return "PASS"
}

func appendUniqueFindings(dst, add []AuditFinding) []AuditFinding {
	seen := make(map[string]bool, len(dst))
	for _, f := range dst {
		seen[f.RuleID+"|"+f.Selector] = true
	}
	for _, f := range add {
		k := f.RuleID + "|" + f.Selector
		if !seen[k] {
			seen[k] = true
			dst = append(dst, f)
		}
	}
	return dst
}
