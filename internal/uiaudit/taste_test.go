package uiaudit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/browserpath"
	"github.com/DonaldMurillo/gofastr/internal/csscolor"
	"github.com/chromedp/chromedp"
)

func makeTestPNG(t *testing.T, w, h int, bg color.RGBA, paint func(img *image.RGBA)) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: bg}, image.Point{}, draw.Src)
	if paint != nil {
		paint(img)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestComputeAPCALcAndOKLabSurfaceSeparation(t *testing.T) {
	// Dark text on light background should yield strong positive Lc (> 95).
	if lc := ComputeAPCALc(0.09, 0.09, 0.11, 1, 1, 1); lc < 95 {
		t.Fatalf("expected dark-on-light APCA Lc >= 95, got %.2f", lc)
	}
	// Light text on dark background should yield strong negative Lc (< -95).
	if lc := ComputeAPCALc(0.96, 0.96, 0.96, 0.04, 0.04, 0.05); lc > -95 {
		t.Fatalf("expected light-on-dark APCA Lc <= -95, got %.2f", lc)
	}
	// Low contrast gray-on-white should be below 55.
	if lc := ComputeAPCALc(0.65, 0.65, 0.65, 1, 1, 1); lc >= 55 {
		t.Fatalf("expected low-contrast APCA Lc < 55, got %.2f", lc)
	}

	// False-positive guard #1: GoFastr DefaultTheme() light mode (#FFFFFF card on #FFFFFF canvas
	// with 1px #E4E4E7 border + shadow) must NOT be penalized as a merged surface.
	lightPayload := &tasteDOMPayload{
		PageBGCSS:   "#ffffff",
		PageTextCSS: "#18181b",
		Surfaces: []tasteSurfaceSample{
			{
				Selector:  "main > div.fui-card",
				BG:        "rgb(255, 255, 255)",
				ParentBG:  "rgb(255, 255, 255)",
				BorderCol: "rgb(212, 212, 216)",
				BorderW:   1,
				HasShadow: true,
				ShadowVal: "0 1px 2px rgba(0,0,0,0.06)",
			},
		},
	}
	lightVec := &TasteVector{DarkElevationMonotonic: true}
	evaluateDOMColorHarmony(lightVec, lightPayload, "light")
	if lightVec.WeakSurfaceSepCount != 0 || lightVec.MinEffectiveSurfaceSep < 0.04 {
		t.Fatalf("DefaultTheme light bordered card false-positived: weak=%d minSep=%.3f", lightVec.WeakSurfaceSepCount, lightVec.MinEffectiveSurfaceSep)
	}

	// True positive: dark mode merged surface (#27272A border on #27272A soft surface over #27272A parent, no shadow).
	darkMerged := &tasteDOMPayload{
		PageBGCSS:   "#09090b",
		PageTextCSS: "#f4f4f5",
		Surfaces: []tasteSurfaceSample{
			{
				Selector:  "main > div.merged-card",
				BG:        "#27272a",
				ParentBG:  "#27272a",
				BorderCol: "#27272a",
				BorderW:   1,
				HasShadow: false,
			},
		},
	}
	darkVec := &TasteVector{DarkElevationMonotonic: true}
	evaluateDOMColorHarmony(darkVec, darkMerged, "dark")
	if darkVec.WeakSurfaceSepCount != 1 || darkVec.MinEffectiveSurfaceSep >= 0.01 {
		t.Fatalf("expected merged dark surface to flag weak separation, got weak=%d minSep=%.3f", darkVec.WeakSurfaceSepCount, darkVec.MinEffectiveSurfaceSep)
	}
}

func hasRuleFinding(findings []AuditFinding, ruleID string) bool {
	for _, f := range findings {
		if f.RuleID == ruleID {
			return true
		}
	}
	return false
}

func testCleanTasteVec(hbr, ws, gini float64) *TasteVector {
	return &TasteVector{
		HasDOMTelemetry:          true,
		HasSurfaceSamples:        true,
		HasPixelTelemetry:        true,
		HeadingBodyRatio:         hbr,
		HeadingWeightDelta:       300,
		DistinctFontSizes:        4,
		DistinctFontFamilies:     1,
		MaxProseCharsPerLine:     64,
		WhitespaceRatioAboveFold: ws,
		MaxNestedCardDepth:       1,
		SobelEdgeGini:            gini,
		MinEffectiveSurfaceSep:   0.09,
		MinBodyAPCALc:            90,
		AboveFoldPrimaryCTACount: 1,
	}
}

func testSlopTasteVec(hbr, ws float64, ctas int) *TasteVector {
	return &TasteVector{
		HasDOMTelemetry:          true,
		HasSurfaceSamples:        true,
		HasPixelTelemetry:        true,
		HeadingBodyRatio:         hbr,
		HeadingWeightDelta:       0,
		DistinctFontSizes:        11,
		DistinctFontFamilies:     4,
		MaxProseCharsPerLine:     120,
		WhitespaceRatioAboveFold: ws,
		MaxNestedCardDepth:       3,
		SobelEdgeGini:            0.05,
		MinEffectiveSurfaceSep:   0.005,
		WeakSurfaceSepCount:      3,
		MinBodyAPCALc:            32,
		NearMissXAlignCount:      6,
		AboveFoldPrimaryCTACount: ctas,
		TemplateTrifecta:         true,
		GradientHeroNoArtifact:   true,
	}
}

func TestAnalyzeScreenshotPixelsMasksMediaAndRespectsBrutalPreset(t *testing.T) {
	darkPNG := makeTestPNG(t, 800, 600, color.RGBA{9, 9, 11, 255}, func(img *image.RGBA) {
		draw.Draw(img, image.Rect(200, 100, 600, 400), &image.Uniform{C: color.RGBA{255, 255, 255, 255}}, image.Point{}, draw.Src)
	})

	unmasked, err := AnalyzeScreenshotPixels(darkPNG, 800, 600, "dark", "", nil)
	if err != nil {
		t.Fatalf("AnalyzeScreenshotPixels unmasked: %v", err)
	}
	if unmasked.DarkBrightIslandRatio < 0.20 {
		t.Fatalf("expected unmasked dark bright island >= 0.20, got %.3f", unmasked.DarkBrightIslandRatio)
	}

	masked, err := AnalyzeScreenshotPixels(darkPNG, 800, 600, "dark", "", []TasteMediaMask{
		{X: 195, Y: 95, Width: 410, Height: 310, Kind: "media"},
	})
	if err != nil {
		t.Fatalf("AnalyzeScreenshotPixels masked: %v", err)
	}
	if masked.DarkBrightIslandRatio > 0.005 {
		t.Fatalf("masked media polluted DarkBrightIslandRatio: got %.3f", masked.DarkBrightIslandRatio)
	}

	brutalPNG := makeTestPNG(t, 800, 600, color.RGBA{255, 255, 255, 255}, func(img *image.RGBA) {
		draw.Draw(img, image.Rect(40, 40, 760, 240), &image.Uniform{C: color.RGBA{255, 214, 10, 255}}, image.Point{}, draw.Src)
	})
	brutalPx, err := AnalyzeScreenshotPixels(brutalPNG, 800, 600, "light", "#FFD60A", nil)
	if err != nil {
		t.Fatalf("AnalyzeScreenshotPixels brutal: %v", err)
	}
	if brutalPx.ChromeChromaShare < 0.20 || brutalPx.ChromeChromaShare > 0.40 {
		t.Fatalf("unexpected brutal chrome chroma share: %.3f", brutalPx.ChromeChromaShare)
	}
	snap := &PageSnapshot{
		Context:  PageContext{Path: "/", PageKind: "custom"},
		Viewport: ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
		Taste: &TasteVector{
			HasPixelTelemetry:        true,
			WhitespaceRatioAboveFold: 0.50,
			SobelEdgeGini:            0.30,
			ChromeChromaShare:        brutalPx.ChromeChromaShare,
			ChromeHueClusters:        1,
		},
	}
	brutalProf, _ := BuiltinTasteProfile("brutal")
	swissProf, _ := BuiltinTasteProfile("swiss-editorial")
	_, brutalFindings := EvaluateTasteProfile(snap, nil, brutalProf, nil)
	if hasRuleFinding(brutalFindings, "taste.excessive_chrome_chroma") {
		t.Fatalf("brutal preset falsely flagged theme.Brutal() chroma share %.3f", brutalPx.ChromeChromaShare)
	}
	_, swissFindings := EvaluateTasteProfile(snap, nil, swissProf, nil)
	if !hasRuleFinding(swissFindings, "taste.excessive_chrome_chroma") {
		t.Fatalf("swiss-editorial preset should have flagged %.3f chrome chroma share", brutalPx.ChromeChromaShare)
	}

	rightVoidPNG := makeTestPNG(t, 1280, 900, color.RGBA{255, 255, 255, 255}, func(img *image.RGBA) {
		draw.Draw(img, image.Rect(20, 120, 600, 820), &image.Uniform{C: color.RGBA{30, 30, 36, 255}}, image.Point{}, draw.Src)
	})
	rvPx, err := AnalyzeScreenshotPixels(rightVoidPNG, 1280, 900, "light", "", nil)
	if err != nil {
		t.Fatalf("AnalyzeScreenshotPixels rightVoid: %v", err)
	}
	if rvPx.RightEmptyRailRatio < 0.35 {
		t.Fatalf("expected right empty rail >= 0.35, got %.3f", rvPx.RightEmptyRailRatio)
	}
}

func assertTasteProfileYAMLAndLayoutHash(t *testing.T) {
	t.Helper()
	yamlDoc := `ui_audit:
  profile: swiss-editorial
  density: spacious
  preferred_recipes:
    - "Editorial split header with 68ch prose"
  taste_metrics:
    whitespace_ratio: [0.42, 0.78]
    max_accent_hues: 2
  anchors:
    golden: anchors/golden.png
    anti_golden: anchors/anti.png
  thresholds:
    table_clip_min_viewport_px: 768
`
	rs, err := ParseRuleSetYAML("gofastr.settings.yml", []byte(yamlDoc))
	if err != nil {
		t.Fatalf("ParseRuleSetYAML with taste profile failed: %v", err)
	}
	if rs.Taste == nil || rs.Taste.Name != "swiss-editorial" || rs.Taste.Density != "spacious" {
		t.Fatalf("unexpected decoded taste profile: %+v", rs.Taste)
	}
	if rs.Taste.Metrics.WhitespaceRatio.Min != 0.42 || rs.Taste.Anchors.Golden != "anchors/golden.png" {
		t.Fatalf("unexpected metrics/anchors: %+v", rs.Taste)
	}
	if _, err := ParseRuleSetYAML("bad.yml", []byte("ui_audit:\n  profile: nonexistent-preset\n")); err == nil {
		t.Fatalf("expected unknown taste preset to fail validation")
	}

	snap := &PageSnapshot{
		Context:  PageContext{Path: "/orders", PageKind: "entity_list"},
		Viewport: ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
	}
	hBefore := snap.LayoutHash()
	snap.Taste = &TasteVector{HasDOMTelemetry: true, HeadingBodyRatio: 1.1, MaxNestedCardDepth: 3, TemplateTrifecta: true}
	if hAfter := snap.LayoutHash(); hBefore != hAfter {
		t.Fatalf("LayoutHash changed when TasteVector mutated: %s != %s", hBefore, hAfter)
	}
}

func TestTasteProfileYAMLAndBradleyTerryTrainScoreEscalate(t *testing.T) {
	assertTasteProfileYAMLAndLayoutHash(t)

	pairsPath := filepath.Join(t.TempDir(), "pairs.jsonl")
	rawPairs := []TastePair{
		{AppID: "appA", Better: testCleanTasteVec(2.2, 0.50, 0.35), Worse: testSlopTasteVec(1.1, 0.14, 4)},
		{AppID: "appA", Better: testCleanTasteVec(2.0, 0.46, 0.32), Worse: testSlopTasteVec(1.0, 0.12, 5)},
		{AppID: "appB", Better: testCleanTasteVec(2.4, 0.54, 0.38), Worse: testSlopTasteVec(1.15, 0.16, 4)},
		{AppID: "appB", Better: testCleanTasteVec(1.9, 0.48, 0.30), Worse: testSlopTasteVec(1.05, 0.10, 3)},
		{AppID: "appC", Better: testCleanTasteVec(2.1, 0.52, 0.36), Worse: testSlopTasteVec(1.12, 0.15, 4)},
		{AppID: "appC", Better: testCleanTasteVec(2.3, 0.49, 0.33), Worse: testSlopTasteVec(1.08, 0.11, 5)},
	}
	for _, p := range rawPairs {
		if err := AppendTastePair(pairsPath, p); err != nil {
			t.Fatalf("AppendTastePair: %v", err)
		}
	}
	loadedPairs, err := LoadTastePairs(pairsPath)
	if err != nil || len(loadedPairs) != len(rawPairs) {
		t.Fatalf("LoadTastePairs: got %d err=%v", len(loadedPairs), err)
	}

	model, report, err := TrainBradleyTerry(loadedPairs, TrainBTOpts{Lambda: 0.5, Folds: 5})
	if err != nil {
		t.Fatalf("TrainBradleyTerry: %v", err)
	}
	if report.ValSplitMethod != "app_grouped_cv" || report.DistinctApps != 3 {
		t.Fatalf("expected app_grouped_cv across 3 apps, got %+v", report)
	}
	if report.ValAccuracy < 0.95 {
		t.Fatalf("expected app-grouped val accuracy >= 0.95 on separable pairs, got %.2f", report.ValAccuracy)
	}
	if prob := model.PredictPairProb(testCleanTasteVec(2.1, 0.50, 0.34), testSlopTasteVec(1.1, 0.13, 4), nil); prob < 0.80 {
		t.Fatalf("expected P(clean > slop) >= 0.80, got %.3f", prob)
	}

	d := len(TasteFeatureNames())
	posW := make([]float64, d)
	negW := make([]float64, d)
	posW[0] = 2.0
	negW[0] = -2.0
	disagreeModel := &BradleyTerryModel{
		Version:      "test",
		FeatureNames: TasteFeatureNames(),
		Means:        make([]float64, d),
		Stds:         ones(d),
		BaseWeights:  make([]float64, d),
		Ensemble:     [][]float64{posW, negW, posW, negW, posW},
	}
	res := disagreeModel.Score(testCleanTasteVec(3.0, 0.5, 0.3), nil)
	if !res.Escalate {
		t.Fatalf("expected ensemble disagreement to set Escalate=true (std=%.1f)", res.EnsembleStd)
	}
}

func TestContactSheetBuilderAndTier2CriticVerifierSplit(t *testing.T) {
	p1 := makeTestPNG(t, 640, 450, color.RGBA{250, 250, 252, 255}, nil)
	p2 := makeTestPNG(t, 640, 450, color.RGBA{18, 18, 22, 255}, nil)
	p3 := makeTestPNG(t, 390, 844, color.RGBA{245, 245, 248, 255}, nil)
	sheetPNG, err := BuildContactSheet([]ContactTile{
		{Label: "DESKTOP-LIGHT", PNG: p1},
		{Label: "DESKTOP-DARK", PNG: p2},
		{Label: "MOBILE-LIGHT", PNG: p3},
	})
	if err != nil {
		t.Fatalf("BuildContactSheet: %v", err)
	}
	decoded, err := png.Decode(bytes.NewReader(sheetPNG))
	if err != nil {
		t.Fatalf("decode composite contact sheet: %v", err)
	}
	if decoded.Bounds().Dx() < 1200 || decoded.Bounds().Dy() < 300 {
		t.Fatalf("unexpected contact sheet dimensions: %v", decoded.Bounds())
	}

	// Mock OpenAI-compatible vision endpoint returning:
	//  - 1 TRUE measurable TASTE claim (cta_competition: 4 > 2) -> accepted as StageBYOLLM advisory finding
	//  - 1 HALLUCINATED measurable TASTE claim (dark_bright_island on light page) -> REJECTED by verifier!
	//  - 1 qualitative NOTE (domain_mismatch) -> routed into CritiqueNotes (stage=byo_llm_unverified)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": strings.Join([]string{
						"TASTE: metric=cta_competition node=$NODE0 reason=Four competing primary CTAs above the fold fix=Keep one primary filled CTA and demote secondary actions.",
						"TASTE: metric=dark_bright_island node=none reason=Bright island in dark mode fix=Fix dark background.",
						"NOTE: category=domain_mismatch reason=Visual tone feels slightly cold for a craft studio fix=Warm neutral borders slightly.",
					}, "\n"),
				},
			}},
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	noImgCritic := NewBYOLLMAuditor(LLMConfig{
		Endpoint:     srv.URL,
		Model:        "mock-vision",
		Provider:     "openai",
		IncludeImage: false,
	})
	critic := NewBYOLLMAuditor(LLMConfig{
		Endpoint:     srv.URL,
		Model:        "mock-vision",
		Provider:     "openai",
		IncludeImage: true,
	})
	snap := &PageSnapshot{
		Context:  PageContext{Path: "/", PageKind: "custom"},
		Viewport: ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
		Nodes: []LayoutNode{
			{Selector: "main > button.primary", Tag: "button", Kind: "button", Rect: DOMRect{X: 40, Y: 120, Width: 140, Height: 40}},
		},
		Taste: &TasteVector{
			HasDOMTelemetry:          true,
			AboveFoldPrimaryCTACount: 4,
			DarkBrightIslandRatio:    0,
		},
	}
	_, mask := MaskLayoutSnapshot(snap)
	prof, _ := BuiltinTasteProfile("default-product")
	skipF, skipN, skipTr, skipErr := noImgCritic.AuditTasteContactSheet(context.Background(), sheetPNG, []string{"DESKTOP-LIGHT"}, prof, snap, mask)
	if skipErr != nil || len(skipF) != 0 || len(skipN) != 0 || !strings.Contains(skipTr.Decision, "SKIPPED") {
		t.Fatalf("expected contact sheet critic to skip when IncludeImage=false, got f=%+v n=%+v tr=%+v err=%v", skipF, skipN, skipTr, skipErr)
	}
	findings, notes, trace, err := critic.AuditTasteContactSheet(context.Background(), sheetPNG, []string{"DESKTOP-LIGHT", "DESKTOP-DARK", "MOBILE-LIGHT"}, prof, snap, mask)
	if err != nil {
		t.Fatalf("AuditTasteContactSheet: %v", err)
	}
	if len(findings) != 1 || findings[0].RuleID != "taste.cta_competition" || !findings[0].Advisory {
		t.Fatalf("expected 1 verified advisory cta_competition finding (and hallucinated dark_bright_island rejected), got %+v (trace=%+v)", findings, trace)
	}
	if len(notes) != 1 || notes[0].Stage != StageBYOLLMUnverified || notes[0].Category != "domain_mismatch" {
		t.Fatalf("expected 1 unverified qualitative CritiqueNote, got %+v", notes)
	}
}

