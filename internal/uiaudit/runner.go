package uiaudit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
)

// RunConfig configures one complete 3-tier `gofastr audit ui` execution.
type RunConfig struct {
	Introspection     IntrospectionOptions
	Viewports         []ViewportSpec
	Schemes           []string
	Email             string
	Password          string
	IncludeA11y       bool
	ProbeMutations    bool
	ScreenshotDir     string
	LocalNeural       NeuralAuditor
	DisableS1         bool
	MinConfidence     float64
	BYOLLM            NeuralAuditor
	BaselinePath      string
	WriteBaselinePath string
	RulesFile         string
	RuleSet           *RuleSetConfig
	CustomRules       []CustomRule
	Thresholds        AuditThresholds
	DisableTaste      bool
	TasteProfileSpec  string
	TasteProfile      *TasteProfile
	TasteModel        *BradleyTerryModel
	VisionEmbedder    VisionEmbedder
	VisionProbe       *VisionLinearProbe
}

// Run executes Discovery, Tier 0 Probes, Taste Engine, Custom Rules, S1/GGUF, and Tier 2 BYO-LLM.
func Run(ctx context.Context, cfg RunConfig) (*AuditGraph, error) {
	t0 := time.Now()
	if err := normalizeRunConfig(&cfg); err != nil {
		return nil, err
	}

	disc, err := DiscoverApp(ctx, cfg.Introspection)
	if err != nil {
		return nil, err
	}

	sess, err := NewProbeSession(ctx, buildProbeOptions(cfg, disc))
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
		probeRouteAcrossMatrix(ctx, sess, pageCtx, cfg, graph)
		runRouteTasteCritic(ctx, cfg, graph, routeStart, pageCtx.Path)
	}

	if cfg.RuleSet != nil && len(graph.Nodes) > 0 {
		graph.NotChecked = append(graph.NotChecked, rulesThatMatchedNothing(cfg.RuleSet.Rules, graph.Nodes)...)
	}

	if err := applyAndSaveBaselines(cfg, graph); err != nil {
		return nil, err
	}
	graph.DurationMs = time.Since(t0).Milliseconds()
	return graph, nil
}

func normalizeRunConfig(cfg *RunConfig) error {
	if cfg.MinConfidence <= 0 {
		cfg.MinConfidence = 0.85
	}
	if len(cfg.Viewports) == 0 {
		cfg.Viewports = DefaultViewports()
	}
	if len(cfg.Schemes) == 0 {
		cfg.Schemes = []string{"light"}
	}
	if err := loadConfigRuleSet(cfg); err != nil {
		return err
	}
	mergeRuleSetThresholds(cfg)
	return resolveConfigTaste(cfg)
}

func loadConfigRuleSet(cfg *RunConfig) error {
	if cfg.RuleSet != nil {
		return nil
	}
	if cfg.RulesFile != "" {
		rs, err := LoadRuleSetFile(cfg.RulesFile)
		if err != nil {
			return err
		}
		cfg.RuleSet = rs
		return nil
	}
	if cfg.Introspection.ProjectDir == "" {
		return nil
	}
	rs, _, err := LoadRuleSetFromProject(cfg.Introspection.ProjectDir)
	if err != nil {
		return err
	}
	cfg.RuleSet = rs
	return nil
}

func mergeRuleSetThresholds(cfg *RunConfig) {
	if cfg.RuleSet == nil {
		return
	}
	if cfg.Thresholds.TableClipMinViewportPx == 0 {
		cfg.Thresholds.TableClipMinViewportPx = cfg.RuleSet.Thresholds.TableClipMinViewportPx
	}
	if cfg.Thresholds.MaxControlsFoldRatio == 0 {
		cfg.Thresholds.MaxControlsFoldRatio = cfg.RuleSet.Thresholds.MaxControlsFoldRatio
	}
}

func resolveConfigTaste(cfg *RunConfig) error {
	if cfg.DisableTaste {
		return nil
	}
	if cfg.TasteProfile == nil {
		tp, _, err := ResolveTasteProfile(cfg.TasteProfileSpec, cfg.Introspection.ProjectDir, cfg.RuleSet)
		if err != nil {
			return err
		}
		cfg.TasteProfile = tp
	}
	if cfg.TasteModel == nil && cfg.TasteProfile != nil && cfg.TasteProfile.CalibrationWeights != "" {
		loaded, err := LoadBradleyTerryModel(cfg.TasteProfile.CalibrationWeights)
		if err != nil {
			return fmt.Errorf("load calibration_weights %q: %w", cfg.TasteProfile.CalibrationWeights, err)
		}
		cfg.TasteModel = loaded
	}
	return nil
}

