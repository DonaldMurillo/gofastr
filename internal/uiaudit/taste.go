package uiaudit

import (
	"encoding/json"
	"math"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/csscolor"
)

// TasteMediaMask is a viewport-relative rectangle excluded from chrome pixel analysis.
type TasteMediaMask struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
	Kind   string  `json:"kind,omitempty"`
}

// TasteVector holds Tier 0.5 deterministic style, geometry, color-harmony, and pixel telemetry.
type TasteVector struct {
	H1FontSizePx                  float64 `json:"h1_font_size_px,omitempty"`
	BodyFontSizePx                float64 `json:"body_font_size_px,omitempty"`
	HeadingBodyRatio              float64 `json:"heading_body_ratio,omitempty"`
	H1FontWeight                  float64 `json:"h1_font_weight,omitempty"`
	BodyFontWeight                float64 `json:"body_font_weight,omitempty"`
	HeadingWeightDelta            float64 `json:"heading_weight_delta,omitempty"`
	DistinctTypePairs             int     `json:"distinct_type_pairs,omitempty"`
	DistinctFontSizes             int     `json:"distinct_font_sizes,omitempty"`
	DistinctBodyWeights           int     `json:"distinct_body_weights,omitempty"`
	DistinctFontFamilies          int     `json:"distinct_font_families,omitempty"`
	HeadingMonotonicityViolations int     `json:"heading_monotonicity_violations,omitempty"`
	MaxProseCharsPerLine          float64 `json:"max_prose_chars_per_line,omitempty"`
	BodyLineHeightRatio           float64 `json:"body_line_height_ratio,omitempty"`
	HeadingLineHeightRatio        float64 `json:"heading_line_height_ratio,omitempty"`
	GapCV                         float64 `json:"gap_cv,omitempty"`

	WhitespaceRatioAboveFold float64 `json:"whitespace_ratio_above_fold,omitempty"`
	WhitespaceRatioFull      float64 `json:"whitespace_ratio_full,omitempty"`
	BoxedInkRatio            float64 `json:"boxed_ink_ratio,omitempty"`
	MaxNestedCardDepth       int     `json:"max_nested_card_depth,omitempty"`
	SobelMeanEdgeDensity     float64 `json:"sobel_mean_edge_density,omitempty"`
	SobelEdgeGini            float64 `json:"sobel_edge_gini,omitempty"`
	RightEmptyRailRatio      float64 `json:"right_empty_rail_ratio,omitempty"`

	MinEffectiveSurfaceSep   float64 `json:"min_effective_surface_sep,omitempty"`
	WeakSurfaceSepCount      int     `json:"weak_surface_sep_count,omitempty"`
	DarkElevationMonotonic   bool    `json:"dark_elevation_monotonic,omitempty"`
	DarkGlareDetected        bool    `json:"dark_glare_detected,omitempty"`
	DarkBrightIslandRatio    float64 `json:"dark_bright_island_ratio,omitempty"`
	ChromeChromaShare        float64 `json:"chrome_chroma_share,omitempty"`
	PrimaryHueAlignmentShare float64 `json:"primary_hue_alignment_share,omitempty"`
	ChromeHueClusters        int     `json:"chrome_hue_clusters,omitempty"`
	OverSaturatedFillRatio   float64 `json:"over_saturated_fill_ratio,omitempty"`
	MinBodyAPCALc            float64 `json:"min_body_apca_lc,omitempty"`
	MinMutedAPCALc           float64 `json:"min_muted_apca_lc,omitempty"`
	LowContrastTextCount     int     `json:"low_contrast_text_count,omitempty"`

	NearMissXAlignCount       int     `json:"near_miss_x_align_count,omitempty"`
	CardFooterStaggerCount    int     `json:"card_footer_stagger_count,omitempty"`
	AboveFoldPrimaryCTACount  int     `json:"above_fold_primary_cta_count,omitempty"`
	MaxPillsPerCard           int     `json:"max_pills_per_card,omitempty"`
	SemanticPillDilutionRatio float64 `json:"semantic_pill_dilution_ratio,omitempty"`
	DominantSalienceRatio     float64 `json:"dominant_salience_ratio,omitempty"`
	TemplateTrifecta          bool    `json:"template_trifecta,omitempty"`
	GradientHeroNoArtifact    bool    `json:"gradient_hero_no_artifact,omitempty"`
	UniformCardMonotony       bool    `json:"uniform_card_monotony,omitempty"`
	RedundantBannerAndSummary bool    `json:"redundant_banner_and_summary,omitempty"`

	WorstSurfaceSepSelector string `json:"worst_surface_sep_selector,omitempty"`
	WorstContrastSelector   string `json:"worst_contrast_selector,omitempty"`
	WorstNearMissSelector   string `json:"worst_near_miss_selector,omitempty"`
	CardStaggerSelector     string `json:"card_stagger_selector,omitempty"`
	PrimaryCTASelector      string `json:"primary_cta_selector,omitempty"`
	NestedCardSelector      string `json:"nested_card_selector,omitempty"`
	PillSpamSelector        string `json:"pill_spam_selector,omitempty"`
	TemplateTellSelector    string `json:"template_tell_selector,omitempty"`
	ProseMeasureSelector    string `json:"prose_measure_selector,omitempty"`

	HasDOMTelemetry   bool `json:"has_dom_telemetry,omitempty"`
	HasPixelTelemetry bool `json:"has_pixel_telemetry,omitempty"`
	FoldPixelsMasked  bool `json:"fold_pixels_masked,omitempty"`
	HasHeadingWeight  bool `json:"has_heading_weight,omitempty"`
	HasSurfaceSamples bool `json:"has_surface_samples,omitempty"`
	HasBodyContrast   bool `json:"has_body_contrast,omitempty"`
	HasMutedContrast  bool `json:"has_muted_contrast,omitempty"`
}

// TasteSignal is one ranked measurable aesthetic decision surfaced by Tier 0.5 / Tier 1.
type TasteSignal struct {
	Metric       string  `json:"metric"`
	RuleID       string  `json:"rule_id"`
	Selector     string  `json:"selector,omitempty"`
	Measured     float64 `json:"measured"`
	TargetBand   string  `json:"target_band"`
	Contribution float64 `json:"contribution"`
	Summary      string  `json:"summary"`
	FixHint      string  `json:"fix_hint"`
}

// TasteAssessment summarizes the non-blocking advisory taste evaluation of one AuditNode.
type TasteAssessment struct {
	Profile       string        `json:"profile"`
	Score         float64       `json:"score"`
	Confidence    float64       `json:"confidence"`
	VisionScore   *float64      `json:"vision_score,omitempty"`
	Escalate      bool          `json:"escalate,omitempty"`
	EscalateWhy   string        `json:"escalate_why,omitempty"`
	WeakDecisions []TasteSignal `json:"weak_decisions,omitempty"`
}