func TestHTTPVisionEmbedderAndLateFusionDisagreementEscalate(t *testing.T) {
	// Fit a tiny per-scheme mean-centered linear probe over 4-D embeddings.
	probe, err := TrainVisionLinearProbe([]VisionPair{
		{Scheme: "light", Better: []float64{1, 0, 0, 0}, Worse: []float64{-1, 0, 0, 0}},
		{Scheme: "light", Better: []float64{0.9, 0.1, 0, 0}, Worse: []float64{-0.9, -0.1, 0, 0}},
		{Scheme: "dark", Better: []float64{1, 1, 0, 0}, Worse: []float64{-1, 1, 0, 0}},
	}, 0.5)
	if err != nil {
		t.Fatalf("TrainVisionLinearProbe: %v", err)
	}
	// Make weights strong so low-craft vision vector produces a clearly low score (< 25).
	probe.Weights = []float64{4.0, 0, 0, 0}
	probe.Bias = 0.0

	// Mock local SigLIP/MobileCLIP sidecar returning a poor-craft visual embedding.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"embedding": []float64{-1.0, 0, 0, 0},
		})
	}))
	defer srv.Close()

	embedder := NewHTTPVisionEmbedder(VisionConfig{Endpoint: srv.URL, Model: "siglip-base"})
	pngBytes := makeTestPNG(t, 320, 200, color.RGBA{255, 255, 255, 255}, nil)
	emb, err := embedder.EmbedImage(context.Background(), pngBytes)
	if err != nil {
		t.Fatalf("EmbedImage: %v", err)
	}
	vScore, err := probe.Score(emb, "light")
	if err != nil {
		t.Fatalf("probe.Score: %v", err)
	}
	if vScore > 25 {
		t.Fatalf("expected low vision score < 25, got %.1f", vScore)
	}

	// Tier 1a stats says 82/100, Tier 1b vision says <25/100 -> disagreement must trigger ESCALATE!
	assessment := &TasteAssessment{Profile: "default-product", Score: 82.0, Confidence: 0.92}
	FuseTasteAndVision(assessment, vScore)
	if !assessment.Escalate || assessment.VisionScore == nil {
		t.Fatalf("expected Tier 1a/1b disagreement to trigger Escalate=true, got %+v", assessment)
	}
}

