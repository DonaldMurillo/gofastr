package uiaudit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// LLMConfig configures optional Tier 2 BYO-LLM escalation.
type LLMConfig struct {
	Endpoint     string
	Model        string
	APIKey       string
	Provider     string
	IncludeImage bool
	Timeout      time.Duration
	Client       *http.Client
}

// Enabled reports whether a BYO-LLM endpoint and model are configured.
func (c LLMConfig) Enabled() bool {
	return strings.TrimSpace(c.Endpoint) != "" && strings.TrimSpace(c.Model) != ""
}

// Validate refuses a configuration with only one of the endpoint and the model,
// which would otherwise leave the LLM off without saying so.
func (c LLMConfig) Validate() error {
	hasURL, hasModel := strings.TrimSpace(c.Endpoint) != "", strings.TrimSpace(c.Model) != ""
	switch {
	case hasURL && !hasModel:
		return errors.New("the LLM has a URL but no model: pass --llm-model or set GOFASTR_AUDIT_LLM_MODEL")
	case hasModel && !hasURL:
		return errors.New("the LLM has a model but no URL: pass --llm-url or set GOFASTR_AUDIT_LLM_URL")
	}
	return nil
}

// ResolveLLMConfig merges explicit CLI flags with GOFASTR_AUDIT_LLM_* env vars.
func ResolveLLMConfig(endpoint, model, provider, keyEnv string, includeImage bool) LLMConfig {
	if endpoint == "" {
		endpoint = os.Getenv("GOFASTR_AUDIT_LLM_URL")
	}
	if model == "" {
		model = os.Getenv("GOFASTR_AUDIT_LLM_MODEL")
	}
	if provider == "" {
		provider = os.Getenv("GOFASTR_AUDIT_LLM_PROVIDER")
	}
	if provider == "" {
		if strings.Contains(strings.ToLower(endpoint), "anthropic") {
			provider = "anthropic"
		} else {
			provider = "openai"
		}
	}
	if keyEnv == "" {
		keyEnv = "GOFASTR_AUDIT_LLM_API_KEY"
	}
	return LLMConfig{
		Endpoint:     strings.TrimSpace(endpoint),
		Model:        strings.TrimSpace(model),
		APIKey:       strings.TrimSpace(os.Getenv(keyEnv)),
		Provider:     strings.ToLower(strings.TrimSpace(provider)),
		IncludeImage: includeImage,
		Timeout:      30 * time.Second,
	}
}

// BYOLLMAuditor adapts any OpenAI-compatible or Anthropic endpoint to NeuralAuditor.
type BYOLLMAuditor struct {
	cfg LLMConfig
}

// NewBYOLLMAuditor constructs a Tier 2 BYO-LLM escalator.
func NewBYOLLMAuditor(cfg LLMConfig) *BYOLLMAuditor {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	cfg.Client = noRedirectHTTPClient(cfg.Client, cfg.Timeout)
	return &BYOLLMAuditor{cfg: cfg}
}

// AuditLayout sends the masked layout prompt to the configured LLM for strict audit-output-v1 output.
func (a *BYOLLMAuditor) AuditLayout(ctx context.Context, prompt string, snap *PageSnapshot) (NeuralAuditResult, error) {
	userPrompt := "Review this GoFastr page layout snapshot and reply ONLY in strict audit-output-v1 format:\n" +
		"  PASS: <short reason>\n" +
		"  or\n" +
		"  ISSUE:\n" +
		"  rule=<" + strings.Join(CanonicalRuleIDs(), "|") + "> node=<$NODEk|none> severity=<high|medium|low> reason=<short reason>\n\n" +
		prompt

	return a.auditPrompt(ctx, SystemPrompt, userPrompt, snap)
}

// AuditCustomRule asks for a single decision using only the project's rule ID.
func (a *BYOLLMAuditor) AuditCustomRule(ctx context.Context, rule DeclarativeRule, prompt string, snap *PageSnapshot) (NeuralAuditResult, error) {
	system, user := customRulePrompts(rule, prompt)
	return a.auditPrompt(ctx, system, user, snap)
}