// CritiqueNote stores qualitative Tier 2 vision-LLM observations that never block CI.
type CritiqueNote struct {
	Stage    ProvenanceStage `json:"stage"`
	Category string          `json:"category,omitempty"`
	Summary  string          `json:"summary"`
	FixHint  string          `json:"fix_hint,omitempty"`
}

// PixelTasteMetrics holds pure-Go PNG pixel telemetry computed in taste_pixel.go.
type PixelTasteMetrics struct {
	HasFoldPixels            bool
	WhitespaceRatioAboveFold float64
	WhitespaceRatioFull      float64
	SobelMeanEdgeDensity     float64
	SobelEdgeGini            float64
	RightEmptyRailRatio      float64
	DarkBrightIslandRatio    float64
	ChromeChromaShare        float64
	PrimaryHueAlignmentShare float64
	ChromeHueClusters        int
	OverSaturatedFillRatio   float64
}

type tasteSurfaceSample struct {
	Selector   string  `json:"selector"`
	BG         string  `json:"bg"`
	ParentBG   string  `json:"parent_bg"`
	BorderCol  string  `json:"border_color"`
	BorderW    float64 `json:"border_width"`
	HasShadow  bool    `json:"has_shadow"`
	ShadowVal  string  `json:"shadow"`
	SchemeAttr string  `json:"scheme_attr"`
}

type tasteTextSample struct {
	Selector   string  `json:"selector"`
	FG         string  `json:"fg"`
	BG         string  `json:"bg"`
	FontSize   float64 `json:"font_size"`
	IsMuted    bool    `json:"is_muted"`
	SchemeAttr string  `json:"scheme_attr"`
}

type tasteDOMPayload struct {
	H1FontSizePx                  float64              `json:"h1_font_size_px"`
	BodyFontSizePx                float64              `json:"body_font_size_px"`
	H1FontWeight                  float64              `json:"h1_font_weight"`
	BodyFontWeight                float64              `json:"body_font_weight"`
	DistinctTypePairs             int                  `json:"distinct_type_pairs"`
	DistinctFontSizes             int                  `json:"distinct_font_sizes"`
	DistinctBodyWeights           int                  `json:"distinct_body_weights"`
	DistinctFontFamilies          int                  `json:"distinct_font_families"`
	HeadingMonotonicityViolations int                  `json:"heading_monotonicity_violations"`
	MaxProseCharsPerLine          float64              `json:"max_prose_chars_per_line"`
	ProseMeasureSelector          string               `json:"prose_measure_selector"`
	BodyLineHeightRatio           float64              `json:"body_line_height_ratio"`
	HeadingLineHeightRatio        float64              `json:"heading_line_height_ratio"`
	GapCV                         float64              `json:"gap_cv"`
	BoxedInkRatio                 float64              `json:"boxed_ink_ratio"`
	MaxNestedCardDepth            int                  `json:"max_nested_card_depth"`
	NestedCardSelector            string               `json:"nested_card_selector"`
	PrimaryColorCSS               string               `json:"primary_color_css"`
	PageBGCSS                     string               `json:"page_bg_css"`
	PageTextCSS                   string               `json:"page_text_css"`
	Surfaces                      []tasteSurfaceSample `json:"surfaces"`
	Texts                         []tasteTextSample    `json:"texts"`
	NearMissXAlignCount           int                  `json:"near_miss_x_align_count"`
	WorstNearMissSelector         string               `json:"worst_near_miss_selector"`
	CardFooterStaggerCount        int                  `json:"card_footer_stagger_count"`
	CardStaggerSelector           string               `json:"card_stagger_selector"`
	AboveFoldPrimaryCTACount      int                  `json:"above_fold_primary_cta_count"`
	PrimaryCTASelector            string               `json:"primary_cta_selector"`
	MaxPillsPerCard               int                  `json:"max_pills_per_card"`
	PillSpamSelector              string               `json:"pill_spam_selector"`
	SemanticPillDilutionRatio     float64              `json:"semantic_pill_dilution_ratio"`
	DominantSalienceRatio         float64              `json:"dominant_salience_ratio"`
	TemplateTrifecta              bool                 `json:"template_trifecta"`
	GradientHeroNoArtifact        bool                 `json:"gradient_hero_no_artifact"`
	UniformCardMonotony           bool                 `json:"uniform_card_monotony"`
	RedundantBannerAndSummary     bool                 `json:"redundant_banner_and_summary"`
	TemplateTellSelector          string               `json:"template_tell_selector"`
	MediaMasks                    []TasteMediaMask     `json:"media_masks"`
}

func buildTasteVector(rawDOMJSON string, pngBytes []byte, vw, vh int, scheme string) *TasteVector {
	vec := &TasteVector{
		DarkElevationMonotonic: true,
	}
	var primaryCSS string
	var masks []TasteMediaMask

	if strings.TrimSpace(rawDOMJSON) != "" {
		var p tasteDOMPayload
		if err := json.Unmarshal([]byte(rawDOMJSON), &p); err == nil {
			applyDOMPayload(vec, &p, scheme)
			primaryCSS = p.PrimaryColorCSS
			masks = p.MediaMasks
		}
	}

	if len(pngBytes) > 0 && vw > 0 && vh > 0 {
		if px, err := AnalyzeScreenshotPixels(pngBytes, vw, vh, scheme, primaryCSS, masks); err == nil {
			applyPixelMetrics(vec, px)
		}
	}

	return vec
}