func TestLiveBrowserTasteEngineCleanVsSlopAdvisoryOnly(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/clean", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			:root { --color-primary: #2563eb; }
			body { margin: 0; font-family: system-ui, sans-serif; font-size: 16px; line-height: 1.5; background: #ffffff; color: #18181b; }
			main { max-width: 960px; margin: 0 auto; padding: 48px 32px; }
			h1 { font-size: 36px; font-weight: 700; line-height: 1.15; margin: 0 0 16px; }
			p { max-width: 64ch; color: #3f3f46; }
			.fui-card { background: #ffffff; border: 1px solid #d4d4d8; box-shadow: 0 1px 2px rgba(0,0,0,0.06); padding: 24px; border-radius: 8px; margin-top: 24px; }
			.fui-btn-primary { background: #2563eb; color: #ffffff; border: 0; padding: 10px 18px; border-radius: 6px; font-weight: 600; }
		</style></head><body><main>
			<h1>Studio Ledger</h1>
			<p>Clear typographic scale, bordered white-on-white surface elevation, and a single focal primary action.</p>
			<button class="fui-btn-primary" data-variant="primary">Create Entry</button>
			<div class="fui-card" data-cui-comp="ui-card"><h2>Recent Activity</h2><p>All entries reconciled cleanly across quarters.</p></div>
		</main></body></html>`))
	})
	mux.HandleFunc("/slop", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html data-color-scheme="dark"><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body { margin: 0; font-family: system-ui, sans-serif; font-size: 16px; line-height: 1.5; background: #09090b; color: #f4f4f5; }
			main { max-width: 1100px; margin: 0 auto; padding: 24px; }
			h1 { font-size: 17px; font-weight: 400; margin: 0 0 12px; }
			.fui-card { background: #18181b; border: 1px solid #3f3f46; padding: 16px; margin: 12px 0; }
			.bright-island { background: #ffffff; color: #09090b; width: 520px; height: 260px; padding: 16px; }
			.fui-btn-primary { background: #2563eb; color: #ffffff; border: 0; padding: 8px 14px; margin-right: 8px; }
			.fui-badge { display: inline-block; background: #2563eb; color: #fff; padding: 2px 8px; margin-right: 4px; border-radius: 999px; font-size: 12px; }
		</style></head><body><main>
			<div class="fui-hero--centered" data-cui-comp="ui-hero">
				<h1>Flat Weak Title</h1>
				<button class="fui-btn-primary" data-variant="primary">Action 1</button>
				<button class="fui-btn-primary" data-variant="primary">Action 2</button>
				<button class="fui-btn-primary" data-variant="primary">Action 3</button>
				<button class="fui-btn-primary" data-variant="primary">Action 4</button>
			</div>
			<div class="bright-island">Unthemed bright white box in dark mode</div>
			<div class="fui-card" data-cui-comp="ui-card">
				<span class="fui-badge" data-cui-comp="ui-badge">A</span>
				<span class="fui-badge" data-cui-comp="ui-badge">B</span>
				<span class="fui-badge" data-cui-comp="ui-badge">C</span>
				<span class="fui-badge" data-cui-comp="ui-badge">D</span>
				<span class="fui-badge" data-cui-comp="ui-badge">E</span>
				<div class="fui-card" data-cui-comp="ui-card">Nested card inside card!</div>
			</div>
		</main></body></html>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Run clean light page.
	cleanGraph, err := Run(context.Background(), RunConfig{
		Introspection: IntrospectionOptions{BaseURL: srv.URL, Pages: []string{"/clean"}},
		Viewports:     []ViewportSpec{{Name: "desktop", Width: 1280, Height: 900}},
		Schemes:       []string{"light"},
	})
	if err != nil {
		t.Fatalf("Run /clean: %v", err)
	}
	if cleanGraph.HasBlockingFailures() {
		t.Fatalf("clean page should have zero blocking failures: %s", FormatReport(cleanGraph))
	}
	if len(cleanGraph.Nodes) != 1 || cleanGraph.Nodes[0].Taste == nil {
		t.Fatalf("expected TasteAssessment on /clean node")
	}

	// Run slop dark page.
	slopGraph, err := Run(context.Background(), RunConfig{
		Introspection: IntrospectionOptions{BaseURL: srv.URL, Pages: []string{"/slop"}},
		Viewports:     []ViewportSpec{{Name: "desktop", Width: 1280, Height: 900}},
		Schemes:       []string{"dark"},
	})
	if err != nil {
		t.Fatalf("Run /slop: %v", err)
	}
	// Taste findings MUST stay advisory by default (never fail CI exit code)!
	if slopGraph.HasBlockingFailures() {
		t.Fatalf("taste findings must stay non-blocking advisory by default: %s", FormatReport(slopGraph))
	}
	if len(slopGraph.Nodes) != 1 || slopGraph.Nodes[0].Taste == nil {
		t.Fatalf("expected TasteAssessment on /slop node")
	}
	cleanScore := cleanGraph.Nodes[0].Taste.Score
	slopScore := slopGraph.Nodes[0].Taste.Score
	if slopScore >= cleanScore {
		t.Fatalf("expected /clean taste score (%.1f) > /slop taste score (%.1f)", cleanScore, slopScore)
	}
	if len(slopGraph.Nodes[0].Taste.WeakDecisions) == 0 || len(slopGraph.Nodes[0].Taste.WeakDecisions) > 3 {
		t.Fatalf("expected 1..3 ranked weak decisions on /slop, got %d", len(slopGraph.Nodes[0].Taste.WeakDecisions))
	}
	report := FormatReport(slopGraph)
	if !strings.Contains(report, "Taste Summary (advisory, profile=default-product)") {
		t.Fatalf("expected Taste Summary in report:\n%s", report)
	}
}

func TestTasteScriptReadsCSSColor4(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><style>
			:root { --color-primary: color(display-p3 0.1 0.4 0.9); }
			body { margin: 0; padding: 24px; background: #fff; color: lab(20 5 -10); }
			p { color: color-mix(in srgb, #1c4a38 60%, white); }
			.fui-card { padding: 24px; background: color(srgb 0.95 0.96 0.97); border: 2px solid lch(60 30 250 / 0.5); }
		</style></head><body><main><h1>Ledger</h1><p>Entries reconciled.</p><div class="fui-card" data-cui-comp="ui-card">Recent activity</div></main></body></html>`))
	}))
	defer srv.Close()
	browser, cancel, err := axetest.NewBrowserContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if err := chromedp.Do(browser, chromedp.Navigate(srv.URL)); err != nil {
		t.Fatal(err)
	}
	raw, err := evalString(browser, jsCollectTasteTelemetry, false)
	var p tasteDOMPayload
	if err != nil || json.Unmarshal([]byte(raw), &p) != nil || len(p.Texts) == 0 || len(p.Surfaces) == 0 {
		t.Fatalf("taste payload: %v %s", err, raw)
	}
	colors := map[string]string{"page text": p.PageTextCSS, "primary": p.PrimaryColorCSS}
	for _, text := range p.Texts {
		colors["text "+text.Selector] = text.FG
	}
	for _, surface := range p.Surfaces {
		colors["surface "+surface.Selector] = surface.BG
		colors["border "+surface.Selector] = surface.BorderCol
	}
	for name, value := range colors {
		if _, _, _, _, ok := csscolor.Parse(value); !ok {
			t.Errorf("%s color %q cannot be read", name, value)
		}
	}
	if _, _, _, alpha, _ := csscolor.Parse(p.Surfaces[len(p.Surfaces)-1].BorderCol); alpha < 0.45 || alpha > 0.55 {
		t.Errorf("border alpha = %v, want 0.5", alpha)
	}
}