func buildProbeOptions(cfg RunConfig, disc DiscoveryResult) ProbeOptions {
	var declRules []DeclarativeRule
	if cfg.RuleSet != nil {
		declRules = cfg.RuleSet.Rules
	}
	return ProbeOptions{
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
}

func probeRouteAcrossMatrix(ctx context.Context, sess *ProbeSession, pageCtx PageContext, cfg RunConfig, graph *AuditGraph) {
	for _, vp := range cfg.Viewports {
		for _, scheme := range cfg.Schemes {
			snap, axeViols, err := sess.ProbePage(pageCtx, vp, scheme)
			if err != nil {
				if errors.Is(err, errSkipGuestRoute) {
					graph.NotChecked = append(graph.NotChecked, NotChecked{Check: "page", Route: pageCtx.Path, Reason: err.Error()})
				} else {
					graph.Unreachable = append(graph.Unreachable, Unreachable{
						Route:  pageCtx.Path,
						Reason: err.Error(),
					})
				}
				return
			}
			node := EvaluateSnapshot(ctx, snap, axeViols, cfg)
			graph.Nodes = append(graph.Nodes, node)
			graph.Findings = append(graph.Findings, node.Findings...)
			if node.Status == AuditEscalate {
				graph.Escalations++
			}
		}
	}
}

func runRouteTasteCritic(ctx context.Context, cfg RunConfig, graph *AuditGraph, routeStart int, routePath string) {
	if cfg.DisableTaste || cfg.BYOLLM == nil {
		return
	}
	critic, ok := cfg.BYOLLM.(TasteContactSheetCritic)
	if !ok {
		return
	}
	escalateIdx := findEscalatedTasteNode(graph.Nodes, routeStart)
	if escalateIdx < 0 {
		return
	}
	var anchors TasteAnchors
	if cfg.TasteProfile != nil {
		anchors = cfg.TasteProfile.Anchors
	}
	target := &graph.Nodes[escalateIdx]
	sheetPNG, labels, err := BuildRouteContactSheet(graph.Nodes[routeStart:], routePath, anchors)
	if err != nil {
		target.notChecked("taste review", err.Error())
		return
	}
	_, mask := MaskLayoutSnapshot(target.Snapshot)
	vFindings, notes, trace, cerr := critic.AuditTasteContactSheet(ctx, sheetPNG, labels, cfg.TasteProfile, target.Snapshot, mask)
	target.Traces = append(target.Traces, trace)
	if cerr != nil {
		target.notChecked("taste review", cerr.Error())
		return
	}
	beforeLen := len(target.Findings)
	target.Findings = appendUniqueFindings(target.Findings, vFindings)
	if len(target.Findings) > beforeLen {
		graph.Findings = append(graph.Findings, target.Findings[beforeLen:]...)
		wasEscalated := target.Status == AuditEscalate
		markBlockingFailure(target)
		if wasEscalated && target.Status != AuditEscalate && graph.Escalations > 0 {
			graph.Escalations--
		}
	}
	target.CritiqueNotes = append(target.CritiqueNotes, notes...)
}

func findEscalatedTasteNode(nodes []AuditNode, start int) int {
	for i := start; i < len(nodes); i++ {
		if nodes[i].Taste != nil && nodes[i].Taste.Escalate {
			return i
		}
	}
	return -1
}

func applyAndSaveBaselines(cfg RunConfig, graph *AuditGraph) error {
	if cfg.BaselinePath != "" {
		b, err := LoadBaseline(cfg.BaselinePath)
		if err != nil {
			return err
		}
		ApplyBaseline(graph, b)
	}
	if cfg.WriteBaselinePath != "" {
		return SaveBaseline(cfg.WriteBaselinePath, graph)
	}
	return nil
}

// EvaluateSnapshot runs the complete 3-tier pipeline over a single captured PageSnapshot.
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

	if snap.PendingImages > 0 {
		node.notChecked("broken images", fmt.Sprintf("%d image(s) still loading after %s", snap.PendingImages, imageLoadWait))
	}
	tier0Findings := evaluateTier0Stage(&node, snap, mask, cfg.Thresholds)
	evaluateTasteStage(ctx, &node, snap, mask, cfg)
	evaluateCustomRuleStage(ctx, &node, snap, mask, prompt, hash, cfg)
	appendAxeViolations(&node, axeViols, snap, hash)

	if !cfg.DisableS1 && NeedsS1Judgment(snap, tier0Findings) {
		evaluateBorderlineS1AndTier2(ctx, &node, snap, mask, prompt, cfg)
	}
	markBlockingFailure(&node)
	return node
}

