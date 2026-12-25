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

// LLMConfig configures optional Tier 2 BYO-LLM ("System 2") escalation.
// Only pages flagged as ESCALATE (or when AlwaysEscalate is set) are sent.
type LLMConfig struct {
	Endpoint     string // e.g. https://api.openai.com/v1/chat/completions or http://127.0.0.1:11434/v1/chat/completions
	Model        string // e.g. gpt-4o-mini, claude-3-5-sonnet-latest, qwen2.5-vl
	APIKey       string // resolved from env (never written to reports)
	Provider     string // "openai" (default, OpenAI-compatible) or "anthropic"
	IncludeImage bool   // attach viewport PNG screenshot as vision input when available
	Timeout      time.Duration
	Client       *http.Client
}

// Enabled reports whether a BYO-LLM endpoint and model are configured.
func (c LLMConfig) Enabled() bool {
	return strings.TrimSpace(c.Endpoint) != "" && strings.TrimSpace(c.Model) != ""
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
	apiKey := os.Getenv(keyEnv)
	return LLMConfig{
		Endpoint:     strings.TrimSpace(endpoint),
		Model:        strings.TrimSpace(model),
		APIKey:       strings.TrimSpace(apiKey),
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
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: cfg.Timeout}
	}
	return &BYOLLMAuditor{cfg: cfg}
}