func ones(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = 1
	}
	return out
}

func TestPixelWhitespaceMasksMediaAndDeterministicTieBreak(t *testing.T) {
	darkPNG := makeTestPNG(t, 400, 400, color.RGBA{10, 10, 12, 255}, func(img *image.RGBA) {
		draw.Draw(img, image.Rect(0, 0, 300, 300), &image.Uniform{C: color.RGBA{255, 255, 255, 255}}, image.Point{}, draw.Src)
	})
	px, err := AnalyzeScreenshotPixels(darkPNG, 400, 400, "dark", "", []TasteMediaMask{
		{X: 0, Y: 0, Width: 300, Height: 300, Kind: "media"},
	})
	if err != nil {
		t.Fatalf("AnalyzeScreenshotPixels: %v", err)
	}
	if px.WhitespaceRatioAboveFold < 0.95 || px.WhitespaceRatioFull < 0.95 {
		t.Fatalf("masked media polluted whitespace ratios: fold=%.3f full=%.3f", px.WhitespaceRatioAboveFold, px.WhitespaceRatioFull)
	}

	halfPNG := makeTestPNG(t, 200, 200, color.RGBA{0, 0, 0, 255}, func(img *image.RGBA) {
		draw.Draw(img, image.Rect(100, 0, 200, 200), &image.Uniform{C: color.RGBA{255, 255, 255, 255}}, image.Point{}, draw.Src)
	})
	first, err := AnalyzeScreenshotPixels(halfPNG, 200, 200, "light", "", nil)
	if err != nil {
		t.Fatalf("AnalyzeScreenshotPixels half: %v", err)
	}
	for i := 0; i < 20; i++ {
		got, err := AnalyzeScreenshotPixels(halfPNG, 200, 200, "light", "", nil)
		if err != nil {
			t.Fatalf("iter %d: %v", i, err)
		}
		if got.WhitespaceRatioFull != first.WhitespaceRatioFull {
			t.Fatalf("nondeterministic tie-break: %.3f vs %.3f", got.WhitespaceRatioFull, first.WhitespaceRatioFull)
		}
	}
}