func customRulePrompts(rule DeclarativeRule, prompt string) (system, user string) {
	system = fmt.Sprintf(`Evaluate only the supplied project rule against the masked layout.
Reply with exactly one of:
PASS: <short reason>
ISSUE: rule=%s node=<$NODEk|none> severity=%s reason=<short reason>
Use only provided node slots or none.`, rule.ID, rule.Severity)
	return system, rule.Prompt + "\n\n" + prompt
}

func (a *BYOLLMAuditor) auditPrompt(ctx context.Context, system, userPrompt string, snap *PageSnapshot) (NeuralAuditResult, error) {
	if !a.cfg.Enabled() {
		return NeuralAuditResult{}, errors.New("byo-llm not configured")
	}
	t0 := time.Now()
	text, err := a.callProvider(ctx, system, userPrompt, 220, a.cfg.IncludeImage, snap)
	if err != nil {
		return NeuralAuditResult{}, err
	}
	return NeuralAuditResult{
		RawText:    strings.TrimSpace(text),
		Confidence: 0.90,
		ModelName:  "byo:" + a.cfg.Model,
		LatencyMs:  time.Since(t0).Milliseconds(),
	}, nil
}

func (a *BYOLLMAuditor) callProvider(ctx context.Context, systemPrompt, userPrompt string, maxTokens int, includeImage bool, snap *PageSnapshot) (string, error) {
	switch a.cfg.Provider {
	case "anthropic":
		return a.callAnthropic(ctx, systemPrompt, userPrompt, maxTokens, includeImage, snap)
	default:
		return a.callOpenAICompat(ctx, systemPrompt, userPrompt, maxTokens, includeImage, snap)
	}
}

func (a *BYOLLMAuditor) postLLMJSON(ctx context.Context, payload any, headers map[string]string, errPrefix string) ([]byte, error) {
	if err := validateRemoteHTTPSEndpoint(a.cfg.Endpoint, a.cfg.APIKey != ""); err != nil {
		return nil, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := a.cfg.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s status %d: %s", errPrefix, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func (a *BYOLLMAuditor) callOpenAICompat(ctx context.Context, systemPrompt, userPrompt string, maxTokens int, includeImage bool, snap *PageSnapshot) (string, error) {
	var userContent any = userPrompt
	if includeImage && snap != nil && len(snap.ScreenshotPNG) > 0 {
		b64 := base64.StdEncoding.EncodeToString(snap.ScreenshotPNG)
		userContent = []map[string]any{
			{"type": "text", "text": userPrompt},
			{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + b64}},
		}
	}
	payload := map[string]any{
		"model":       a.cfg.Model,
		"temperature": 0.0,
		"max_tokens":  maxTokens,
		"messages": []map[string]any{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userContent},
		},
	}
	headers := map[string]string{}
	if a.cfg.APIKey != "" {
		headers["Authorization"] = "Bearer " + a.cfg.APIKey
	}
	raw, err := a.postLLMJSON(ctx, payload, headers, "byo-llm")
	if err != nil {
		return "", err
	}
	var out struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", errors.New("byo-llm returned no choices")
	}
	if strings.EqualFold(strings.TrimSpace(out.Choices[0].FinishReason), "length") {
		return "", errors.New("byo-llm response truncated (finish_reason=length)")
	}
	return out.Choices[0].Message.Content, nil
}

func (a *BYOLLMAuditor) callAnthropic(ctx context.Context, systemPrompt, userPrompt string, maxTokens int, includeImage bool, snap *PageSnapshot) (string, error) {
	content := []map[string]any{
		{"type": "text", "text": userPrompt},
	}
	if includeImage && snap != nil && len(snap.ScreenshotPNG) > 0 {
		content = append(content, map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": "image/png",
				"data":       base64.StdEncoding.EncodeToString(snap.ScreenshotPNG),
			},
		})
	}
	payload := map[string]any{
		"model":       a.cfg.Model,
		"max_tokens":  maxTokens,
		"temperature": 0.0,
		"system":      systemPrompt,
		"messages": []map[string]any{
			{"role": "user", "content": content},
		},
	}
	headers := map[string]string{"anthropic-version": "2023-06-01"}
	if a.cfg.APIKey != "" {
		headers["x-api-key"] = a.cfg.APIKey
	}
	raw, err := a.postLLMJSON(ctx, payload, headers, "byo-llm anthropic")
	if err != nil {
		return "", err
	}
	var out struct {
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	if strings.EqualFold(strings.TrimSpace(out.StopReason), "max_tokens") {
		return "", errors.New("byo-llm anthropic response truncated (stop_reason=max_tokens)")
	}
	var sb strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			sb.WriteString(c.Text)
		}
	}
	if sb.Len() == 0 {
		return "", errors.New("byo-llm anthropic returned empty content")
	}
	return sb.String(), nil
}

