package uiaudit

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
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

func TestAnalyzeScreenshotPixelsMasksMediaAndRespectsBrutalPreset(t *testing.T) {
	// Dark canvas with a bright white box at x=[200..600], y=[100..400].
	darkPNG := makeTestPNG(t, 800, 600, color.RGBA{9, 9, 11, 255}, func(img *image.RGBA) {
		draw.Draw(img, image.Rect(200, 100, 600, 400), &image.Uniform{C: color.RGBA{255, 255, 255, 255}}, image.Point{}, draw.Src)
	})

	// Without media mask -> catches un-themed bright island!
	unmasked, err := AnalyzeScreenshotPixels(darkPNG, 800, 600, "dark", "", nil)
	if err != nil {
		t.Fatalf("AnalyzeScreenshotPixels unmasked: %v", err)
	}
	if unmasked.DarkBrightIslandRatio < 0.20 {
		t.Fatalf("expected unmasked dark bright island >= 0.20, got %.3f", unmasked.DarkBrightIslandRatio)
	}

	// With media mask covering the <img> box -> DarkBrightIslandRatio drops to 0 (False-positive guard #4)!
	masked, err := AnalyzeScreenshotPixels(darkPNG, 800, 600, "dark", "", []TasteMediaMask{
		{X: 195, Y: 95, Width: 410, Height: 310, Kind: "media"},
	})
	if err != nil {
		t.Fatalf("AnalyzeScreenshotPixels masked: %v", err)
	}
	if masked.DarkBrightIslandRatio > 0.005 {
		t.Fatalf("masked media polluted DarkBrightIslandRatio: got %.3f", masked.DarkBrightIslandRatio)
	}

	// False-positive guard #2: theme.Brutal() bold #FFD60A accent block (~30% chrome) passes `brutal`
	// preset chroma budget (<= 0.45) while `swiss-editorial` (<= 0.12) flags excessive chrome chroma.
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
	for _, f := range brutalFindings {
		if f.RuleID == "taste.excessive_chrome_chroma" {
			t.Fatalf("brutal preset falsely flagged theme.Brutal() chroma share %.3f", brutalPx.ChromeChromaShare)
		}
	}
	_, swissFindings := EvaluateTasteProfile(snap, nil, swissProf, nil)
	sawSwissChroma := false
	for _, f := range swissFindings {
		if f.RuleID == "taste.excessive_chrome_chroma" {
			sawSwissChroma = true
		}
	}
	if !sawSwissChroma {
		t.Fatalf("swiss-editorial preset should have flagged %.3f chrome chroma share", brutalPx.ChromeChromaShare)
	}

	// Asymmetric right-side empty rail detection on desktop.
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

func TestTasteProfileYAMLAndBradleyTerryTrainScoreEscalate(t *testing.T) {
	// 1. Strict YAML parsing inside `ui_audit:` alongside rules & thresholds.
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

	// Unknown preset must fail strictly.
	if _, err := ParseRuleSetYAML("bad.yml", []byte("ui_audit:\n  profile: nonexistent-preset\n")); err == nil {
		t.Fatalf("expected unknown taste preset to fail validation")
	}

	// 2. LayoutHash invariance: mutating TasteVector must NEVER change LayoutHash (waivers stay stable).
	snap := &PageSnapshot{
		Context:  PageContext{Path: "/orders", PageKind: "entity_list"},
		Viewport: ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
	}
	hBefore := snap.LayoutHash()
	snap.Taste = &TasteVector{HasDOMTelemetry: true, HeadingBodyRatio: 1.1, MaxNestedCardDepth: 3, TemplateTrifecta: true}
	hAfter := snap.LayoutHash()
	if hBefore != hAfter {
		t.Fatalf("LayoutHash changed when TasteVector mutated: %s != %s", hBefore, hAfter)
	}

	// 3. Pure-Go Bradley-Terry training with app-grouped CV + JSONL persistence.
	cleanVec := func(hbr, ws, gini float64) *TasteVector {
		return &TasteVector{
			HasDOMTelemetry:          true,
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
	slopVec := func(hbr, ws float64, ctas int) *TasteVector {
		return &TasteVector{
			HasDOMTelemetry:          true,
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

	pairsPath := filepath.Join(t.TempDir(), "pairs.jsonl")
	rawPairs := []TastePair{
		{AppID: "appA", Better: cleanVec(2.2, 0.50, 0.35), Worse: slopVec(1.1, 0.14, 4)},
		{AppID: "appA", Better: cleanVec(2.0, 0.46, 0.32), Worse: slopVec(1.0, 0.12, 5)},
		{AppID: "appB", Better: cleanVec(2.4, 0.54, 0.38), Worse: slopVec(1.15, 0.16, 4)},
		{AppID: "appB", Better: cleanVec(1.9, 0.48, 0.30), Worse: slopVec(1.05, 0.10, 3)},
		{AppID: "appC", Better: cleanVec(2.1, 0.52, 0.36), Worse: slopVec(1.12, 0.15, 4)},
		{AppID: "appC", Better: cleanVec(2.3, 0.49, 0.33), Worse: slopVec(1.08, 0.11, 5)},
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
	if prob := model.PredictPairProb(cleanVec(2.1, 0.50, 0.34), slopVec(1.1, 0.13, 4), nil); prob < 0.80 {
		t.Fatalf("expected P(clean > slop) >= 0.80, got %.3f", prob)
	}

	// 4. Bootstrap ensemble disagreement triggers ESCALATE cleanly.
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
	res := disagreeModel.Score(cleanVec(3.0, 0.5, 0.3), nil)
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

	critic := NewBYOLLMAuditor(LLMConfig{
		Endpoint: srv.URL,
		Model:    "mock-vision",
		Provider: "openai",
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

func ones(n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = 1
	}
	return out
}