// AuditLayout sends the masked layout prompt (and optional PNG screenshot) to the user's LLM
// and demands strict audit-output-v1 output so the deterministic Go verifier still gates it.
func (a *BYOLLMAuditor) AuditLayout(ctx context.Context, prompt string, snap *PageSnapshot) (NeuralAuditResult, error) {
	if !a.cfg.Enabled() {
		return NeuralAuditResult{}, errors.New("byo-llm not configured")
	}
	t0 := time.Now()
	userPrompt := "Review this GoFastr page layout snapshot and reply ONLY in strict audit-output-v1 format:\n" +
		"  PASS: <short reason>\n" +
		"  or\n" +
		"  ISSUE:\n" +
		"  rule=<" + strings.Join(CanonicalRuleIDs(), "|") + "> node=<$NODEk|none> severity=<high|medium|low> reason=<short reason>\n\n" +
		prompt

	var text string
	var err error
	switch a.cfg.Provider {
	case "anthropic":
		text, err = a.callAnthropic(ctx, userPrompt, snap)
	default:
		text, err = a.callOpenAICompat(ctx, userPrompt, snap)
	}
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

func (a *BYOLLMAuditor) callOpenAICompat(ctx context.Context, userPrompt string, snap *PageSnapshot) (string, error) {
	var userContent any = userPrompt
	if a.cfg.IncludeImage && snap != nil && len(snap.ScreenshotPNG) > 0 {
		b64 := base64.StdEncoding.EncodeToString(snap.ScreenshotPNG)
		userContent = []map[string]any{
			{"type": "text", "text": userPrompt},
			{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + b64}},
		}
	}
	payload := map[string]any{
		"model":       a.cfg.Model,
		"temperature": 0.0,
		"max_tokens":  220,
		"messages": []map[string]any{
			{"role": "system", "content": SystemPrompt},
			{"role": "user", "content": userContent},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if a.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+a.cfg.APIKey)
	}
	resp, err := a.cfg.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("byo-llm status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Choices []struct {
			Message struct {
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
	return out.Choices[0].Message.Content, nil
}

func (a *BYOLLMAuditor) callAnthropic(ctx context.Context, userPrompt string, snap *PageSnapshot) (string, error) {
	content := []map[string]any{
		{"type": "text", "text": userPrompt},
	}
	if a.cfg.IncludeImage && snap != nil && len(snap.ScreenshotPNG) > 0 {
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
		"max_tokens":  220,
		"temperature": 0.0,
		"system":      SystemPrompt,
		"messages": []map[string]any{
			{"role": "user", "content": content},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	if a.cfg.APIKey != "" {
		req.Header.Set("x-api-key", a.cfg.APIKey)
	}
	resp, err := a.cfg.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("byo-llm anthropic status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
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

// TasteContactSheetCritic is an optional interface implemented by BYOLLMAuditor
// to run relative pairwise top-3 visual taste critique over a composite contact sheet.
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

// AuditTasteContactSheet sends a single composite contact-sheet PNG to the configured BYO-LLM
// and strictly splits verifier-grounded measurable TASTE findings from qualitative CritiqueNotes.
func (a *BYOLLMAuditor) AuditTasteContactSheet(ctx context.Context, sheetPNG []byte, tileLabels []string, profile *TasteProfile, snap *PageSnapshot, mask *NodeMask) ([]AuditFinding, []CritiqueNote, AuditTrace, error) {
	if !a.cfg.Enabled() {
		return nil, nil, AuditTrace{}, errors.New("byo-llm not configured")
	}
	if profile == nil {
		profile, _ = BuiltinTasteProfile("default-product")
	}
	t0 := time.Now()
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

	// Reuse the existing OpenAI/Anthropic transport with the composite contact-sheet PNG.
	sheetSnap := &PageSnapshot{ScreenshotPNG: sheetPNG}
	origInclude := a.cfg.IncludeImage
	a.cfg.IncludeImage = true
	var raw string
	var err error
	switch a.cfg.Provider {
	case "anthropic":
		raw, err = a.callAnthropicWithSystem(ctx, tasteCriticSystemPrompt, sb.String(), sheetSnap)
	default:
		raw, err = a.callOpenAICompatWithSystem(ctx, tasteCriticSystemPrompt, sb.String(), sheetSnap)
	}
	a.cfg.IncludeImage = origInclude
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

func (a *BYOLLMAuditor) callOpenAICompatWithSystem(ctx context.Context, systemPrompt, userPrompt string, snap *PageSnapshot) (string, error) {
	var userContent any = userPrompt
	if a.cfg.IncludeImage && snap != nil && len(snap.ScreenshotPNG) > 0 {
		b64 := base64.StdEncoding.EncodeToString(snap.ScreenshotPNG)
		userContent = []map[string]any{
			{"type": "text", "text": userPrompt},
			{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + b64}},
		}
	}
	payload := map[string]any{
		"model":       a.cfg.Model,
		"temperature": 0.0,
		"max_tokens":  320,
		"messages": []map[string]any{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userContent},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if a.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+a.cfg.APIKey)
	}
	resp, err := a.cfg.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("byo-llm status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Choices []struct {
			Message struct {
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
	return out.Choices[0].Message.Content, nil
}

func (a *BYOLLMAuditor) callAnthropicWithSystem(ctx context.Context, systemPrompt, userPrompt string, snap *PageSnapshot) (string, error) {
	content := []map[string]any{
		{"type": "text", "text": userPrompt},
	}
	if a.cfg.IncludeImage && snap != nil && len(snap.ScreenshotPNG) > 0 {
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
		"max_tokens":  320,
		"temperature": 0.0,
		"system":      systemPrompt,
		"messages": []map[string]any{
			{"role": "user", "content": content},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	if a.cfg.APIKey != "" {
		req.Header.Set("x-api-key", a.cfg.APIKey)
	}
	resp, err := a.cfg.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("byo-llm anthropic status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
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

// parseAndVerifyTasteCritique enforces the verifier split:
//   - TASTE: lines MUST be grounded against measured TasteVector telemetry (+ valid $NODEk if given).
//   - NOTE: lines land in non-blocking CritiqueNotes tagged stage=byo_llm_unverified.
func parseAndVerifyTasteCritique(raw string, profile *TasteProfile, snap *PageSnapshot, mask *NodeMask) ([]AuditFinding, []CritiqueNote, int) {
	var findings []AuditFinding
	var notes []CritiqueNote
	rejected := 0
	hash := ""
	if snap != nil {
		hash = snap.LayoutHash()
	}

	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(strings.ToUpper(line), "PASS:") {
			continue
		}
		if strings.HasPrefix(line, "TASTE:") {
			kv := parseLooseKeyValues(strings.TrimSpace(strings.TrimPrefix(line, "TASTE:")))
			metric := strings.ToLower(strings.TrimSpace(kv["metric"]))
			nodeSlot := strings.TrimSpace(kv["node"])
			reason := strings.TrimSpace(kv["reason"])
			fix := strings.TrimSpace(kv["fix"])
			selector := ""
			if nodeSlot != "" && nodeSlot != "none" && mask != nil {
				node, _, ok := mask.LookupNode(nodeSlot)
				if !ok {
					rejected++
					continue
				}
				selector = node.Selector
			}
			evidence, ok := VerifyTasteClaim(metric, snap, profile)
			if !ok {
				rejected++
				continue
			}
			if len(findings) >= 3 {
				continue
			}
			findings = append(findings, AuditFinding{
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
				Summary:        nonEmpty(reason, "Contact-sheet critic flagged "+metric),
				Evidence:       evidence,
				FixHint:        nonEmpty(fix, "Refine this element to match the active Taste Profile."),
				Stage:          StageBYOLLM,
				Confidence:     0.85,
				LayoutHash:     hash,
				ScreenshotPath: snap.ScreenshotPath,
			})
			continue
		}
		if strings.HasPrefix(line, "NOTE:") {
			kv := parseLooseKeyValues(strings.TrimSpace(strings.TrimPrefix(line, "NOTE:")))
			reason := strings.TrimSpace(kv["reason"])
			if reason == "" {
				continue
			}
			if len(notes) >= 3 {
				continue
			}
			notes = append(notes, CritiqueNote{
				Stage:    StageBYOLLMUnverified,
				Category: nonEmpty(strings.TrimSpace(kv["category"]), "craft"),
				Summary:  reason,
				FixHint:  strings.TrimSpace(kv["fix"]),
			})
		}
	}
	return findings, notes, rejected
}

// VerifyTasteClaim checks whether a Tier 2 LLM measurable TASTE claim is corroborated
// by measured Tier 0.5 TasteVector telemetry. Rejects hallucinated claims.
func VerifyTasteClaim(metric string, snap *PageSnapshot, profile *TasteProfile) (string, bool) {
	if snap == nil || snap.Taste == nil {
		return "", false
	}
	tv := snap.Taste
	if profile == nil {
		profile, _ = BuiltinTasteProfile("default-product")
	}
	m := profile.Metrics
	switch strings.TrimPrefix(strings.ToLower(strings.TrimSpace(metric)), "taste.") {
	case "cta_competition":
		if tv.AboveFoldPrimaryCTACount <= m.MaxPrimaryCTAsAboveFold {
			return "", false
		}
		return fmt.Sprintf("verified: %d primary CTAs above fold (max=%d)", tv.AboveFoldPrimaryCTACount, m.MaxPrimaryCTAsAboveFold), true
	case "dark_bright_island":
		if !strings.EqualFold(snap.Scheme, "dark") || tv.DarkBrightIslandRatio <= m.MaxDarkBrightIslandRatio {
			return "", false
		}
		return fmt.Sprintf("verified: dark_bright_island_ratio=%.3f (> %.3f)", tv.DarkBrightIslandRatio, m.MaxDarkBrightIslandRatio), true
	case "pill_spam":
		if tv.MaxPillsPerCard <= m.MaxPillsPerCard {
			return "", false
		}
		return fmt.Sprintf("verified: max_pills_per_card=%d (> %d)", tv.MaxPillsPerCard, m.MaxPillsPerCard), true
	case "nested_cards":
		if tv.MaxNestedCardDepth <= m.MaxNestedCardDepth {
			return "", false
		}
		return fmt.Sprintf("verified: max_nested_card_depth=%d (> %d)", tv.MaxNestedCardDepth, m.MaxNestedCardDepth), true
	case "flat_type_hierarchy":
		if tv.HeadingBodyRatio <= 0 || tv.HeadingBodyRatio >= m.HeadingBodyRatio.Min {
			return "", false
		}
		return fmt.Sprintf("verified: heading_body_ratio=%.2f (< %.2f)", tv.HeadingBodyRatio, m.HeadingBodyRatio.Min), true
	case "merged_surface_elevation":
		if tv.WeakSurfaceSepCount == 0 && tv.MinEffectiveSurfaceSep >= m.MinEffectiveSurfaceSep {
			return "", false
		}
		return fmt.Sprintf("verified: min_effective_surface_sep=%.3f (< %.3f)", tv.MinEffectiveSurfaceSep, m.MinEffectiveSurfaceSep), true
	case "near_miss_alignment":
		if tv.NearMissXAlignCount <= m.MaxNearMissXAlign {
			return "", false
		}
		return fmt.Sprintf("verified: near_miss_x_align_count=%d (> %d)", tv.NearMissXAlignCount, m.MaxNearMissXAlign), true
	case "template_saas_trifecta":
		if !tv.TemplateTrifecta {
			return "", false
		}
		return "verified: centered hero + equal cards + flat stat-card row trifecta", true
	case "decorative_gradient_hero":
		if !tv.GradientHeroNoArtifact {
			return "", false
		}
		return "verified: tall gradient hero with zero concrete artifact", true
	case "uniform_card_monotony":
		if !tv.UniformCardMonotony {
			return "", false
		}
		return "verified: uniform text-only card wall covering >55% of main", true
	case "excessive_chrome_chroma":
		if tv.ChromeChromaShare <= m.MaxChromeChromaShare {
			return "", false
		}
		return fmt.Sprintf("verified: chrome_chroma_share=%.3f (> %.3f)", tv.ChromeChromaShare, m.MaxChromeChromaShare), true
	case "rainbow_chrome_palette":
		if tv.ChromeHueClusters <= m.MaxAccentHues {
			return "", false
		}
		return fmt.Sprintf("verified: chrome_hue_clusters=%d (> %d)", tv.ChromeHueClusters, m.MaxAccentHues), true
	case "asymmetric_right_void":
		if tv.RightEmptyRailRatio <= m.MaxRightEmptyRailRatio {
			return "", false
		}
		return fmt.Sprintf("verified: right_empty_rail_ratio=%.3f (> %.3f)", tv.RightEmptyRailRatio, m.MaxRightEmptyRailRatio), true
	case "low_apca_contrast":
		if tv.LowContrastTextCount == 0 {
			return "", false
		}
		return fmt.Sprintf("verified: %d low-contrast text element(s) (body_lc=%.1f, muted_lc=%.1f)", tv.LowContrastTextCount, tv.MinBodyAPCALc, tv.MinMutedAPCALc), true
	case "wide_prose_measure":
		if tv.MaxProseCharsPerLine <= m.MaxProseCharsPerLine {
			return "", false
		}
		return fmt.Sprintf("verified: max_prose_chars_per_line=%.0f (> %.0f)", tv.MaxProseCharsPerLine, m.MaxProseCharsPerLine), true
	case "card_footer_stagger":
		if tv.CardFooterStaggerCount == 0 {
			return "", false
		}
		return fmt.Sprintf("verified: %d card row(s) with staggered footer baselines", tv.CardFooterStaggerCount), true
	default:
		return "", false
	}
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
	// Sort by position in string.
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