func TestFullyMaskedFoldSkipsWhitespaceScoring(t *testing.T) {
	darkPNG := makeTestPNG(t, 400, 400, color.RGBA{10, 10, 12, 255}, func(img *image.RGBA) {
		draw.Draw(img, image.Rect(0, 0, 400, 400), &image.Uniform{C: color.RGBA{255, 255, 255, 255}}, image.Point{}, draw.Src)
	})
	heroPx, err := AnalyzeScreenshotPixels(darkPNG, 400, 400, "dark", "", []TasteMediaMask{
		{X: 0, Y: 0, Width: 400, Height: 400, Kind: "media"},
	})
	if err != nil {
		t.Fatalf("AnalyzeScreenshotPixels full mask: %v", err)
	}
	if heroPx.HasFoldPixels {
		t.Fatal("expected HasFoldPixels=false when media mask covers the entire fold")
	}
	vec := &TasteVector{}
	applyPixelMetrics(vec, heroPx)
	if !vec.FoldPixelsMasked {
		t.Fatal("expected FoldPixelsMasked=true when no unmasked fold pixels exist")
	}
	profile, _ := BuiltinTasteProfile("default")
	var signals []TasteSignal
	add := func(metric, ruleID, selector string, measured float64, band string, penalty float64, summary, fix string) {
		signals = append(signals, TasteSignal{Metric: metric, RuleID: ruleID, Measured: measured, Contribution: -penalty})
	}
	collectPixelTasteSignals(add, vec, profile, profile.Metrics.WhitespaceRatio.Min, profile.Metrics.WhitespaceRatio.Max, true, true)
	for _, s := range signals {
		if s.RuleID == "taste.cramped_canvas" || s.RuleID == "taste.sparse_empty_canvas" {
			t.Fatalf("unexpected fold whitespace signal %s on fully masked fold", s.RuleID)
		}
	}
	feats := ExtractTasteFeatures(vec)
	if feats[8] != 0.48 {
		t.Fatalf("expected neutral whitespace feature 0.48 on fully masked fold, got %.3f", feats[8])
	}
}

func TestContactSheetAspectRatioAndCorruptTile(t *testing.T) {
	tall := makeTestPNG(t, 390, 844, color.RGBA{255, 255, 255, 255}, nil)
	src, _, err := image.Decode(bytes.NewReader(tall))
	if err != nil {
		t.Fatal(err)
	}
	resized := resizeNearestArea(src, 420, 520)
	if resized.Bounds().Dx() != 420 || resized.Bounds().Dy() != 520 {
		t.Fatalf("unexpected tile bounds: %v", resized.Bounds())
	}
	leftPad := resized.RGBAAt(5, 260)
	center := resized.RGBAAt(210, 260)
	if leftPad.R > 30 || center.R < 240 {
		t.Fatalf("expected dark horizontal padding and white centered mobile content; left=%+v center=%+v", leftPad, center)
	}
	if _, err := BuildContactSheet([]ContactTile{{Label: "BAD", PNG: []byte("not-a-png")}}); err == nil {
		t.Fatal("expected decode error for corrupt contact sheet tile")
	}
}

func TestStandaloneProfileRelativePathsResolvedOnce(t *testing.T) {
	tmp := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(".gofastr", 0o755); err != nil {
		t.Fatal(err)
	}
	yml := "profile: default-product\nanchors:\n  golden: anchors/golden.png\ncalibration_weights: taste/weights.json\n"
	if err := os.WriteFile(filepath.Join(".gofastr", "taste-profile.yml"), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	p, _, err := ResolveTasteProfile("", ".", nil)
	if err != nil {
		t.Fatalf("ResolveTasteProfile: %v", err)
	}
	wantGolden := filepath.Join(".gofastr", "anchors", "golden.png")
	wantWeights := filepath.Join(".gofastr", "taste", "weights.json")
	if p.Anchors.Golden != wantGolden || p.CalibrationWeights != wantWeights {
		t.Fatalf("double-prefixed paths: golden=%q weights=%q", p.Anchors.Golden, p.CalibrationWeights)
	}
}

func TestTasteCustomThresholdsAndCriticParity(t *testing.T) {
	prof, _ := BuiltinTasteProfile("swiss-editorial")
	prof.Metrics.MinEffectiveSurfaceSep = 0.05
	prof.Metrics.MinBodyAPCALc = 70

	tv := &TasteVector{
		HasDOMTelemetry:        true,
		HasSurfaceSamples:      true,
		HasBodyContrast:        true,
		H1FontSizePx:           24,
		BodyFontSizePx:         16,
		HeadingBodyRatio:       1.5,
		HeadingWeightDelta:     300,
		MinEffectiveSurfaceSep: 0.04,
		MinBodyAPCALc:          65,
	}
	snap := &PageSnapshot{
		Context:  PageContext{Path: "/", PageKind: "custom"},
		Viewport: ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
		Taste:    tv,
	}
	_, findings := EvaluateTasteProfile(snap, nil, prof, nil)
	if hasRuleFinding(findings, "taste.flat_type_hierarchy") {
		t.Fatal("heading weight delta 300 should exempt flat_type_hierarchy")
	}
	if _, ok := VerifyTasteClaim("flat_type_hierarchy", snap, prof); ok {
		t.Fatal("VerifyTasteClaim must preserve heading weight delta exception")
	}
	if !hasRuleFinding(findings, "taste.merged_surface_elevation") {
		t.Fatal("expected merged_surface_elevation for 0.04 < custom min 0.05")
	}
	if !hasRuleFinding(findings, "taste.low_apca_contrast") {
		t.Fatal("expected low_apca_contrast for 65 < custom min 70")
	}
}

func TestTasteRelaxedThresholdsAndZeroContrast(t *testing.T) {
	relaxed, _ := BuiltinTasteProfile("default-product")
	relaxed.Metrics.MinEffectiveSurfaceSep = 0.005
	relaxed.Metrics.MinBodyAPCALc = 45
	snapRelaxed := &PageSnapshot{
		Taste: &TasteVector{
			HasDOMTelemetry:        true,
			HasSurfaceSamples:      true,
			HasBodyContrast:        true,
			WeakSurfaceSepCount:    1,
			MinEffectiveSurfaceSep: 0.01,
			LowContrastTextCount:   1,
			MinBodyAPCALc:          50,
		},
	}
	if _, ok := VerifyTasteClaim("merged_surface_elevation", snapRelaxed, relaxed); ok {
		t.Fatal("VerifyTasteClaim accepted surface sep 0.01 >= profile min 0.005")
	}
	if _, ok := VerifyTasteClaim("low_apca_contrast", snapRelaxed, relaxed); ok {
		t.Fatal("VerifyTasteClaim accepted body contrast 50 >= profile min 45")
	}

	zeroVec := &TasteVector{
		HasDOMTelemetry:      true,
		HasBodyContrast:      true,
		MinBodyAPCALc:        0,
		LowContrastTextCount: 1,
	}
	zeroSnap := &PageSnapshot{
		Context:  PageContext{Path: "/", PageKind: "custom"},
		Viewport: ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
		Taste:    zeroVec,
	}
	_, zeroFindings := EvaluateTasteProfile(zeroSnap, nil, relaxed, nil)
	if !hasRuleFinding(zeroFindings, "taste.low_apca_contrast") {
		t.Fatal("expected measured zero contrast to trigger taste.low_apca_contrast")
	}
	if feats := ExtractTasteFeatures(zeroVec); feats[20] != 0 {
		t.Fatalf("ExtractTasteFeatures min_apca_lc = %.1f, want 0", feats[20])
	}
}

func TestBTFeatureNamesValidationAndSingleAppCV(t *testing.T) {
	m := DefaultBradleyTerryModel()
	badNames := append([]string(nil), m.FeatureNames...)
	badNames[0], badNames[1] = badNames[1], badNames[0]
	badModel := *m
	badModel.FeatureNames = badNames
	p := filepath.Join(t.TempDir(), "bad_weights.json")
	if err := SaveBradleyTerryModel(p, &badModel); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBradleyTerryModel(p); err == nil {
		t.Fatal("expected LoadBradleyTerryModel to reject reordered feature_names")
	}

	singleApp := []TastePair{
		{AppID: "one", Better: testCleanTasteVec(2.2, 0.50, 0.35), Worse: testSlopTasteVec(1.1, 0.14, 4)},
		{AppID: "one", Better: testSlopTasteVec(1.1, 0.14, 4), Worse: testCleanTasteVec(2.2, 0.50, 0.35)},
		{AppID: "one", Better: testCleanTasteVec(2.1, 0.48, 0.33), Worse: testSlopTasteVec(1.0, 0.12, 5)},
		{AppID: "one", Better: testSlopTasteVec(1.0, 0.12, 5), Worse: testCleanTasteVec(2.1, 0.48, 0.33)},
	}
	_, rep, err := TrainBradleyTerry(singleApp, TrainBTOpts{Folds: 4})
	if err != nil {
		t.Fatalf("TrainBradleyTerry single-app: %v", err)
	}
	if rep.ValSplitMethod != "pair_cv" || rep.DistinctApps != 1 {
		t.Fatalf("unexpected single-app report: %+v", rep)
	}
	if rep.ValAccuracy > 0.5 {
		t.Fatalf("expected held-out CV <= 0.5 on contradictory pairs, got %.2f", rep.ValAccuracy)
	}
}

func TestTransportHTTPSAndRedirectGuards(t *testing.T) {
	ve := NewHTTPVisionEmbedder(VisionConfig{
		Endpoint: "http://example.com/embed",
		Model:    "siglip",
		APIKey:   "test-placeholder-token", // not-a-secret: synthetic test fixture
	})
	if _, err := ve.EmbedImage(context.Background(), []byte("png")); err == nil {
		t.Fatal("expected vision embedder to reject remote http endpoint")
	}
	llm := NewBYOLLMAuditor(LLMConfig{
		Endpoint: "http://example.com/v1/chat/completions",
		Model:    "test",
		APIKey:   "test-placeholder-token", // not-a-secret: synthetic test fixture
	})
	if _, err := llm.AuditLayout(context.Background(), "prompt", nil); err == nil {
		t.Fatal("expected BYO-LLM to reject credential-bearing remote http endpoint")
	}

	targetHits := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redir.Close()

	callerClient := &http.Client{}
	veRedir := NewHTTPVisionEmbedder(VisionConfig{Endpoint: redir.URL, Model: "siglip", Client: callerClient})
	if _, err := veRedir.EmbedImage(context.Background(), []byte("png")); err == nil {
		t.Fatal("expected vision embedder to refuse redirect with caller client")
	}
	llmRedir := NewBYOLLMAuditor(LLMConfig{Endpoint: redir.URL, Model: "m", Provider: "anthropic", APIKey: "k", Client: callerClient})
	if _, err := llmRedir.AuditLayout(context.Background(), "p", nil); err == nil {
		t.Fatal("expected BYO-LLM to refuse redirect with caller client")
	}
	if targetHits != 0 {
		t.Fatalf("redirect target received %d request(s), want 0", targetHits)
	}
}

func TestRejectTruncatedBYOLLMResponses(t *testing.T) {
	oaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "length",
				"message":       map[string]any{"content": "PASS: cut"},
			}},
		})
	}))
	defer oaiSrv.Close()
	oai := NewBYOLLMAuditor(LLMConfig{Endpoint: oaiSrv.URL, Model: "m", Provider: "openai"})
	if _, err := oai.AuditLayout(context.Background(), "p", nil); err == nil {
		t.Fatal("expected OpenAI finish_reason=length to error")
	}

	antSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"stop_reason": "max_tokens",
			"content":     []map[string]any{{"type": "text", "text": "PASS: cut"}},
		})
	}))
	defer antSrv.Close()
	ant := NewBYOLLMAuditor(LLMConfig{Endpoint: antSrv.URL, Model: "m", Provider: "anthropic"})
	if _, err := ant.AuditLayout(context.Background(), "p", nil); err == nil {
		t.Fatal("expected Anthropic stop_reason=max_tokens to error")
	}
}