func applyDOMPayload(vec *TasteVector, p *tasteDOMPayload, scheme string) {
	vec.HasDOMTelemetry = true
	vec.H1FontSizePx = round3(p.H1FontSizePx)
	vec.BodyFontSizePx = round3(p.BodyFontSizePx)
	if p.BodyFontSizePx > 0 && p.H1FontSizePx > 0 {
		vec.HeadingBodyRatio = round3(p.H1FontSizePx / p.BodyFontSizePx)
	}
	vec.H1FontWeight = p.H1FontWeight
	vec.BodyFontWeight = p.BodyFontWeight
	if p.H1FontWeight > 0 && p.BodyFontWeight > 0 {
		vec.HeadingWeightDelta = p.H1FontWeight - p.BodyFontWeight
		vec.HasHeadingWeight = true
	}
	vec.DistinctTypePairs = p.DistinctTypePairs
	vec.DistinctFontSizes = p.DistinctFontSizes
	vec.DistinctBodyWeights = p.DistinctBodyWeights
	vec.DistinctFontFamilies = p.DistinctFontFamilies
	vec.HeadingMonotonicityViolations = p.HeadingMonotonicityViolations
	vec.MaxProseCharsPerLine = round3(p.MaxProseCharsPerLine)
	vec.ProseMeasureSelector = p.ProseMeasureSelector
	vec.BodyLineHeightRatio = round3(p.BodyLineHeightRatio)
	vec.HeadingLineHeightRatio = round3(p.HeadingLineHeightRatio)
	vec.GapCV = round3(p.GapCV)

	vec.BoxedInkRatio = round3(p.BoxedInkRatio)
	vec.MaxNestedCardDepth = p.MaxNestedCardDepth
	vec.NestedCardSelector = p.NestedCardSelector

	vec.NearMissXAlignCount = p.NearMissXAlignCount
	vec.WorstNearMissSelector = p.WorstNearMissSelector
	vec.CardFooterStaggerCount = p.CardFooterStaggerCount
	vec.CardStaggerSelector = p.CardStaggerSelector
	vec.AboveFoldPrimaryCTACount = p.AboveFoldPrimaryCTACount
	vec.PrimaryCTASelector = p.PrimaryCTASelector
	vec.MaxPillsPerCard = p.MaxPillsPerCard
	vec.PillSpamSelector = p.PillSpamSelector
	vec.SemanticPillDilutionRatio = round3(p.SemanticPillDilutionRatio)
	vec.DominantSalienceRatio = round3(p.DominantSalienceRatio)
	vec.TemplateTrifecta = p.TemplateTrifecta
	vec.GradientHeroNoArtifact = p.GradientHeroNoArtifact
	vec.UniformCardMonotony = p.UniformCardMonotony
	vec.RedundantBannerAndSummary = p.RedundantBannerAndSummary
	vec.TemplateTellSelector = p.TemplateTellSelector

	evaluateDOMColorHarmony(vec, p, scheme)
}

func applyPixelMetrics(vec *TasteVector, px PixelTasteMetrics) {
	vec.HasPixelTelemetry = true
	vec.FoldPixelsMasked = !px.HasFoldPixels
	vec.WhitespaceRatioAboveFold = round3(px.WhitespaceRatioAboveFold)
	vec.WhitespaceRatioFull = round3(px.WhitespaceRatioFull)
	vec.SobelMeanEdgeDensity = round3(px.SobelMeanEdgeDensity)
	vec.SobelEdgeGini = round3(px.SobelEdgeGini)
	vec.RightEmptyRailRatio = round3(px.RightEmptyRailRatio)
	vec.DarkBrightIslandRatio = round3(px.DarkBrightIslandRatio)
	vec.ChromeChromaShare = round3(px.ChromeChromaShare)
	vec.PrimaryHueAlignmentShare = round3(px.PrimaryHueAlignmentShare)
	vec.ChromeHueClusters = px.ChromeHueClusters
	vec.OverSaturatedFillRatio = round3(px.OverSaturatedFillRatio)
}

func evaluateDOMColorHarmony(vec *TasteVector, p *tasteDOMPayload, scheme string) {
	isDark := strings.EqualFold(scheme, "dark")
	if isDark && detectDarkHalationGlare(p.PageBGCSS, p.PageTextCSS) {
		vec.DarkGlareDetected = true
	}
	evaluateSurfaceSeparations(vec, p.Surfaces, scheme, isDark)
	evaluateTextAPCAContrast(vec, p.Texts, scheme)
}

func detectDarkHalationGlare(bgCSS, fgCSS string) bool {
	bgR, bgG, bgB, _, okBG := csscolor.Parse(bgCSS)
	fgR, fgG, fgB, _, okFG := csscolor.Parse(fgCSS)
	if !okBG || !okFG {
		return false
	}
	bgL, _, _ := csscolor.OKLab(bgR, bgG, bgB)
	fgL, _, _ := csscolor.OKLab(fgR, fgG, fgB)
	return bgL <= 0.03 && fgL >= 0.97
}

func evaluateSurfaceSeparations(vec *TasteVector, surfaces []tasteSurfaceSample, scheme string, isDark bool) {
	minSep := 1.0
	hasSurface := false
	weakCount := 0
	worstSel := ""
	darkMono := true

	for _, s := range surfaces {
		if s.SchemeAttr != "" && !strings.EqualFold(s.SchemeAttr, scheme) {
			continue
		}
		effSep, borderSep, cL, pL, ok := computeSurfaceSeparation(s, isDark)
		if !ok {
			continue
		}
		hasSurface = true
		if effSep < minSep {
			minSep = effSep
			worstSel = s.Selector
		}
		if effSep < 0.025 {
			weakCount++
		}
		if isDark && cL < pL-0.025 && borderSep < 0.03 {
			darkMono = false
		}
	}
	vec.HasSurfaceSamples = hasSurface
	if hasSurface {
		vec.MinEffectiveSurfaceSep = round3(minSep)
		vec.WeakSurfaceSepCount = weakCount
		vec.WorstSurfaceSepSelector = worstSel
	} else {
		vec.MinEffectiveSurfaceSep = 1.0
	}
	vec.DarkElevationMonotonic = darkMono
}

func computeSurfaceSeparation(s tasteSurfaceSample, isDark bool) (effSep, borderSep, cL, pL float64, ok bool) {
	pR, pG, pB, _, okP := csscolor.Parse(s.ParentBG)
	cR, cG, cB, cA, okC := csscolor.Parse(s.BG)
	if !okP || !okC {
		return 0, 0, 0, 0, false
	}
	if cA < 0.99 {
		cR, cG, cB = compositeOver(cR, cG, cB, cA, pR, pG, pB)
	}
	pL, _, _ = csscolor.OKLab(pR, pG, pB)
	cL, _, _ = csscolor.OKLab(cR, cG, cB)
	dl := math.Abs(cL - pL)
	borderSep = computeBorderSeparation(s, pR, pG, pB, pL, cL, dl)
	shadowSep := computeShadowSeparation(s, isDark)
	return math.Max(dl, math.Max(borderSep, shadowSep)), borderSep, cL, pL, true
}

func computeBorderSeparation(s tasteSurfaceSample, pR, pG, pB, pL, cL, dl float64) float64 {
	if s.BorderW < 0.5 || s.BorderCol == "" {
		return 0
	}
	bR, bG, bB, bA, okB := csscolor.Parse(s.BorderCol)
	if !okB || bA < 0.08 {
		return 0
	}
	bR, bG, bB = compositeOver(bR, bG, bB, bA, pR, pG, pB)
	bL, _, _ := csscolor.OKLab(bR, bG, bB)
	diffParent := math.Abs(bL - pL)
	diffChild := math.Abs(bL - cL)
	borderContrast := math.Min(diffParent, diffChild)
	if dl < 0.01 {
		borderContrast = math.Max(diffParent, diffChild)
	}
	return borderContrast * math.Min(1.2, 0.85+0.2*s.BorderW)
}