// TasteContactSheetCritic runs relative pairwise visual taste critique over a composite contact sheet.
type TasteContactSheetCritic interface {
	AuditTasteContactSheet(ctx context.Context, sheetPNG []byte, tileLabels []string, profile *TasteProfile, snap *PageSnapshot, mask *NodeMask) ([]AuditFinding, []CritiqueNote, AuditTrace, error)
}

const tasteCriticSystemPrompt = `You are GoFastr's visual craft critic.
Compare the rendered panels in the composite contact sheet against the active Taste Profile and any ANCHOR-GOLDEN / ANCHOR-ANTI panels.
NEVER assign numeric 1-10 scores. Surface at most the TOP 3 weakest visible decisions using ONLY these two strict line formats:
  TASTE: metric=<cta_competition|dark_bright_island|pill_spam|nested_cards|flat_type_hierarchy|merged_surface_elevation|near_miss_alignment|template_saas_trifecta|decorative_gradient_hero|uniform_card_monotony|excessive_chrome_chroma|rainbow_chrome_palette|asymmetric_right_void|low_apca_contrast|wide_prose_measure|card_footer_stagger> node=<$NODEk|none> reason=<one concise sentence> fix=<one concrete fix>
  NOTE: category=<domain_mismatch|copy_tone|visual_balance|craft> reason=<one concise sentence> fix=<one concrete fix>
If the page is visually cohesive and meets the profile, reply:
  PASS: <one concise sentence>`

// AuditTasteContactSheet sends a composite contact-sheet PNG to the BYO-LLM and splits verified TASTE findings from qualitative CritiqueNotes.
func (a *BYOLLMAuditor) AuditTasteContactSheet(ctx context.Context, sheetPNG []byte, tileLabels []string, profile *TasteProfile, snap *PageSnapshot, mask *NodeMask) ([]AuditFinding, []CritiqueNote, AuditTrace, error) {
	if !a.cfg.Enabled() {
		return nil, nil, AuditTrace{}, errors.New("byo-llm not configured")
	}
	if !a.cfg.IncludeImage {
		return nil, nil, AuditTrace{
			Stage:    StageBYOLLM,
			Model:    "byo:" + a.cfg.Model,
			Decision: "SKIPPED(images_disabled)",
			Reason:   "pass --llm-images to upload taste contact-sheet screenshots",
		}, nil
	}
	if profile == nil {
		profile, _ = BuiltinTasteProfile("default-product")
	}
	t0 := time.Now()
	userPrompt := formatTasteContactSheetPrompt(profile, tileLabels, snap)
	raw, err := a.callProvider(ctx, tasteCriticSystemPrompt, userPrompt, 320, true, &PageSnapshot{ScreenshotPNG: sheetPNG})
	if err != nil {
		return nil, nil, AuditTrace{
			Stage:     StageBYOLLM,
			Model:     "byo:" + a.cfg.Model,
			Decision:  "ERROR",
			LatencyMs: time.Since(t0).Milliseconds(),
			Reason:    err.Error(),
		}, err
	}

	findings, notes, rejected := parseAndVerifyTasteCritique(raw, profile, snap, mask)
	trace := AuditTrace{
		Stage:      StageBYOLLM,
		Model:      "byo:" + a.cfg.Model,
		Decision:   fmt.Sprintf("TASTE_CRITIQUE(%d_verified,%d_notes,%d_rejected)", len(findings), len(notes), rejected),
		Confidence: 0.85,
		LatencyMs:  time.Since(t0).Milliseconds(),
		Reason:     fmt.Sprintf("contact_sheet=[%s]", strings.Join(tileLabels, "|")),
	}
	return findings, notes, trace, nil
}