func TestMissingH1WeightUsesNeutralBradleyTerryFeature(t *testing.T) {
	noH1 := buildTasteVector(`{"h1_font_size_px":0,"body_font_size_px":14,"h1_font_weight":0,"body_font_weight":400}`, nil, 0, 0, "light")
	if noH1.HasHeadingWeight {
		t.Fatalf("expected HasHeadingWeight=false when h1_font_weight=0, got %+v", noH1)
	}
	if got := ExtractTasteFeatures(noH1)[1]; got != 200 {
		t.Fatalf("missing h1 heading_weight_delta feature = %v, want neutral 200", got)
	}

	flatH1 := buildTasteVector(`{"h1_font_size_px":16,"body_font_size_px":14,"h1_font_weight":400,"body_font_weight":400}`, nil, 0, 0, "light")
	if !flatH1.HasHeadingWeight {
		t.Fatalf("expected HasHeadingWeight=true when h1 and body weights are measured, got %+v", flatH1)
	}
	if got := ExtractTasteFeatures(flatH1)[1]; got != 0 {
		t.Fatalf("measured flat h1 heading_weight_delta feature = %v, want 0", got)
	}

	boldH1 := buildTasteVector(`{"h1_font_size_px":28,"body_font_size_px":14,"h1_font_weight":700,"body_font_weight":400}`, nil, 0, 0, "light")
	if got := ExtractTasteFeatures(boldH1)[1]; got != 300 {
		t.Fatalf("measured bold h1 heading_weight_delta feature = %v, want 300", got)
	}
}

func TestMissingSurfaceFeature(t *testing.T) {
	vec := &TasteVector{HasDOMTelemetry: true}
	evaluateSurfaceSeparations(vec, nil, "light", false)
	if got := ExtractTasteFeatures(vec)[15]; got != 0.08 {
		t.Errorf("missing separation = %v, want neutral 0.08", got)
	}
	if got := DefaultBradleyTerryModel().Score(vec, nil).Attributions["min_effective_surface_sep"]; got != 0 {
		t.Errorf("missing separation contributed %v to the score", got)
	}
	evaluateSurfaceSeparations(vec, []tasteSurfaceSample{{BG: "#ffffff", ParentBG: "#ffffff"}}, "light", false)
	if !vec.HasSurfaceSamples || ExtractTasteFeatures(vec)[15] != 0 {
		t.Error("measured zero separation must be preserved")
	}
}

func TestVerifyTasteClaimCorroboratesEachMetric(t *testing.T) {
	for metric, tc := range map[string]struct {
		tv     TasteVector
		scheme string
		want   string
	}{
		"cta_competition":          {TasteVector{AboveFoldPrimaryCTACount: 4}, "", "verified: 4 primary CTAs above fold (max=2)"},
		"dark_bright_island":       {TasteVector{DarkBrightIslandRatio: 0.5}, "Dark", "verified: dark_bright_island_ratio=0.500 (> 0.040)"},
		"pill_spam":                {TasteVector{MaxPillsPerCard: 6}, "", "verified: max_pills_per_card=6 (> 3)"},
		"nested_cards":             {TasteVector{MaxNestedCardDepth: 2}, "", "verified: max_nested_card_depth=2 (> 1)"},
		"flat_type_hierarchy":      {TasteVector{HeadingBodyRatio: 1.1, HeadingWeightDelta: 100}, "", "verified: heading_body_ratio=1.10 (< 1.40, weight_delta=100)"},
		"merged_surface_elevation": {TasteVector{HasSurfaceSamples: true, MinEffectiveSurfaceSep: 0.01}, "", "verified: min_effective_surface_sep=0.010 (< 0.025)"},
		"near_miss_alignment":      {TasteVector{NearMissXAlignCount: 5}, "", "verified: near_miss_x_align_count=5 (> 2)"},
		"template_saas_trifecta":   {TasteVector{TemplateTrifecta: true}, "", "verified: centered hero + equal cards + flat stat-card row trifecta"},
		"decorative_gradient_hero": {TasteVector{GradientHeroNoArtifact: true}, "", "verified: tall gradient hero with zero concrete artifact"},
		"uniform_card_monotony":    {TasteVector{UniformCardMonotony: true}, "", "verified: uniform text-only card wall covering >55% of main"},
		"excessive_chrome_chroma":  {TasteVector{ChromeChromaShare: 0.5}, "", "verified: chrome_chroma_share=0.500 (> 0.220)"},
		"rainbow_chrome_palette":   {TasteVector{ChromeHueClusters: 6}, "", "verified: chrome_hue_clusters=6 (> 3)"},
		"asymmetric_right_void":    {TasteVector{RightEmptyRailRatio: 0.6}, "", "verified: right_empty_rail_ratio=0.600 (> 0.350)"},
		"low_apca_contrast":        {TasteVector{MinBodyAPCALc: 70, MinMutedAPCALc: 30}, "", "verified: low contrast APCA Lc=30.0 (target Lc >= 45 (muted))"},
		"wide_prose_measure":       {TasteVector{MaxProseCharsPerLine: 120}, "", "verified: max_prose_chars_per_line=120 (> 92)"},
		"card_footer_stagger":      {TasteVector{CardFooterStaggerCount: 2}, "", "verified: 2 card row(s) with staggered footer baselines"},
	} {
		got, ok := VerifyTasteClaim(" Taste."+metric, &PageSnapshot{Taste: &tc.tv, Scheme: tc.scheme}, nil)
		if !ok || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q", metric, got, ok, tc.want)
		}
		if got, ok := VerifyTasteClaim(metric, &PageSnapshot{Taste: &TasteVector{}}, nil); ok {
			t.Errorf("%s: an empty taste vector corroborated the claim with %q", metric, got)
		}
	}
	if len(tasteClaimVerifiers) != 16 {
		t.Errorf("%d claim verifiers exist, the table above covers 16", len(tasteClaimVerifiers))
	}
	for name, snap := range map[string]*PageSnapshot{"nil snapshot": nil, "no taste vector": {}, "unknown metric": {Taste: &TasteVector{TemplateTrifecta: true}}} {
		if got, ok := VerifyTasteClaim("no_such_metric", snap, nil); ok {
			t.Errorf("%s: corroborated with %q", name, got)
		}
	}
}