func computeShadowSeparation(s tasteSurfaceSample, isDark bool) float64 {
	if !s.HasShadow || s.ShadowVal == "" || s.ShadowVal == "none" {
		return 0
	}
	if isDark {
		return 0.02
	}
	return 0.045
}

func evaluateTextAPCAContrast(vec *TasteVector, texts []tasteTextSample, scheme string) {
	minBodyLc, minMutedLc := 108.0, 108.0
	hasBody, hasMuted := false, false
	lowCount := 0
	worstTextSel := ""
	worstLc := 108.0

	for _, t := range texts {
		lc, isLow, ok := evalTextContrastSample(t, scheme)
		if !ok {
			continue
		}
		if t.IsMuted {
			hasMuted = true
			minMutedLc = math.Min(minMutedLc, lc)
		} else {
			hasBody = true
			minBodyLc = math.Min(minBodyLc, lc)
		}
		if isLow {
			lowCount++
			if lc < worstLc {
				worstLc = lc
				worstTextSel = t.Selector
			}
		}
	}
	vec.HasBodyContrast = hasBody
	vec.HasMutedContrast = hasMuted
	if hasBody {
		vec.MinBodyAPCALc = round3(minBodyLc)
	}
	if hasMuted {
		vec.MinMutedAPCALc = round3(minMutedLc)
	}
	vec.LowContrastTextCount = lowCount
	vec.WorstContrastSelector = worstTextSel
}

func evalTextContrastSample(t tasteTextSample, scheme string) (lc float64, isLow, ok bool) {
	if t.SchemeAttr != "" && !strings.EqualFold(t.SchemeAttr, scheme) {
		return 0, false, false
	}
	bgR, bgG, bgB, _, okBG := csscolor.Parse(t.BG)
	fgR, fgG, fgB, fgA, okFG := csscolor.Parse(t.FG)
	if !okBG || !okFG {
		return 0, false, false
	}
	if fgA < 0.99 {
		fgR, fgG, fgB = compositeOver(fgR, fgG, fgB, fgA, bgR, bgG, bgB)
	}
	lc = math.Abs(ComputeAPCALc(fgR, fgG, fgB, bgR, bgG, bgB))
	target := 60.0
	if t.IsMuted || t.FontSize >= 24 {
		target = 45.0
	}
	return lc, lc < target, true
}

// ComputeAPCALc computes APCA-W3 (0.0.98G-4g) signed lightness contrast Lc in [-108, +106].
func ComputeAPCALc(fgR, fgG, fgB, bgR, bgG, bgB float64) float64 {
	const (
		mainTRC     = 2.4
		sRco        = 0.2126729
		sGco        = 0.7151522
		sBco        = 0.0721750
		normBG      = 0.56
		normTXT     = 0.57
		revBG       = 0.65
		revTXT      = 0.62
		blkThrs     = 0.022
		blkClmp     = 1.414
		scaleBoW    = 1.14
		scaleWoB    = 1.14
		loBoWOffset = 0.027
		loWoBOffset = 0.027
		loClip      = 0.1
		deltaYMin   = 0.0005
	)
	yTxt := math.Pow(clamp01(fgR), mainTRC)*sRco + math.Pow(clamp01(fgG), mainTRC)*sGco + math.Pow(clamp01(fgB), mainTRC)*sBco
	yBG := math.Pow(clamp01(bgR), mainTRC)*sRco + math.Pow(clamp01(bgG), mainTRC)*sGco + math.Pow(clamp01(bgB), mainTRC)*sBco

	if yTxt < blkThrs {
		yTxt += math.Pow(blkThrs-yTxt, blkClmp)
	}
	if yBG < blkThrs {
		yBG += math.Pow(blkThrs-yBG, blkClmp)
	}
	if math.Abs(yBG-yTxt) < deltaYMin {
		return 0
	}

	var sapc, out float64
	if yBG > yTxt {
		sapc = (math.Pow(yBG, normBG) - math.Pow(yTxt, normTXT)) * scaleBoW
		if sapc < loClip {
			out = 0
		} else {
			out = (sapc - loBoWOffset) * 100.0
		}
	} else {
		sapc = (math.Pow(yBG, revBG) - math.Pow(yTxt, revTXT)) * scaleWoB
		if sapc > -loClip {
			out = 0
		} else {
			out = (sapc + loWoBOffset) * 100.0
		}
	}
	return out
}

func compositeOver(fgR, fgG, fgB, fgA, bgR, bgG, bgB float64) (float64, float64, float64) {
	a := clamp01(fgA)
	inv := 1.0 - a
	return fgR*a + bgR*inv, fgG*a + bgG*inv, fgB*a + bgB*inv
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func round3(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*1000) / 1000
}

// ComputeGini computes the Gini coefficient in [0, 1] over non-negative values.
func ComputeGini(vals []float64) float64 {
	n := len(vals)
	if n == 0 {
		return 0
	}
	cp := make([]float64, n)
	sum := 0.0
	for i, v := range vals {
		if v < 0 {
			v = 0
		}
		cp[i] = v
		sum += v
	}
	if sum <= 1e-12 {
		return 0
	}
	sort.Float64s(cp)
	weighted := 0.0
	for i, v := range cp {
		weighted += float64(i+1) * v
	}
	g := (2.0*weighted)/(float64(n)*sum) - float64(n+1)/float64(n)
	if g < 0 {
		return 0
	}
	if g > 1 {
		return 1
	}
	return g
}