func evaluateTier0Stage(node *AuditNode, snap *PageSnapshot, mask *NodeMask, thresholds AuditThresholds) []AuditFinding {
	t0 := time.Now()
	tier0Findings := EvaluateTier0InvariantsWithConfig(snap, mask, thresholds)
	node.Findings = append(node.Findings, tier0Findings...)
	node.Traces = append(node.Traces, AuditTrace{
		Stage:      StageGeometryInvariant,
		Model:      "tier0:geometry",
		Decision:   tier0Decision(len(tier0Findings)),
		Confidence: 0.99,
		LatencyMs:  time.Since(t0).Milliseconds(),
		Reason:     fmt.Sprintf("%d deterministic geometry invariant finding(s)", len(tier0Findings)),
	})
	return tier0Findings
}

func evaluateTasteStage(ctx context.Context, node *AuditNode, snap *PageSnapshot, mask *NodeMask, cfg RunConfig) {
	if cfg.DisableTaste || snap.Taste == nil {
		return
	}
	tTaste := time.Now()
	tp := resolveEffectiveTasteProfile(cfg)
	assessment, tasteFindings := EvaluateTasteProfile(snap, mask, tp, cfg.TasteModel)
	if err := fuseOptionalVisionProbe(ctx, assessment, snap, cfg); err != nil {
		node.notChecked("vision taste score", err.Error())
	}
	node.Taste = assessment
	node.Findings = appendUniqueFindings(node.Findings, tasteFindings)
	if assessment == nil {
		return
	}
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

func resolveEffectiveTasteProfile(cfg RunConfig) *TasteProfile {
	if cfg.TasteProfile != nil {
		return cfg.TasteProfile
	}
	if cfg.RuleSet != nil && cfg.RuleSet.Taste != nil {
		return cfg.RuleSet.Taste
	}
	tp, _ := BuiltinTasteProfile("default-product")
	return tp
}

func fuseOptionalVisionProbe(ctx context.Context, assessment *TasteAssessment, snap *PageSnapshot, cfg RunConfig) error {
	if assessment == nil || cfg.VisionEmbedder == nil || cfg.VisionProbe == nil || len(snap.ScreenshotPNG) == 0 {
		return nil
	}
	emb, err := cfg.VisionEmbedder.EmbedImage(ctx, snap.ScreenshotPNG)
	if err != nil {
		return err
	}
	vScore, err := cfg.VisionProbe.Score(emb, snap.Scheme)
	if err != nil {
		return err
	}
	FuseTasteAndVision(assessment, vScore)
	return nil
}

func evaluateCustomRuleStage(ctx context.Context, node *AuditNode, snap *PageSnapshot, mask *NodeMask, prompt, hash string, cfg RunConfig) {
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
		promptFindings, promptTraces, notRun := evaluateCustomPromptRules(ctx, cfg.RuleSet.Rules, snap, mask, prompt, cfg.BYOLLM)
		node.NotChecked = append(node.NotChecked, notRun...)
		node.Findings = appendUniqueFindings(node.Findings, promptFindings)
		node.Traces = append(node.Traces, promptTraces...)
	}
	for _, cr := range cfg.CustomRules {
		if cr == nil {
			continue
		}
		tRule := time.Now()
		got := cr.Evaluate(snap, mask)
		normalizeCustomFindings(got, cr.ID(), snap, hash)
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
}

func normalizeCustomFindings(got []AuditFinding, ruleID string, snap *PageSnapshot, hash string) {
	for i := range got {
		f := &got[i]
		f.RuleID = nonEmpty(f.RuleID, ruleID)
		f.Route = nonEmpty(f.Route, snap.Context.Path)
		f.Viewport = nonEmpty(f.Viewport, snap.Viewport.Name)
		f.Scheme = nonEmpty(f.Scheme, snap.Scheme)
		if f.Severity == "" {
			f.Severity = SeverityMedium
		}
		if f.Stage == "" {
			f.Stage = StageCustomRule
		}
		if f.Confidence == 0 {
			f.Confidence = 1.0
		}
		f.LayoutHash = nonEmpty(f.LayoutHash, hash)
		f.ScreenshotPath = nonEmpty(f.ScreenshotPath, snap.ScreenshotPath)
	}
}

func appendAxeViolations(node *AuditNode, axeViols []axetest.Violation, snap *PageSnapshot, hash string) {
	for _, v := range axeViols {
		targets := ""
		if len(v.Nodes) > 0 && len(v.Nodes[0].Target) > 0 {
			targets = strings.Join(v.Nodes[0].Target, " ")
		}
		node.Findings = append(node.Findings, AuditFinding{
			RuleID:         RuleA11yViolation,
			Severity:       axeImpactSeverity(v.Impact),
			Route:          snap.Context.Path,
			Viewport:       snap.Viewport.Name,
			Scheme:         snap.Scheme,
			Selector:       targets,
			SourceFile:     snap.Context.SourceFile,
			Summary:        fmt.Sprintf("[%s] %s", v.ID, v.Help),
			Evidence:       fmt.Sprintf("axe impact=%s nodes=%d (%s)", v.Impact, len(v.Nodes), v.HelpURL),
			Measured:       &Measurement{Metric: "elements", Count: len(v.Nodes)},
			FixHint:        v.Help,
			Stage:          StageAxeCore,
			Confidence:     1.0,
			LayoutHash:     hash,
			ScreenshotPath: snap.ScreenshotPath,
		})
	}
}

func axeImpactSeverity(impact string) Severity {
	switch impact {
	case "critical", "serious":
		return SeverityHigh
	case "minor":
		return SeverityLow
	default:
		return SeverityMedium
	}
}

func evaluateBorderlineS1AndTier2(ctx context.Context, node *AuditNode, snap *PageSnapshot, mask *NodeMask, prompt string, cfg RunConfig) {
	settled, needsEscalation := tryLocalNeuralStage(ctx, node, snap, mask, prompt, cfg)
	if !settled && runCalibratedS1Stage(node, snap, mask, cfg.Thresholds) {
		needsEscalation = true
	}
	if needsEscalation && cfg.BYOLLM != nil {
		tryBYOLLMStage(ctx, node, snap, mask, prompt, cfg)
	}
}

func tryLocalNeuralStage(ctx context.Context, node *AuditNode, snap *PageSnapshot, mask *NodeMask, prompt string, cfg RunConfig) (bool, bool) {
	if cfg.LocalNeural == nil {
		return false, false
	}
	res, err := cfg.LocalNeural.AuditLayout(ctx, prompt, snap)
	if err != nil {
		node.Traces = append(node.Traces, AuditTrace{
			Stage:    StageNeuralGGUF,
			Model:    "gguf",
			Decision: "FALLBACK",
			Reason:   err.Error(),
		})
		return false, false
	}
	if res.RawText == "" {
		return false, false
	}
	parsed, perr := ParseAuditOutput(res.RawText)
	if perr != nil {
		node.Traces = append(node.Traces, AuditTrace{
			Stage:      StageNeuralGGUF,
			Model:      res.ModelName,
			Decision:   "FALLBACK",
			Confidence: res.Confidence,
			LatencyMs:  res.LatencyMs,
			Reason:     "parse failed: " + perr.Error(),
		})
		return false, false
	}
	return settleLocalNeuralOutput(node, parsed, res, snap, mask, cfg)
}

func settleLocalNeuralOutput(node *AuditNode, parsed ParsedAuditOutput, res NeuralAuditResult, snap *PageSnapshot, mask *NodeMask, cfg RunConfig) (bool, bool) {
	verified, verr := verifyParsedOutputWithThresholds(parsed, snap, mask, StageNeuralGGUF, res.Confidence, cfg.Thresholds)
	if verr == nil && res.Confidence >= cfg.MinConfidence && parsed.Tag != TagEscalate && parsed.Tag != TagProbe {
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
		return true, false
	}
	needsEscalation := parsed.Tag == TagEscalate || res.Confidence < cfg.MinConfidence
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
	return false, needsEscalation
}

func runCalibratedS1Stage(node *AuditNode, snap *PageSnapshot, mask *NodeMask, thresholds AuditThresholds) bool {
	s1 := evaluateLocalS1(snap, mask, node.Findings)
	node.Traces = append(node.Traces, s1.Trace)
	switch s1.Parsed.Tag {
	case TagIssue:
		if verified, err := verifyParsedOutputWithThresholds(s1.Parsed, snap, mask, StageCalibratedS1, s1.Confidence, thresholds); err == nil {
			node.Findings = appendUniqueFindings(node.Findings, verified)
			node.Stage = StageCalibratedS1
			node.Confidence = s1.Confidence
		}
	case TagEscalate:
		node.Status = AuditEscalate
		node.Stage = StageCalibratedS1
		node.Confidence = s1.Confidence
		return true
	case TagPass:
		node.Stage = StageCalibratedS1
		node.Confidence = s1.Confidence
	}
	return false
}

func tryBYOLLMStage(ctx context.Context, node *AuditNode, snap *PageSnapshot, mask *NodeMask, prompt string, cfg RunConfig) {
	res, parsed, verified, err := requestLayoutReview(ctx, snap, mask, prompt, cfg)
	if err != nil {
		node.notChecked("LLM layout review", err.Error())
		node.Traces = append(node.Traces, AuditTrace{
			Stage:     StageBYOLLM,
			Model:     res.ModelName,
			Decision:  "ERROR",
			LatencyMs: res.LatencyMs,
			Reason:    err.Error(),
		})
		return
	}
	switch parsed.Tag {
	case TagIssue:
		node.Findings = appendUniqueFindings(node.Findings, verified)
		node.Stage = StageBYOLLM
		node.Confidence = res.Confidence
		if len(verified) > 0 {
			node.Status = AuditFail
		}
	case TagPass:
		node.Stage = StageBYOLLM
		node.Confidence = res.Confidence
		node.Status = AuditPass
	case TagEscalate:
		node.Stage = StageBYOLLM
		node.Confidence = res.Confidence
		node.Status = AuditEscalate
	case TagProbe:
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

// requestLayoutReview asks the LLM about one page and returns its verdict only
// when the reply parses and agrees with what the browser measured.
func requestLayoutReview(ctx context.Context, snap *PageSnapshot, mask *NodeMask, prompt string, cfg RunConfig) (NeuralAuditResult, ParsedAuditOutput, []AuditFinding, error) {
	var parsed ParsedAuditOutput
	res, err := cfg.BYOLLM.AuditLayout(ctx, prompt, snap)
	if err != nil {
		return res, parsed, nil, err
	}
	if strings.TrimSpace(res.RawText) == "" {
		return res, parsed, nil, errors.New("the LLM sent an empty reply")
	}
	if parsed, err = ParseAuditOutput(res.RawText); err != nil {
		return res, parsed, nil, fmt.Errorf("cannot parse the LLM reply: %w", err)
	}
	verified, err := verifyParsedOutputWithThresholds(parsed, snap, mask, StageBYOLLM, res.Confidence, cfg.Thresholds)
	return res, parsed, verified, err
}

func (n *AuditNode) notChecked(check, reason string) {
	n.NotChecked = append(n.NotChecked, NotChecked{
		Check: check, Route: n.Route, Viewport: n.Viewport, Scheme: n.Scheme, Reason: reason,
	})
}

func markBlockingFailure(node *AuditNode) {
	if slices.ContainsFunc(node.NotChecked, func(n NotChecked) bool { return n.Blocking }) {
		node.Status = AuditFail
		return
	}
	for _, f := range node.Findings {
		if !f.Advisory {
			node.Status = AuditFail
			return
		}
	}
}

func tier0Decision(n int) string {
	if n > 0 {
		return "ISSUE"
	}
	return "PASS"
}

// appendUniqueFindings drops a finding dst already has. One rule can fail two
// measurements on one element, and each of those is its own finding.
func appendUniqueFindings(dst, add []AuditFinding) []AuditFinding {
	key := func(f AuditFinding) string {
		return f.RuleID + "|" + f.Selector + "|" + metricOf(f.Measured)
	}
	seen := make(map[string]bool, len(dst))
	for _, f := range dst {
		seen[key(f)] = true
	}
	for _, f := range add {
		k := key(f)
		if !seen[k] {
			seen[k] = true
			dst = append(dst, f)
		}
	}
	return dst
}