const fullTasteProfileYAML = `extends: swiss-editorial
name: house
description: "  ours  "
density: compact
blocking: true
preferred_recipes:
  - " plain tables "
avoid_patterns:
  - gradients
anchors:
  golden: gold.png
  anti_golden: /abs/anti.png
calibration_weights: weights.json
metrics:
  whitespace_ratio:
    - 0.2
    - 0.6
  heading_body_ratio:
    min: 1.5
    max: 3
  max_chrome_chroma_share: 0.2
  max_accent_hues: 4
  max_pills_per_card: "5"
`

func writeTasteProfile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "taste-profile.yml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadTasteProfileFileAppliesEveryOverride(t *testing.T) {
	path := writeTasteProfile(t, fullTasteProfileYAML)
	p, err := LoadTasteProfileFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	want := TasteProfile{
		Name: "house", BasePreset: p.BasePreset, Description: "ours", Density: "compact", Blocking: true,
		PreferredRecipes: []string{"plain tables"}, AvoidPatterns: []string{"gradients"}, Metrics: p.Metrics,
		Anchors:            TasteAnchors{Golden: filepath.Join(dir, "gold.png"), AntiGolden: "/abs/anti.png"},
		CalibrationWeights: filepath.Join(dir, "weights.json"),
	}
	if got, w := fmt.Sprintf("%+v", *p), fmt.Sprintf("%+v", want); got != w {
		t.Errorf("profile:\n got %s\nwant %s", got, w)
	}
	m := p.Metrics
	if m.WhitespaceRatio != (MetricBand{0.2, 0.6}) || m.HeadingBodyRatio != (MetricBand{1.5, 3}) || m.MaxChromeChromaShare != 0.2 || m.MaxAccentHues != 4 || m.MaxPillsPerCard != 5 {
		t.Errorf("metric overrides not applied: %+v", m)
	}
	swiss, _ := BuiltinTasteProfile("swiss-editorial")
	if m.MaxPrimaryCTAsAboveFold != swiss.Metrics.MaxPrimaryCTAsAboveFold || m.MaxProseCharsPerLine != swiss.Metrics.MaxProseCharsPerLine {
		t.Errorf("metrics the file leaves out must come from the extended preset: %+v", m)
	}
}