func formatTasteContactSheetPrompt(profile *TasteProfile, tileLabels []string, snap *PageSnapshot) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Active Taste Profile: %s (density=%s)\n", profile.Name, profile.Density)
	if profile.Description != "" {
		fmt.Fprintf(&sb, "Profile intent: %s\n", profile.Description)
	}
	if len(profile.AvoidPatterns) > 0 {
		fmt.Fprintf(&sb, "Avoid patterns: %s\n", strings.Join(profile.AvoidPatterns, "; "))
	}
	fmt.Fprintf(&sb, "Contact sheet panels (left-to-right): %s\n", strings.Join(tileLabels, " | "))
	if snap != nil {
		fmt.Fprintf(&sb, "Route: %s (page_kind=%s, viewport=%s, scheme=%s)\n", snap.Context.Path, snap.Context.PageKind, snap.Viewport.Name, snap.Scheme)
	}
	sb.WriteString("Identify at most the top 3 weakest visible decisions relative to the profile and anchors (never use 1-10 ratings).\n")
	return sb.String()
}

func parseAndVerifyTasteCritique(raw string, profile *TasteProfile, snap *PageSnapshot, mask *NodeMask) ([]AuditFinding, []CritiqueNote, int) {
	var findings []AuditFinding
	var notes []CritiqueNote
	rejected := 0
	hash := ""
	if snap != nil {
		hash = snap.LayoutHash()
	}

	for _, line := range strings.Split(raw, "\n") {
		processCritiqueLine(strings.TrimSpace(line), profile, snap, mask, hash, &findings, &notes, &rejected)
	}
	return findings, notes, rejected
}

func processCritiqueLine(line string, profile *TasteProfile, snap *PageSnapshot, mask *NodeMask, hash string, findings *[]AuditFinding, notes *[]CritiqueNote, rejected *int) {
	if line == "" || strings.HasPrefix(strings.ToUpper(line), "PASS:") {
		return
	}
	if body, ok := strings.CutPrefix(line, "TASTE:"); ok {
		f, ok, rej := parseVerifiedTasteLine(strings.TrimSpace(body), profile, snap, mask, hash)
		if rej {
			*rejected++
		} else if ok && len(*findings) < 3 {
			*findings = append(*findings, f)
		}
		return
	}
	if body, ok := strings.CutPrefix(line, "NOTE:"); ok && len(*notes) < 3 {
		if note, ok := parseCritiqueNoteLine(strings.TrimSpace(body)); ok {
			*notes = append(*notes, note)
		}
	}
}

func parseVerifiedTasteLine(body string, profile *TasteProfile, snap *PageSnapshot, mask *NodeMask, hash string) (AuditFinding, bool, bool) {
	kv := parseLooseKeyValues(body)
	metric := strings.ToLower(strings.TrimSpace(kv["metric"]))
	nodeSlot := strings.TrimSpace(kv["node"])
	selector, ok := lookupOptionalNodeSlot(nodeSlot, mask)
	if !ok {
		return AuditFinding{}, false, true
	}
	evidence, ok := VerifyTasteClaim(metric, snap, profile)
	if !ok {
		return AuditFinding{}, false, true
	}
	return AuditFinding{
		RuleID:         "taste." + metric,
		Kind:           "taste",
		Advisory:       profile == nil || !profile.Blocking,
		Severity:       SeverityMedium,
		Route:          snap.Context.Path,
		Viewport:       snap.Viewport.Name,
		Scheme:         snap.Scheme,
		NodeSlot:       nodeSlot,
		Selector:       selector,
		SourceFile:     snap.Context.SourceFile,
		Summary:        nonEmpty(strings.TrimSpace(kv["reason"]), "Contact-sheet critic flagged "+metric),
		Evidence:       evidence,
		FixHint:        nonEmpty(strings.TrimSpace(kv["fix"]), "Refine this element to match the active Taste Profile."),
		Stage:          StageBYOLLM,
		Confidence:     0.85,
		LayoutHash:     hash,
		ScreenshotPath: snap.ScreenshotPath,
	}, true, false
}

func lookupOptionalNodeSlot(nodeSlot string, mask *NodeMask) (string, bool) {
	if nodeSlot == "" || nodeSlot == "none" || mask == nil {
		return "", true
	}
	node, _, ok := mask.LookupNode(nodeSlot)
	if !ok {
		return "", false
	}
	return node.Selector, true
}