const jsCollectTasteTelemetry = `(() => {
  const vw = window.innerWidth || document.documentElement.clientWidth || 1280;
  const vh = window.innerHeight || document.documentElement.clientHeight || 900;
  const docScheme = (document.documentElement.getAttribute('data-color-scheme') || '').toLowerCase();

  function cssPath(el) {
    if (!el || el.nodeType !== 1) return '';
    if (el.id) return '#' + CSS.escape(el.id);
    const parts = [];
    let cur = el;
    for (let d = 0; cur && cur.nodeType === 1 && d < 4; d++) {
      let s = cur.tagName.toLowerCase();
      if (cur.dataset && cur.dataset.cuiComp) s += '[data-cui-comp="' + cur.dataset.cuiComp + '"]';
      else if (cur.classList && cur.classList.length > 0) s += '.' + CSS.escape(cur.classList[0]);
      parts.unshift(s);
      cur = cur.parentElement;
    }
    return parts.join(' > ');
  }

  function isVisible(el, r, cs) {
    if (!r || r.width < 1 || r.height < 1) return false;
    if (cs.display === 'none' || cs.visibility === 'hidden' || parseFloat(cs.opacity || '1') === 0) return false;
    return true;
  }

  function isTransparent(col) {
    if (!col || col === 'transparent') return true;
    const m = col.match(/rgba?\([^,]+,[^,]+,[^,]+(?:,\s*([0-9.]+))?\)/i);
    if (m && m[1] !== undefined && parseFloat(m[1]) < 0.02) return true;
    if (m) return false;
    const p = parseRGBA(col);
    return !!p && p.a < 0.02;
  }

  // Chrome reports color-mix() and oklab() as written, so a canvas pixel turns them into sRGB.
  const paintedColors = new Map();
  const paint = document.createElement('canvas').getContext('2d', { willReadFrequently: true });
  function paintedRGBA(col) {
    if (!paint || !CSS.supports('color', col)) return null;
    if (!paintedColors.has(col)) {
      paint.canvas.width = 1; // also clears the pixel
      paint.fillStyle = col;
      paint.fillRect(0, 0, 1, 1);
      const [r, g, b, a] = paint.getImageData(0, 0, 1, 1).data;
      paintedColors.set(col, { r, g, b, a: a / 255 });
    }
    return paintedColors.get(col);
  }

  function parseRGBA(col) {
    if (!col || col === 'transparent') return null;
    const m = col.match(/rgba?\(\s*([0-9.]+)[\s,]+([0-9.]+)[\s,]+([0-9.]+)(?:[\s,/]+([0-9.]+))?\s*\)/i);
    if (!m) return paintedRGBA(col);
    return { r: parseFloat(m[1]), g: parseFloat(m[2]), b: parseFloat(m[3]), a: m[4] === undefined ? 1 : parseFloat(m[4]) };
  }

  // toRGBA writes a color in the rgb() form the Go side reads, as Chrome reports lab(), lch() and color() the way they were written.
  function toRGBA(col) {
    if (!col || /^rgba?\(/i.test(col)) return col || '';
    const p = paintedRGBA(col);
    if (!p) return col;
    const rgb = p.r + ', ' + p.g + ', ' + p.b;
    return p.a >= 1 ? 'rgb(' + rgb + ')' : 'rgba(' + rgb + ', ' + p.a + ')';
  }

  function effectiveBG(el) {
    const layers = [];
    let base = null;
    let cur = el || document.body || document.documentElement;
    while (cur && cur.nodeType === 1) {
      const bg = getComputedStyle(cur).backgroundColor;
      if (!isTransparent(bg)) {
        const p = parseRGBA(bg);
        if (!p) {
          if (layers.length === 0) return bg;
          break;
        }
        if (p.a >= 0.99) {
          base = p;
          break;
        }
        layers.push(p);
      }
      cur = cur.parentElement;
    }
    if (!base) {
      base = docScheme === 'dark' ? { r: 9, g: 9, b: 11, a: 1 } : { r: 255, g: 255, b: 255, a: 1 };
    }
    let r = base.r, g = base.g, b = base.b;
    for (let i = layers.length - 1; i >= 0; i--) {
      const l = layers[i];
      const a = Math.max(0, Math.min(1, l.a));
      r = l.r * a + r * (1 - a);
      g = l.g * a + g * (1 - a);
      b = l.b * a + b * (1 - a);
    }
    return 'rgb(' + Math.round(r) + ', ' + Math.round(g) + ', ' + Math.round(b) + ')';
  }

  function schemeOf(el) {
    const host = el && el.closest ? el.closest('[data-color-scheme]') : null;
    if (host && host !== document.documentElement) {
      return (host.getAttribute('data-color-scheme') || '').toLowerCase();
    }
    return '';
  }

  function primaryFontName(ff) {
    if (!ff) return '';
    const first = ff.split(',')[0].trim().replace(/^["']|["']$/g, '').toLowerCase();
    return first;
  }

  function isMono(ff) {
    const l = (ff || '').toLowerCase();
    return l.includes('mono') || l.includes('courier') || l.includes('consolas') || l.includes('menlo');
  }

  const rootCS = getComputedStyle(document.documentElement);
  const bodyCS = document.body ? getComputedStyle(document.body) : rootCS;
  const pageBG = effectiveBG(document.body || document.documentElement);
  const pageText = toRGBA(bodyCS.color);
  const primaryColorCSS = toRGBA((rootCS.getPropertyValue('--color-primary') || rootCS.getPropertyValue('--fui-primary') || '').trim());

  // 1. Typography & rhythm
  let h1Size = 0, h1Weight = 0, h1LH = 0;
  let h2Max = 0, h3Max = 0;
  let bodySize = parseFloat(bodyCS.fontSize) || 16;
  let bodyWeight = parseFloat(bodyCS.fontWeight) || 400;
  let bodyLH = parseFloat(bodyCS.lineHeight) || bodySize * 1.5;
  const bodySizeWeights = new Map();
  const typePairs = new Set();
  const fontSizes = new Set();
  const bodyWeights = new Set();
  const nonMonoFamilies = new Set();
  let maxProseCh = 0;
  let proseSel = '';

  const textTags = 'h1,h2,h3,h4,p,li,td,th,a,button,label,span,blockquote';
  const mainRoot = document.querySelector('main') || document.body || document.documentElement;
  const textEls = Array.from(mainRoot.querySelectorAll(textTags)).slice(0, 500);
  const texts = [];

  for (const el of textEls) {
    const txt = (el.innerText || el.textContent || '').trim();
    if (!txt) continue;
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    if (!isVisible(el, r, cs)) continue;
    const tag = el.tagName.toLowerCase();
    const fs = parseFloat(cs.fontSize) || 0;
    const fw = parseFloat(cs.fontWeight) || 400;
    const lh = parseFloat(cs.lineHeight) || (fs * 1.4);
    const area = r.width * r.height;
    if (area < 120) continue;

    const fsKey = Math.round(fs);
    const fwKey = Math.round(fw / 100) * 100;
    typePairs.add(fsKey + ':' + fwKey);
    fontSizes.add(fsKey);
    if (!isMono(cs.fontFamily)) {
      const fam = primaryFontName(cs.fontFamily);
      if (fam) nonMonoFamilies.add(fam);
    }

    if (tag === 'h1' && fs > h1Size) {
      h1Size = fs;
      h1Weight = fw;
      h1LH = lh;
    } else if (tag === 'h2' && fs > h2Max) {
      h2Max = fs;
    } else if (tag === 'h3' && fs > h3Max) {
      h3Max = fs;
    } else if (tag === 'p' || tag === 'li' || tag === 'td') {
      const prev = bodySizeWeights.get(fsKey) || 0;
      bodySizeWeights.set(fsKey, prev + area);
      bodyWeights.add(fwKey);
    }

    if (tag === 'p' && txt.length >= 120 && r.width >= 200) {
      let lineCount = 0;
      try {
        const range = document.createRange();
        range.selectNodeContents(el);
        const rects = Array.from(range.getClientRects()).filter(x => x.width >= 1 && x.height >= 1);
        const bands = [];
        for (const rc of rects) {
          if (!bands.some(b => Math.abs(b - rc.top) <= Math.max(4, rc.height * 0.45))) bands.push(rc.top);
        }
        lineCount = bands.length;
      } catch (_) {}
      if (lineCount < 1) lineCount = Math.max(1, Math.round(r.height / Math.max(10, lh)));
      const cpl = txt.length / lineCount;
      if (cpl > maxProseCh) {
        maxProseCh = cpl;
        proseSel = cssPath(el);
      }
    }

    if (texts.length < 60 && r.top < vh * 2.2) {
      const cls = (typeof el.className === 'string' ? el.className : '').toLowerCase();
      const isMuted = cls.includes('muted') || cls.includes('subtle') || cls.includes('caption') || cls.includes('meta') || cls.includes('hint') || fs <= bodySize * 0.88;
      texts.push({
        selector: cssPath(el),
        fg: toRGBA(cs.color),
        bg: effectiveBG(el),
        font_size: fs,
        is_muted: isMuted,
        scheme_attr: schemeOf(el)
      });
    }
  }

  // Modal body font size by area.
  let bestBodyArea = 0;
  for (const [sz, a] of bodySizeWeights.entries()) {
    if (a > bestBodyArea) { bestBodyArea = a; bodySize = sz; }
  }
  let monoViol = 0;
  if (h1Size > 0 && h2Max > 0 && h1Size < h2Max - 0.5) monoViol++;
  if (h2Max > 0 && h3Max > 0 && h2Max < h3Max - 0.5) monoViol++;
  if (h1Size > 0 && bodySize > 0 && h1Size < bodySize - 0.5) monoViol++;
  if (h2Max > 0 && bodySize > 0 && h2Max < bodySize - 0.5) monoViol++;

  // 2. Vertical gap CV across direct sections of <main>
  let gapCV = 0;
  const sectionKids = Array.from(mainRoot.children).filter(el => {
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    return isVisible(el, r, cs) && r.height >= 24 && r.width >= 100;
  });
  if (sectionKids.length >= 3) {
    const gaps = [];
    for (let i = 1; i < sectionKids.length; i++) {
      const g = sectionKids[i].getBoundingClientRect().top - sectionKids[i - 1].getBoundingClientRect().bottom;
      if (g >= 0 && g <= 200) gaps.push(g);
    }
    if (gaps.length >= 2) {
      const mean = gaps.reduce((a, b) => a + b, 0) / gaps.length;
      if (mean > 2) {
        const variance = gaps.reduce((a, b) => a + (b - mean) * (b - mean), 0) / gaps.length;
        gapCV = Math.sqrt(variance) / mean;
      }
    }
  }

  // 3. Surfaces, boxed-ink ratio, nested cards, pills, and card footer stagger
  const surfaces = [];
  let borderPerimeter = 0;
  let maxNestedCardDepth = 0;
  let nestedCardSel = '';
  let maxPillsPerCard = 0;
  let pillSpamSel = '';
  let totalPills = 0, chromaticPills = 0;

  const surfaceEls = Array.from(mainRoot.querySelectorAll(
    '[data-cui-comp="ui-card"],[data-cui-comp="ui-stat-card"],[data-cui-comp="ui-panel"],[data-cui-comp="ui-record-summary"],[data-cui-comp="ui-metric-band"],.fui-card,article,section,aside,table'
  )).slice(0, 120);

  for (const el of surfaceEls) {
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    if (!isVisible(el, r, cs) || r.width < 60 || r.height < 32) continue;
    const bw = Math.max(
      parseFloat(cs.borderTopWidth) || 0,
      parseFloat(cs.borderRightWidth) || 0,
      parseFloat(cs.borderBottomWidth) || 0,
      parseFloat(cs.borderLeftWidth) || 0
    );
    if (bw >= 0.5 && cs.borderTopStyle !== 'none' && r.top < vh * 1.5) {
      borderPerimeter += 2 * (r.width + r.height);
    }
    const isCard = (el.dataset && el.dataset.cuiComp === 'ui-card') || el.classList.contains('fui-card');
    if (isCard) {
      let depth = 1;
      let p = el.parentElement;
      while (p) {
        if ((p.dataset && p.dataset.cuiComp === 'ui-card') || (p.classList && p.classList.contains('fui-card'))) {
          depth++;
        }
        p = p.parentElement;
      }
      if (depth > maxNestedCardDepth) {
        maxNestedCardDepth = depth;
        if (depth >= 2) nestedCardSel = cssPath(el);
      }
      const pills = el.querySelectorAll('[data-cui-comp="ui-badge"],[data-cui-comp="ui-pill"],[data-cui-comp="ui-tag"],.fui-badge,.fui-tag,.fui-pill');
      if (pills.length > maxPillsPerCard) {
        maxPillsPerCard = pills.length;
        pillSpamSel = cssPath(el);
      }
    }
    if (surfaces.length < 30 && r.top < vh * 2 && (!isTransparent(cs.backgroundColor) || bw >= 0.5 || (cs.boxShadow && cs.boxShadow !== 'none'))) {
      surfaces.push({
        selector: cssPath(el),
        bg: toRGBA(cs.backgroundColor),
        parent_bg: el.parentElement ? effectiveBG(el.parentElement) : pageBG,
        border_color: toRGBA(cs.borderTopColor),
        border_width: bw,
        has_shadow: Boolean(cs.boxShadow && cs.boxShadow !== 'none'),
        shadow: cs.boxShadow || '',
        scheme_attr: schemeOf(el)
      });
    }
  }
  const boxedInkRatio = (vw * vh) > 0 ? borderPerimeter / Math.sqrt(vw * vh) / 20.0 : 0;

  // Pill semantic dilution across page.
  const allPills = Array.from(mainRoot.querySelectorAll('[data-cui-comp="ui-badge"],[data-cui-comp="ui-pill"],[data-cui-comp="ui-tag"],.fui-badge,.fui-tag,.fui-pill')).slice(0, 120);
  for (const p of allPills) {
    const r = p.getBoundingClientRect();
    const cs = getComputedStyle(p);
    if (!isVisible(p, r, cs)) continue;
    totalPills++;
    const cls = (typeof p.className === 'string' ? p.className : '').toLowerCase();
    const variant = (p.getAttribute('data-variant') || '').toLowerCase();
    const isNeutral = cls.includes('neutral') || cls.includes('muted') || cls.includes('default') || cls.includes('subtle') || variant === 'neutral' || variant === 'default';
    if (!isNeutral && !isTransparent(cs.backgroundColor)) chromaticPills++;
  }
  const pillDilution = totalPills >= 4 ? (chromaticPills / totalPills) : 0;

  // 4. Near-miss X-axis alignment (5-18px offsets among visible top-level sections/blocks)
  const alignEdges = [];
  for (const el of Array.from(mainRoot.querySelectorAll('section, article, header, [data-cui-comp="ui-card"], [data-cui-comp="ui-toolbar"], [data-cui-comp="ui-page-header"], [data-cui-comp="ui-metric-band"], table, form')).slice(0, 80)) {
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    if (!isVisible(el, r, cs) || r.width < 120 || r.height < 28 || r.top > vh * 2.5) continue;
    // Skip deeply nested items inside another card.
    if (el.parentElement && el.parentElement.closest('[data-cui-comp="ui-card"]')) continue;
    alignEdges.push({ x: r.left, y: r.top, sel: cssPath(el) });
  }
  let nearMissCount = 0;
  let nearMissSel = '';
  const seenPairs = new Set();
  for (let i = 0; i < alignEdges.length; i++) {
    for (let j = i + 1; j < alignEdges.length; j++) {
      const dx = Math.abs(alignEdges[i].x - alignEdges[j].x);
      const dy = Math.abs(alignEdges[i].y - alignEdges[j].y);
      if (dx >= 5 && dx <= 18 && dy > 20 && dy < 700) {
        const key = Math.round(alignEdges[i].x) + ':' + Math.round(alignEdges[j].x);
        if (!seenPairs.has(key)) {
          seenPairs.add(key);
          nearMissCount++;
          if (!nearMissSel) nearMissSel = alignEdges[j].sel;
        }
      }
    }
  }

  // 5. Card footer/CTA baseline stagger within same horizontal row
  let cardStaggerCount = 0;
  let cardStaggerSel = '';
  const cards = Array.from(mainRoot.querySelectorAll('[data-cui-comp="ui-card"], .fui-card')).filter(el => {
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    return isVisible(el, r, cs) && r.width >= 140 && r.height >= 80 && !el.parentElement.closest('[data-cui-comp="ui-card"]');
  });
  const cardRows = [];
  for (const c of cards) {
    const r = c.getBoundingClientRect();
    let row = cardRows.find(rw => Math.abs(rw.top - r.top) <= 16);
    if (!row) { row = { top: r.top, items: [] }; cardRows.push(row); }
    const foot = c.querySelector('footer, .fui-card-footer, .fui-card__footer, [data-cui-comp="ui-button"], a.fui-btn, button');
    if (foot) {
      const fr = foot.getBoundingClientRect();
      if (fr.height > 0) row.items.push({ bottom: fr.bottom, sel: cssPath(c) });
    }
  }
  for (const row of cardRows) {
    if (row.items.length < 2) continue;
    let mn = Infinity, mx = -Infinity, worst = '';
    for (const it of row.items) {
      if (it.bottom < mn) mn = it.bottom;
      if (it.bottom > mx) { mx = it.bottom; worst = it.sel; }
    }
    if (mx - mn > 14) {
      cardStaggerCount++;
      if (!cardStaggerSel) cardStaggerSel = worst;
    }
  }

  // 6. Above-fold primary CTA competition (outside repeating table rows)
  let primaryCTAs = 0;
  let primaryCTASel = '';
  const btns = Array.from(document.querySelectorAll('button, a[role="button"], a[data-cui-comp="ui-button"], .fui-btn')).slice(0, 120);
  for (const b of btns) {
    if (b.closest('table, tbody, tr')) continue;
    const r = b.getBoundingClientRect();
    const cs = getComputedStyle(b);
    if (!isVisible(b, r, cs) || r.top < 0 || r.bottom > vh || r.width < 56 || r.height < 26) continue;
    const cls = (typeof b.className === 'string' ? b.className : '').toLowerCase();
    const variant = (b.getAttribute('data-variant') || '').toLowerCase();
    // A submit button counts unless it says it is another variant.
    const otherVariant = (variant && variant !== 'primary') || /(btn|button)--(secondary|ghost|danger|link)/.test(cls);
    const isPrimary = variant === 'primary' || cls.includes('btn--primary') || cls.includes('button--primary') || cls.includes('fui-btn-primary') || (!otherVariant && b.getAttribute('type') === 'submit');
    if (isPrimary) {
      primaryCTAs++;
      if (!primaryCTASel) primaryCTASel = cssPath(b);
    }
  }

  // 7. Dominant salience ratio (top 2 above-fold primary visual blocks inside <main>)
  const focalAreas = [];
  for (const el of Array.from(mainRoot.querySelectorAll('section, article, table, [data-cui-comp="ui-card"], [data-cui-comp="ui-hero"], [data-cui-comp="ui-metric-band"], [data-cui-comp="ui-data-table"]')).slice(0, 60)) {
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    if (!isVisible(el, r, cs) || r.top >= vh || r.bottom <= 0) continue;
    const visH = Math.min(r.bottom, vh) - Math.max(r.top, 0);
    const visW = Math.min(r.right, vw) - Math.max(r.left, 0);
    if (visW >= 80 && visH >= 40) focalAreas.push(visW * visH);
  }
  focalAreas.sort((a, b) => b - a);
  const dominantSalience = focalAreas.length >= 2 && focalAreas[1] > 0 ? focalAreas[0] / focalAreas[1] : (focalAreas.length === 1 ? 2.0 : 1.0);

  // 8. GoFastr template-tell ("AI slop") fingerprints
  let templateTrifecta = false;
  let gradientHeroNoArtifact = false;
  let uniformCardMonotony = false;
  let redundantBannerAndSummary = false;
  let templateTellSel = '';

  const centeredHero = mainRoot.querySelector('[data-cui-comp="ui-hero"].fui-hero--centered, .fui-hero--centered');
  const statCards = mainRoot.querySelectorAll('[data-cui-comp="ui-stat-card"], .fui-stat-card');
  if (centeredHero && cards.length >= 3 && cards.length <= 4 && statCards.length >= 3) {
    templateTrifecta = true;
    templateTellSel = cssPath(centeredHero);
  }

  const topHero = mainRoot.querySelector('[data-cui-comp="ui-hero"], .fui-hero') || sectionKids[0];
  if (topHero) {
    const hr = topHero.getBoundingClientRect();
    const hcs = getComputedStyle(topHero);
    const bgImg = hcs.backgroundImage || '';
    if (hr.height >= 260 && bgImg.includes('gradient(') && !topHero.querySelector('img, svg, pre, code, [data-cui-comp="ui-metric-band"], [data-cui-comp="ui-code-block"], table, canvas')) {
      gradientHeroNoArtifact = true;
      if (!templateTellSel) templateTellSel = cssPath(topHero);
    }
  }

  // Uniform card monotony: >=6 nearly identical cards covering >55% of <main>,
  // EXCLUDING intentional peer grids (ui-pricing-card, ui-gallery, photo/catalog grids with media).
  const isIntentionalGrid = Boolean(mainRoot.querySelector('[data-cui-comp="ui-pricing-card"], [data-cui-comp="ui-gallery"], .fui-gallery'));
  if (!isIntentionalGrid && cards.length >= 6) {
    const mainR = mainRoot.getBoundingClientRect();
    const mainArea = Math.max(1, mainR.width * mainR.height);
    const ws = [], hs = [];
    let cardAreaSum = 0, withMedia = 0;
    for (const c of cards) {
      const cr = c.getBoundingClientRect();
      ws.push(cr.width); hs.push(cr.height);
      cardAreaSum += cr.width * cr.height;
      if (c.querySelector('img, svg, picture, video')) withMedia++;
    }
    const meanW = ws.reduce((a, b) => a + b, 0) / ws.length;
    const meanH = hs.reduce((a, b) => a + b, 0) / hs.length;
    const cvW = meanW > 0 ? Math.sqrt(ws.reduce((a, b) => a + (b - meanW) ** 2, 0) / ws.length) / meanW : 1;
    const cvH = meanH > 0 ? Math.sqrt(hs.reduce((a, b) => a + (b - meanH) ** 2, 0) / hs.length) / meanH : 1;
    // Do not flag photo/media catalogs as uniform card slop; only flat text-box walls.
    if (cvW < 0.08 && cvH < 0.12 && (cardAreaSum / mainArea) > 0.55 && withMedia < cards.length / 2) {
      uniformCardMonotony = true;
      if (!templateTellSel) templateTellSel = cssPath(cards[0]);
    }
  }

  const bannerAbove = Array.from(mainRoot.querySelectorAll('[role="alert"], [data-cui-comp="ui-alert"], [data-cui-comp="ui-banner"], .fui-alert')).find(el => {
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    return isVisible(el, r, cs) && r.top >= 0 && r.bottom <= vh;
  });
  const summaryAbove = Array.from(mainRoot.querySelectorAll('[data-cui-comp="ui-record-summary"], .fui-record-summary')).find(el => {
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    return isVisible(el, r, cs) && r.top >= 0 && r.bottom <= vh;
  });
  if (bannerAbove && summaryAbove) {
    redundantBannerAndSummary = true;
    if (!templateTellSel) templateTellSel = cssPath(bannerAbove);
  }

  // 9. Media / code / chart / opposite-scheme masks for pure-Go PNG pixel analyzer
  const masks = [];
  const maskSel = 'img, video, canvas, picture, pre, [data-cui-comp="ui-code-block"], [data-cui-comp*="chart"], [data-color-scheme]';
  for (const el of Array.from(document.querySelectorAll(maskSel)).slice(0, 150)) {
    if (el === document.documentElement || el === document.body) continue;
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    if (!isVisible(el, r, cs) || r.bottom <= 0 || r.top >= vh || r.right <= 0 || r.left >= vw) continue;
    let kind = 'media';
    const sc = (el.getAttribute('data-color-scheme') || '').toLowerCase();
    if (sc && sc !== docScheme) {
      kind = 'alt_scheme';
    } else if (sc && sc === docScheme) {
      continue; // Same scheme container is NOT a mask.
    } else if (el.tagName.toLowerCase() === 'pre' || (el.dataset && el.dataset.cuiComp === 'ui-code-block')) {
      kind = 'code';
    } else if (el.dataset && el.dataset.cuiComp && el.dataset.cuiComp.includes('chart')) {
      kind = 'chart';
    }
    masks.push({
      x: Math.max(0, r.left),
      y: Math.max(0, r.top),
      width: Math.min(vw, r.right) - Math.max(0, r.left),
      height: Math.min(vh, r.bottom) - Math.max(0, r.top),
      kind
    });
  }

  return JSON.stringify({
    h1_font_size_px: h1Size,
    body_font_size_px: bodySize,
    h1_font_weight: h1Weight,
    body_font_weight: bodyWeight,
    distinct_type_pairs: typePairs.size,
    distinct_font_sizes: fontSizes.size,
    distinct_body_weights: bodyWeights.size,
    distinct_font_families: nonMonoFamilies.size,
    heading_monotonicity_violations: monoViol,
    max_prose_chars_per_line: maxProseCh,
    prose_measure_selector: proseSel,
    body_line_height_ratio: bodySize > 0 ? bodyLH / bodySize : 0,
    heading_line_height_ratio: h1Size > 0 ? h1LH / h1Size : 0,
    gap_cv: gapCV,
    boxed_ink_ratio: boxedInkRatio,
    max_nested_card_depth: maxNestedCardDepth,
    nested_card_selector: nestedCardSel,
    primary_color_css: primaryColorCSS,
    page_bg_css: pageBG,
    page_text_css: pageText,
    surfaces,
    texts,
    near_miss_x_align_count: nearMissCount,
    worst_near_miss_selector: nearMissSel,
    card_footer_stagger_count: cardStaggerCount,
    card_stagger_selector: cardStaggerSel,
    above_fold_primary_cta_count: primaryCTAs,
    primary_cta_selector: primaryCTASel,
    max_pills_per_card: maxPillsPerCard,
    pill_spam_selector: pillSpamSel,
    semantic_pill_dilution_ratio: pillDilution,
    dominant_salience_ratio: dominantSalience,
    template_trifecta: templateTrifecta,
    gradient_hero_no_artifact: gradientHeroNoArtifact,
    uniform_card_monotony: uniformCardMonotony,
    redundant_banner_and_summary: redundantBannerAndSummary,
    template_tell_selector: templateTellSel,
    media_masks: masks
  });
})()`