func TestLoadTasteProfileFileRejectsBadDocuments(t *testing.T) {
	for body, want := range map[string]string{
		"extends: nope\n":                                             `unknown taste profile preset "nope"`,
		"extends:\n  - a\n":                                           "extends must be a string",
		"bogus: 1\n":                                                  `unknown taste profile key "bogus"`,
		"name: \"\"\n":                                                "name must not be empty",
		"density: huge\n":                                             "density must be comfortable, compact, or spacious",
		"blocking: maybe\n":                                           "blocking",
		"preferred_recipes: plain\n":                                  "preferred_recipes must be a list of strings",
		"avoid_patterns:\n  - 3\n":                                    "avoid_patterns[0] must be a string",
		"anchors:\n  silver: x\n":                                     `unknown key "silver"`,
		"anchors: gold.png\n":                                         "anchors",
		"metrics:\n  bogus: 1\n":                                      `unknown key "bogus"`,
		"metrics:\n  max_accent_hues: 99\n":                           "max_accent_hues must be an integer in [1, 12]",
		"metrics:\n  max_accent_hues: 1.5\n":                          "max_accent_hues must be an integer in [1, 12]",
		"metrics:\n  max_accent_hues: many\n":                         "max_accent_hues must be an integer in [1, 12]",
		"metrics:\n  max_accent_hues:\n    - 1\n":                     "max_accent_hues must be an integer in [1, 12]",
		"metrics:\n  min_body_apca_lc: 5\n":                           "min_body_apca_lc must be in [15.00, 106.00]",
		"metrics:\n  min_body_apca_lc: high\n":                        "min_body_apca_lc must be in [15.00, 106.00]",
		"metrics:\n  min_body_apca_lc: true\n":                        "min_body_apca_lc must be in [15.00, 106.00]",
		"metrics:\n  whitespace_ratio:\n    - 0.9\n    - 0.1\n":       "whitespace_ratio must be [min, max] within [0.00, 1.00]",
		"metrics:\n  whitespace_ratio:\n    min: 0.1\n    top: 1\n":   `unknown key "top" (want min, max)`,
		"metrics:\n  whitespace_ratio: 0.5\n":                         "whitespace_ratio",
		"metrics:\n  heading_body_ratio:\n    min: 0.5\n    max: 2\n": "heading_body_ratio must specify min <= max within [1.00, 8.00]",
		"- a\n":  "taste-profile.yml",
		"a: [\n": "taste-profile.yml",
	} {
		if _, err := LoadTasteProfileFile(writeTasteProfile(t, body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err %v, want it to contain %q", body, err, want)
		}
	}
	if _, err := LoadTasteProfileFile(filepath.Join(t.TempDir(), "absent.yml")); err == nil || !strings.Contains(err.Error(), "read taste profile") {
		t.Errorf("a missing file: err %v, want a read error", err)
	}
}

func TestResolveTasteProfilePicksTheMostSpecificSource(t *testing.T) {
	project := t.TempDir()
	file := writeTasteProfile(t, "name: from-file\n")
	settings := &RuleSetConfig{Taste: &TasteProfile{Name: "from-settings", PreferredRecipes: []string{"r"}, Anchors: TasteAnchors{Golden: "gold.png"}}}
	resolve := func(spec, dir string, rs *RuleSetConfig) string {
		p, source, err := ResolveTasteProfile(spec, dir, rs)
		if err != nil {
			return "error: " + err.Error()
		}
		return p.Name + " from " + source
	}
	if got := resolve(" brutal ", project, settings); got != "brutal from preset:brutal" {
		t.Errorf("a preset name: %s", got)
	}
	if got := resolve(file, project, settings); got != "from-file from "+file {
		t.Errorf("a file path: %s", got)
	}
	if got := resolve(filepath.Join(project, "absent.yml"), project, settings); !strings.HasPrefix(got, "error: read taste profile") {
		t.Errorf("a missing file path: %s", got)
	}
	if got := resolve("", project, settings); got != "from-settings from gofastr.settings.yml" {
		t.Errorf("project settings: %s", got)
	}
	p, _, _ := ResolveTasteProfile("", project, settings)
	p.PreferredRecipes[0] = "changed"
	if p.Anchors.Golden != filepath.Join(project, "gold.png") || settings.Taste.Anchors.Golden != "gold.png" || settings.Taste.PreferredRecipes[0] != "r" {
		t.Errorf("the resolved profile must be a copy with its paths made absolute: %+v, settings %+v", p.Anchors, settings.Taste)
	}
	if got := resolve("", project, nil); got != "default-product from preset:default-product" {
		t.Errorf("no source: %s", got)
	}
	standalone := filepath.Join(project, ".gofastr", "taste-profile.yml")
	if err := os.MkdirAll(filepath.Dir(standalone), 0o700); err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]string{"name: standalone\n": "standalone from " + standalone, "bogus: 1\n": `error: ` + standalone + `: unknown taste profile key "bogus"`} {
		if err := os.WriteFile(standalone, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := resolve("", project, nil); got != want {
			t.Errorf("standalone file %q: %s, want %s", body, got, want)
		}
	}
}

func TestBuiltinTasteProfilesResolveByNameInAnyCase(t *testing.T) {
	for _, name := range BuiltinTasteProfileNames() {
		if p, ok := BuiltinTasteProfile(strings.ToUpper(name)); !ok || p.Name != name || len(p.PreferredRecipes) == 0 || len(p.AvoidPatterns) == 0 {
			t.Errorf("built-in %q: %+v, %v", name, p, ok)
		}
	}
	if p, ok := BuiltinTasteProfile("no-such-preset"); ok || p != nil {
		t.Errorf("an unknown preset resolved to %+v", p)
	}
}

func TestLocalS1SettlesShiftsAndEmptySnapshots(t *testing.T) {
	empty := EvaluateLocalS1(nil, nil)
	if empty.Parsed.Tag != TagPass || empty.Parsed.Reason != "empty snapshot" || empty.Confidence != 1 || empty.Trace.Decision != "PASS" {
		t.Errorf("a nil snapshot: %+v, want a certain PASS", empty)
	}
	snap := &PageSnapshot{Shifts: []ShiftMeasurement{
		{ActionKind: "toggle", MaxShiftPx: 5, CLSScore: 0.03, ShiftedNodeIdx: 1},
		{ActionKind: "invalid_submit", MaxShiftPx: 12, CLSScore: 0.01, ShiftedNodeIdx: 7},
	}}
	for name, tc := range map[string]struct {
		mask *NodeMask
		slot string
	}{"masked node": {&NodeMask{IndexToSlot: map[int]string{7: "$NODE2"}}, "$NODE2"}, "unmasked node": {&NodeMask{}, "none"}, "no mask": {nil, "none"}} {
		res := EvaluateLocalS1(snap, tc.mask)
		want := ParsedIssue{RuleID: RuleLayoutShiftFeedback, NodeSlot: tc.slot, Severity: SeverityMedium, Reason: "feedback shift of 12px (CLS 0.010) on invalid_submit"}
		if res.Parsed.Tag != TagIssue || len(res.Parsed.Issues) != 1 || res.Parsed.Issues[0] != want || res.Confidence != 0.86 || res.Trace.Decision != "ISSUE" {
			t.Errorf("%s: %+v, want one issue %+v at confidence 0.86", name, res, want)
		}
	}
	if res := evaluateLocalS1(snap, nil, []AuditFinding{{RuleID: RuleLayoutShiftFeedback}}); res.Parsed.Tag == TagIssue {
		t.Errorf("a shift Tier 0 already reported was reported again: %+v", res.Parsed)
	}
}

func TestLLMConfigResolution(t *testing.T) {
	for _, env := range []string{"GOFASTR_AUDIT_LLM_URL", "GOFASTR_AUDIT_LLM_MODEL", "GOFASTR_AUDIT_LLM_PROVIDER", "GOFASTR_AUDIT_LLM_API_KEY"} {
		t.Setenv(env, "")
	}
	if cfg := ResolveLLMConfig("", "", "", "", false); cfg.Enabled() || cfg.Validate() != nil || cfg.Provider != "openai" {
		t.Errorf("no flags and no environment: %+v, want a disabled, valid openai config", cfg)
	}
	t.Setenv("GOFASTR_AUDIT_LLM_URL", " https://api.anthropic.com/v1 ")
	t.Setenv("GOFASTR_AUDIT_LLM_API_KEY", " default-key ")
	t.Setenv("MY_KEY", "custom-key")
	cfg := ResolveLLMConfig("", "", "", "", true)
	if cfg.Endpoint != "https://api.anthropic.com/v1" || cfg.Provider != "anthropic" || cfg.APIKey != "default-key" || !cfg.IncludeImage || cfg.Enabled() {
		t.Errorf("endpoint from the environment: %+v", cfg)
	}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "URL but no model") {
		t.Errorf("an endpoint with no model: err %v", err)
	}
	t.Setenv("GOFASTR_AUDIT_LLM_MODEL", "m1")
	t.Setenv("GOFASTR_AUDIT_LLM_PROVIDER", " OpenAI ")
	if cfg := ResolveLLMConfig("", "", "", "MY_KEY", false); cfg.Model != "m1" || cfg.Provider != "openai" || cfg.APIKey != "custom-key" || !cfg.Enabled() || cfg.Validate() != nil {
		t.Errorf("model, provider and key variable from the environment: %+v", cfg)
	}
	if err := (LLMConfig{Model: "m1"}).Validate(); err == nil || !strings.Contains(err.Error(), "model but no URL") {
		t.Errorf("a model with no endpoint: err %v", err)
	}
	if cfg := ResolveLLMConfig("http://flag", "flag-model", "Custom", "", false); cfg.Endpoint != "http://flag" || cfg.Model != "flag-model" || cfg.Provider != "custom" {
		t.Errorf("flags must win over the environment: %+v", cfg)
	}
}

func TestVisionConfigResolution(t *testing.T) {
	for _, env := range []string{"GOFASTR_AUDIT_VISION_URL", "GOFASTR_AUDIT_VISION_MODEL", "GOFASTR_AUDIT_VISION_API_KEY", "GOFASTR_AUDIT_VISION_HEAD"} {
		t.Setenv(env, "")
	}
	if v := ResolveVisionConfig("", ""); v.Endpoint != "" || v.Model != "siglip-base" || ResolveVisionHeadPath(" ") != "" {
		t.Errorf("no vision flags and no environment: %+v", v)
	}
	t.Setenv("GOFASTR_AUDIT_VISION_URL", " https://vision.test ")
	t.Setenv("GOFASTR_AUDIT_VISION_MODEL", "clip")
	t.Setenv("GOFASTR_AUDIT_VISION_API_KEY", "vk")
	t.Setenv("GOFASTR_AUDIT_VISION_HEAD", " head.json ")
	if v := ResolveVisionConfig("", ""); v.Endpoint != "https://vision.test" || v.Model != "clip" || v.APIKey != "vk" || ResolveVisionHeadPath("") != "head.json" {
		t.Errorf("vision settings from the environment: %+v", v)
	}
	if v := ResolveVisionConfig("http://flag", "flag-model"); v.Endpoint != "http://flag" || v.Model != "flag-model" || ResolveVisionHeadPath(" flag.json ") != "flag.json" {
		t.Errorf("vision flags must win over the environment: %+v", v)
	}
}

func TestLoadVisionLinearProbeValidatesTheFile(t *testing.T) {
	dir := t.TempDir()
	for name, tc := range map[string]struct{ body, want string }{
		"valid.json":   {`{"version":"vision-bt-v1","weights":[0.5,-0.25],"bias":0.5}`, ""},
		"empty.json":   {`{"version":"vision-bt-v1","weights":[]}`, "has empty weights"},
		"invalid.json": {`{"weights":`, "parse vision head"},
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		p, err := LoadVisionLinearProbe(path)
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: err %v, want it to contain %q", name, err, tc.want)
		}
		if tc.want == "" && (err != nil || len(p.Weights) != 2 || p.Weights[1] != -0.25 || p.Bias != 0.5) {
			t.Errorf("%s: probe %+v, err %v", name, p, err)
		}
	}
	if _, err := LoadVisionLinearProbe(filepath.Join(dir, "absent.json")); err == nil || !strings.Contains(err.Error(), "read vision head") {
		t.Errorf("a missing file: err %v, want a read error", err)
	}
}