func parseCritiqueNoteLine(body string) (CritiqueNote, bool) {
	kv := parseLooseKeyValues(body)
	reason := strings.TrimSpace(kv["reason"])
	if reason == "" {
		return CritiqueNote{}, false
	}
	return CritiqueNote{
		Stage:    StageBYOLLMUnverified,
		Category: nonEmpty(strings.TrimSpace(kv["category"]), "craft"),
		Summary:  reason,
		FixHint:  strings.TrimSpace(kv["fix"]),
	}, true
}

type tasteClaimVerifier func(tv *TasteVector, profile *TasteProfile, scheme string) (string, bool)

var tasteClaimVerifiers = map[string]tasteClaimVerifier{
	"cta_competition": func(tv *TasteVector, p *TasteProfile, _ string) (string, bool) {
		if tv.AboveFoldPrimaryCTACount <= p.Metrics.MaxPrimaryCTAsAboveFold {
			return "", false
		}
		return fmt.Sprintf("verified: %d primary CTAs above fold (max=%d)", tv.AboveFoldPrimaryCTACount, p.Metrics.MaxPrimaryCTAsAboveFold), true
	},
	"dark_bright_island": func(tv *TasteVector, p *TasteProfile, scheme string) (string, bool) {
		if !strings.EqualFold(scheme, "dark") || tv.DarkBrightIslandRatio <= p.Metrics.MaxDarkBrightIslandRatio {
			return "", false
		}
		return fmt.Sprintf("verified: dark_bright_island_ratio=%.3f (> %.3f)", tv.DarkBrightIslandRatio, p.Metrics.MaxDarkBrightIslandRatio), true
	},
	"pill_spam": func(tv *TasteVector, p *TasteProfile, _ string) (string, bool) {
		if tv.MaxPillsPerCard <= p.Metrics.MaxPillsPerCard {
			return "", false
		}
		return fmt.Sprintf("verified: max_pills_per_card=%d (> %d)", tv.MaxPillsPerCard, p.Metrics.MaxPillsPerCard), true
	},
	"nested_cards": func(tv *TasteVector, p *TasteProfile, _ string) (string, bool) {
		if tv.MaxNestedCardDepth <= p.Metrics.MaxNestedCardDepth {
			return "", false
		}
		return fmt.Sprintf("verified: max_nested_card_depth=%d (> %d)", tv.MaxNestedCardDepth, p.Metrics.MaxNestedCardDepth), true
	},
	"flat_type_hierarchy": func(tv *TasteVector, p *TasteProfile, _ string) (string, bool) {
		if !isFlatTypeHierarchy(tv, p.Metrics) {
			return "", false
		}
		return fmt.Sprintf("verified: heading_body_ratio=%.2f (< %.2f, weight_delta=%.0f)", tv.HeadingBodyRatio, p.Metrics.HeadingBodyRatio.Min, tv.HeadingWeightDelta), true
	},
	"merged_surface_elevation": func(tv *TasteVector, p *TasteProfile, _ string) (string, bool) {
		if !isWeakSurfaceSeparation(tv, p.Metrics) {
			return "", false
		}
		return fmt.Sprintf("verified: min_effective_surface_sep=%.3f (< %.3f)", tv.MinEffectiveSurfaceSep, p.Metrics.MinEffectiveSurfaceSep), true
	},
	"near_miss_alignment": func(tv *TasteVector, p *TasteProfile, _ string) (string, bool) {
		if tv.NearMissXAlignCount <= p.Metrics.MaxNearMissXAlign {
			return "", false
		}
		return fmt.Sprintf("verified: near_miss_x_align_count=%d (> %d)", tv.NearMissXAlignCount, p.Metrics.MaxNearMissXAlign), true
	},
	"template_saas_trifecta": func(tv *TasteVector, _ *TasteProfile, _ string) (string, bool) {
		if !tv.TemplateTrifecta {
			return "", false
		}
		return "verified: centered hero + equal cards + flat stat-card row trifecta", true
	},
	"decorative_gradient_hero": func(tv *TasteVector, _ *TasteProfile, _ string) (string, bool) {
		if !tv.GradientHeroNoArtifact {
			return "", false
		}
		return "verified: tall gradient hero with zero concrete artifact", true
	},
	"uniform_card_monotony": func(tv *TasteVector, _ *TasteProfile, _ string) (string, bool) {
		if !tv.UniformCardMonotony {
			return "", false
		}
		return "verified: uniform text-only card wall covering >55% of main", true
	},
	"excessive_chrome_chroma": func(tv *TasteVector, p *TasteProfile, _ string) (string, bool) {
		if tv.ChromeChromaShare <= p.Metrics.MaxChromeChromaShare {
			return "", false
		}
		return fmt.Sprintf("verified: chrome_chroma_share=%.3f (> %.3f)", tv.ChromeChromaShare, p.Metrics.MaxChromeChromaShare), true
	},
	"rainbow_chrome_palette": func(tv *TasteVector, p *TasteProfile, _ string) (string, bool) {
		if tv.ChromeHueClusters <= p.Metrics.MaxAccentHues {
			return "", false
		}
		return fmt.Sprintf("verified: chrome_hue_clusters=%d (> %d)", tv.ChromeHueClusters, p.Metrics.MaxAccentHues), true
	},
	"asymmetric_right_void": func(tv *TasteVector, p *TasteProfile, _ string) (string, bool) {
		if tv.RightEmptyRailRatio <= p.Metrics.MaxRightEmptyRailRatio {
			return "", false
		}
		return fmt.Sprintf("verified: right_empty_rail_ratio=%.3f (> %.3f)", tv.RightEmptyRailRatio, p.Metrics.MaxRightEmptyRailRatio), true
	},
	"low_apca_contrast": func(tv *TasteVector, p *TasteProfile, _ string) (string, bool) {
		measured, targetStr, low := worstLowAPCA(tv, p.Metrics)
		if !low {
			return "", false
		}
		return fmt.Sprintf("verified: low contrast APCA Lc=%.1f (target %s)", measured, targetStr), true
	},
	"wide_prose_measure": func(tv *TasteVector, p *TasteProfile, _ string) (string, bool) {
		if tv.MaxProseCharsPerLine <= p.Metrics.MaxProseCharsPerLine {
			return "", false
		}
		return fmt.Sprintf("verified: max_prose_chars_per_line=%.0f (> %.0f)", tv.MaxProseCharsPerLine, p.Metrics.MaxProseCharsPerLine), true
	},
	"card_footer_stagger": func(tv *TasteVector, _ *TasteProfile, _ string) (string, bool) {
		if tv.CardFooterStaggerCount == 0 {
			return "", false
		}
		return fmt.Sprintf("verified: %d card row(s) with staggered footer baselines", tv.CardFooterStaggerCount), true
	},
}

// VerifyTasteClaim checks whether a Tier 2 TASTE claim is corroborated by TasteVector telemetry.
func VerifyTasteClaim(metric string, snap *PageSnapshot, profile *TasteProfile) (string, bool) {
	if snap == nil || snap.Taste == nil {
		return "", false
	}
	if profile == nil {
		profile, _ = BuiltinTasteProfile("default-product")
	}
	key := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(metric)), "taste.")
	fn, ok := tasteClaimVerifiers[key]
	if !ok {
		return "", false
	}
	return fn(snap.Taste, profile, snap.Scheme)
}

func parseLooseKeyValues(s string) map[string]string {
	out := map[string]string{}
	keys := []string{"metric=", "node=", "category=", "reason=", "fix="}
	type pos struct {
		idx int
		key string
	}
	var found []pos
	for _, k := range keys {
		if i := strings.Index(s, k); i >= 0 {
			found = append(found, pos{idx: i, key: strings.TrimSuffix(k, "=")})
		}
	}
	for i := 0; i < len(found); i++ {
		for j := i + 1; j < len(found); j++ {
			if found[j].idx < found[i].idx {
				found[i], found[j] = found[j], found[i]
			}
		}
	}
	for i, f := range found {
		start := f.idx + len(f.key) + 1
		end := len(s)
		if i+1 < len(found) {
			end = found[i+1].idx
		}
		out[f.key] = strings.TrimSpace(s[start:end])
	}
	return out
}
