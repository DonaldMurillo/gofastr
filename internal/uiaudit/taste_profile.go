package uiaudit

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
)

// MetricBand defines an inclusive [Min, Max] target range for a continuous taste metric.
type MetricBand struct {
	Min float64 `json:"min,omitempty"`
	Max float64 `json:"max,omitempty"`
}

// TasteAnchors references optional golden/anti-golden PNGs for Tier 2 contact-sheet critique.
type TasteAnchors struct {
	Golden     string `json:"golden,omitempty"`
	AntiGolden string `json:"anti_golden,omitempty"`
}

// TasteMetricBands parameterizes Tier 0.5 aesthetic guardrails for a TasteProfile.
type TasteMetricBands struct {
	WhitespaceRatio          MetricBand `json:"whitespace_ratio,omitempty"`
	HeadingBodyRatio         MetricBand `json:"heading_body_ratio,omitempty"`
	MaxChromeChromaShare     float64    `json:"max_chrome_chroma_share,omitempty"`
	MaxAccentHues            int        `json:"max_accent_hues,omitempty"`
	MaxPrimaryCTAsAboveFold  int        `json:"max_primary_ctas_above_fold,omitempty"`
	MaxPillsPerCard          int        `json:"max_pills_per_card,omitempty"`
	MaxProseCharsPerLine     float64    `json:"max_prose_chars_per_line,omitempty"`
	MaxNestedCardDepth       int        `json:"max_nested_card_depth,omitempty"`
	MinEffectiveSurfaceSep   float64    `json:"min_effective_surface_sep,omitempty"`
	MinBodyAPCALc            float64    `json:"min_body_apca_lc,omitempty"`
	MinMutedAPCALc           float64    `json:"min_muted_apca_lc,omitempty"`
	MaxNearMissXAlign        int        `json:"max_near_miss_x_align,omitempty"`
	MaxDarkBrightIslandRatio float64    `json:"max_dark_bright_island_ratio,omitempty"`
	MaxRightEmptyRailRatio   float64    `json:"max_right_empty_rail_ratio,omitempty"`
	MinSobelEdgeGini         float64    `json:"min_sobel_edge_gini,omitempty"`
	MaxDistinctFontSizes     int        `json:"max_distinct_font_sizes,omitempty"`
	MaxDistinctFontFamilies  int        `json:"max_distinct_font_families,omitempty"`
}

// TasteProfile is a dual-mode design contract for pre-build guidance and post-render scoring.
type TasteProfile struct {
	Name               string           `json:"name"`
	BasePreset         string           `json:"base_preset,omitempty"`
	Description        string           `json:"description,omitempty"`
	Density            string           `json:"density,omitempty"`
	Blocking           bool             `json:"blocking,omitempty"`
	PreferredRecipes   []string         `json:"preferred_recipes,omitempty"`
	AvoidPatterns      []string         `json:"avoid_patterns,omitempty"`
	Metrics            TasteMetricBands `json:"metrics"`
	Anchors            TasteAnchors     `json:"anchors,omitempty"`
	CalibrationWeights string           `json:"calibration_weights,omitempty"`
}

// BuiltinTasteProfileNames returns the sorted names of all built-in taste presets.
func BuiltinTasteProfileNames() []string {
	return []string{"brutal", "default-product", "dense-terminal", "swiss-editorial", "warm-tactile"}
}

func defaultTasteMetricBands() TasteMetricBands {
	return TasteMetricBands{
		WhitespaceRatio:          MetricBand{Min: 0.26, Max: 0.72},
		HeadingBodyRatio:         MetricBand{Min: 1.40, Max: 3.00},
		MaxChromeChromaShare:     0.22,
		MaxAccentHues:            3,
		MaxPrimaryCTAsAboveFold:  2,
		MaxPillsPerCard:          3,
		MaxProseCharsPerLine:     92,
		MaxNestedCardDepth:       1,
		MinEffectiveSurfaceSep:   0.025,
		MinBodyAPCALc:            60,
		MinMutedAPCALc:           45,
		MaxNearMissXAlign:        2,
		MaxDarkBrightIslandRatio: 0.04,
		MaxRightEmptyRailRatio:   0.35,
		MinSobelEdgeGini:         0.12,
		MaxDistinctFontSizes:     7,
		MaxDistinctFontFamilies:  2,
	}
}

func buildBuiltinTasteProfile(name, desc, density string, recipes, avoid []string, tweak func(*TasteMetricBands)) *TasteProfile {
	m := defaultTasteMetricBands()
	if tweak != nil {
		tweak(&m)
	}
	return &TasteProfile{
		Name:             name,
		BasePreset:       name,
		Description:      desc,
		Density:          density,
		PreferredRecipes: recipes,
		AvoidPatterns:    avoid,
		Metrics:          m,
	}
}

// BuiltinTasteProfile returns a copy of a built-in preset by name.
func BuiltinTasteProfile(name string) (*TasteProfile, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "default-product", "default":
		return buildBuiltinTasteProfile(
			"default-product",
			"Balanced GoFastr web application craft: crisp typographic hierarchy, restrained accent budget, clear surface separation in light and dark modes.",
			"comfortable",
			[]string{
				"Single-row ui.Toolbar above tables/lists",
				"One dominant primary CTA above the fold per view",
				"Direct DataTable or RecordSummary instead of nested cards",
				"Neutral semantic badges except for live alert states",
			},
			[]string{
				"Centered SaaS hero + 3 equal cards + flat stat-card row trifecta",
				"Nested ui.Card inside ui.Card",
				"Decorative gradient hero with zero domain artifact",
				"Multiple competing filled primary buttons above the fold",
			},
			nil,
		), true

	case "swiss-editorial":
		return buildBuiltinTasteProfile(
			"swiss-editorial",
			"Typography-led editorial precision: generous open canvas, dramatic display scale, strict monochrome + single accent palette.",
			"spacious",
			[]string{
				"High-contrast editorial type scale (h1 >= 1.9x body) with crisp negative tracking",
				"Asymmetric focal composition with open whitespace margins",
				"Hairline rules and typographic alignment instead of boxed cards",
				"Prose measure bounded to 60-78ch",
			},
			[]string{
				"Boxed card grids wrapping short prose",
				"Multi-hue semantic pill rainbows",
				"Cramped toolbars competing with editorial headlines",
			},
			func(m *TasteMetricBands) {
				m.WhitespaceRatio = MetricBand{Min: 0.45, Max: 0.78}
				m.HeadingBodyRatio = MetricBand{Min: 1.90, Max: 3.60}
				m.MaxChromeChromaShare = 0.12
				m.MaxAccentHues = 2
				m.MaxPrimaryCTAsAboveFold = 1
				m.MaxPillsPerCard = 2
				m.MaxProseCharsPerLine = 78
			},
		), true

	case "dense-terminal":
		return buildBuiltinTasteProfile(
			"dense-terminal",
			"High-density operator & telemetry consoles: compact data tables, muted semantic status indicators, tight vertical rhythm without clutter.",
			"compact",
			[]string{
				"Compact MetricBand + DataTable with tabular numerals",
				"Sticky bounded sidebar navigation with independent main scroll",
				"Inline single-row filter bar with keyboard-first search",
			},
			[]string{
				"Tall marketing heroes on operational routes",
				"Oversized card padding wasting vertical viewport",
				"Un-themed bright white islands in dark mode",
			},
			func(m *TasteMetricBands) {
				m.WhitespaceRatio = MetricBand{Min: 0.15, Max: 0.45}
				m.HeadingBodyRatio = MetricBand{Min: 1.25, Max: 1.95}
				m.MaxChromeChromaShare = 0.15
				m.MaxAccentHues = 4
				m.MaxPrimaryCTAsAboveFold = 2
				m.MaxPillsPerCard = 4
				m.MinSobelEdgeGini = 0.08
			},
		), true

	case "warm-tactile":
		return buildBuiltinTasteProfile(
			"warm-tactile",
			"Craft & studio showcase aesthetic: warm surface hierarchy, breathing room around photography/artifacts, restrained 2-3 hue harmony.",
			"comfortable",
			[]string{
				"Lead artifact or imagery paired with calm editorial metadata",
				"Consistent card media aspect ratios and aligned footer baselines",
				"Subtle warm surface steps rather than harsh pure-black/pure-white contrast",
			},
			[]string{
				"Pure #000/#FFF halation glare in dark mode",
				"Uniform text-only card walls with no dominant lead",
				"Staggered media heights across sibling showcase cards",
			},
			func(m *TasteMetricBands) {
				m.WhitespaceRatio = MetricBand{Min: 0.32, Max: 0.62}
				m.HeadingBodyRatio = MetricBand{Min: 1.60, Max: 2.80}
				m.MaxChromeChromaShare = 0.22
				m.MaxAccentHues = 3
				m.MaxPrimaryCTAsAboveFold = 2
			},
		), true

	case "brutal":
		return buildBuiltinTasteProfile(
			"brutal",
			"High-contrast neo-brutalist preset aligned with theme.Brutal(): bold primary blocks (#FFD60A), crisp 2px borders, zero-radius geometry, strong type scale.",
			"comfortable",
			[]string{
				"Bold high-contrast primary accents bounded to 1-2 hues",
				"Crisp 2px structural borders and zero-radius containers",
				"Strong display heading scale (h1 >= 1.8x body)",
			},
			[]string{
				"Soft unfocused gradient heroes",
				"More than 2 competing chromatic accent hues",
				"Near-miss off-grid block alignment",
			},
			func(m *TasteMetricBands) {
				m.WhitespaceRatio = MetricBand{Min: 0.22, Max: 0.60}
				m.HeadingBodyRatio = MetricBand{Min: 1.75, Max: 3.40}
				m.MaxChromeChromaShare = 0.45
				m.MaxAccentHues = 2
				m.MaxPrimaryCTAsAboveFold = 2
			},
		), true

	default:
		return nil, false
	}
}

// ResolveTasteProfile loads the active TasteProfile from spec, project settings, file, or default.
func ResolveTasteProfile(spec, projectDir string, rs *RuleSetConfig) (*TasteProfile, string, error) {
	if spec = strings.TrimSpace(spec); spec != "" {
		if preset, ok := BuiltinTasteProfile(spec); ok {
			return preset, "preset:" + preset.Name, nil
		}
		p, err := LoadTasteProfileFile(spec)
		if err != nil {
			return nil, "", err
		}
		return p, spec, nil
	}

	if rs != nil && rs.Taste != nil {
		p := rs.Taste.clone()
		resolveProfileRelativePaths(p, projectDir)
		return p, "gofastr.settings.yml", nil
	}

	if projectDir != "" {
		standalone := filepath.Join(projectDir, ".gofastr", "taste-profile.yml")
		if _, err := os.Stat(standalone); err == nil {
			p, err := LoadTasteProfileFile(standalone)
			if err != nil {
				return nil, "", err
			}
			return p, standalone, nil
		}
	}

	p, _ := BuiltinTasteProfile("default-product")
	return p, "preset:default-product", nil
}

func resolveProfileRelativePaths(p *TasteProfile, baseDir string) {
	if p == nil || baseDir == "" {
		return
	}
	fix := func(val string) string {
		if val == "" || filepath.IsAbs(val) {
			return val
		}
		return filepath.Join(baseDir, val)
	}
	p.Anchors.Golden = fix(p.Anchors.Golden)
	p.Anchors.AntiGolden = fix(p.Anchors.AntiGolden)
	p.CalibrationWeights = fix(p.CalibrationWeights)
}

func (p *TasteProfile) clone() *TasteProfile {
	if p == nil {
		return nil
	}
	cp := *p
	cp.PreferredRecipes = append([]string(nil), p.PreferredRecipes...)
	cp.AvoidPatterns = append([]string(nil), p.AvoidPatterns...)
	return &cp
}

// LoadTasteProfileFile reads and validates a standalone `.gofastr/taste-profile.yml`.
func LoadTasteProfileFile(path string) (*TasteProfile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read taste profile %s: %w", path, err)
	}
	root, err := coreyaml.Parse(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	m, err := coreyaml.ExpectMap(root, path)
	if err != nil {
		return nil, err
	}
	p, err := decodeTasteProfileMap(m, path)
	if err != nil {
		return nil, err
	}
	resolveProfileRelativePaths(p, filepath.Dir(path))
	return p, nil
}

var (
	tasteProfileKeys = map[string]bool{
		"name": true, "profile": true, "extends": true, "description": true, "density": true,
		"blocking": true, "taste_blocking": true, "preferred_recipes": true, "avoid_patterns": true,
		"metrics": true, "taste_metrics": true, "anchors": true, "calibration_weights": true,
	}
	tasteMetricKeys = map[string]bool{
		"whitespace_ratio": true, "heading_body_ratio": true, "max_chrome_chroma_share": true,
		"max_accent_hues": true, "max_primary_ctas_above_fold": true, "max_pills_per_card": true,
		"max_prose_chars_per_line": true, "max_nested_card_depth": true, "min_effective_surface_sep": true,
		"min_body_apca_lc": true, "min_muted_apca_lc": true, "max_near_miss_x_align": true,
		"max_dark_bright_island_ratio": true, "max_right_empty_rail_ratio": true, "min_sobel_edge_gini": true,
		"max_distinct_font_sizes": true, "max_distinct_font_families": true,
	}
	tasteAnchorKeys = map[string]bool{"golden": true, "anti_golden": true}
	bandKeys        = map[string]bool{"min": true, "max": true}
)

func decodeTasteProfileMap(m map[string]*coreyaml.Node, ctx string) (*TasteProfile, error) {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !tasteProfileKeys[k] {
			return nil, fmt.Errorf("%s: unknown taste profile key %q", ctx, k)
		}
	}
	return decodeTasteProfileSubset(m, ctx)
}

func decodeTasteProfileSubset(m map[string]*coreyaml.Node, ctx string) (*TasteProfile, error) {
	p, err := decodeBaseTasteProfile(m, ctx)
	if err != nil {
		return nil, err
	}
	if err := decodeTasteProfileMetadata(m, p, ctx); err != nil {
		return nil, err
	}
	if err := decodeTasteProfileLists(m, p, ctx); err != nil {
		return nil, err
	}
	if an := m["anchors"]; an != nil {
		if err := decodeTasteProfileAnchors(an, &p.Anchors, ctx+".anchors"); err != nil {
			return nil, err
		}
	}
	metricsNode := m["metrics"]
	if metricsNode == nil {
		metricsNode = m["taste_metrics"]
	}
	if metricsNode != nil {
		if err := decodeTasteMetricOverrides(metricsNode, &p.Metrics, ctx+".metrics"); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func decodeBaseTasteProfile(m map[string]*coreyaml.Node, ctx string) (*TasteProfile, error) {
	baseName := "default-product"
	for _, k := range []string{"extends", "profile"} {
		if m[k] == nil {
			continue
		}
		s, err := yamlString(m[k], ctx+"."+k, true)
		if err != nil {
			return nil, err
		}
		baseName = s
	}
	p, ok := BuiltinTasteProfile(baseName)
	if !ok {
		return nil, fmt.Errorf("%s: unknown taste profile preset %q (available: %s)", ctx, baseName, strings.Join(BuiltinTasteProfileNames(), ", "))
	}
	return p, nil
}

func decodeTasteProfileMetadata(m map[string]*coreyaml.Node, p *TasteProfile, ctx string) error {
	if err := decodeOptTrimmedString(m["name"], ctx+".name", true, &p.Name, false); err != nil {
		return err
	}
	if err := decodeOptTrimmedString(m["description"], ctx+".description", false, &p.Description, true); err != nil {
		return err
	}
	if m["density"] != nil {
		s, err := yamlString(m["density"], ctx+".density", true)
		if err != nil {
			return err
		}
		switch s {
		case "comfortable", "compact", "spacious":
			p.Density = s
		default:
			return fmt.Errorf("%s.density must be comfortable, compact, or spacious", ctx)
		}
	}
	for _, k := range []string{"blocking", "taste_blocking"} {
		if m[k] == nil {
			continue
		}
		b, err := coreyaml.BoolValue(m[k], ctx+"."+k)
		if err != nil {
			return err
		}
		p.Blocking = b
	}
	return decodeOptTrimmedString(m["calibration_weights"], ctx+".calibration_weights", true, &p.CalibrationWeights, true)
}

func decodeOptTrimmedString(node *coreyaml.Node, ctx string, nonEmpty bool, dst *string, trim bool) error {
	if node == nil {
		return nil
	}
	s, err := yamlString(node, ctx, nonEmpty)
	if err != nil {
		return err
	}
	if trim {
		s = strings.TrimSpace(s)
	}
	*dst = s
	return nil
}

func decodeTasteProfileLists(m map[string]*coreyaml.Node, p *TasteProfile, ctx string) error {
	if m["preferred_recipes"] != nil {
		list, err := yamlStringList(m["preferred_recipes"], ctx+".preferred_recipes")
		if err != nil {
			return err
		}
		p.PreferredRecipes = list
	}
	if m["avoid_patterns"] != nil {
		list, err := yamlStringList(m["avoid_patterns"], ctx+".avoid_patterns")
		if err != nil {
			return err
		}
		p.AvoidPatterns = list
	}
	return nil
}

func decodeTasteProfileAnchors(node *coreyaml.Node, dst *TasteAnchors, ctx string) error {
	am, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(am)) {
		if !tasteAnchorKeys[k] {
			return fmt.Errorf("%s: unknown key %q", ctx, k)
		}
	}
	if err := decodeOptTrimmedString(am["golden"], ctx+".golden", true, &dst.Golden, true); err != nil {
		return err
	}
	return decodeOptTrimmedString(am["anti_golden"], ctx+".anti_golden", true, &dst.AntiGolden, true)
}

func decodeTasteMetricOverrides(node *coreyaml.Node, dst *TasteMetricBands, ctx string) error {
	mm, err := coreyaml.ExpectMap(node, ctx)
	if err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(mm)) {
		if !tasteMetricKeys[k] {
			return fmt.Errorf("%s: unknown key %q", ctx, k)
		}
	}
	if err := decodeTasteMetricBands(mm, dst, ctx); err != nil {
		return err
	}
	if err := decodeTasteFloatMetrics(mm, dst, ctx); err != nil {
		return err
	}
	return decodeTasteIntMetrics(mm, dst, ctx)
}

func decodeTasteMetricBands(mm map[string]*coreyaml.Node, dst *TasteMetricBands, ctx string) error {
	if v := mm["whitespace_ratio"]; v != nil {
		b, err := decodeBand(v, ctx+".whitespace_ratio", 0, 1)
		if err != nil {
			return err
		}
		dst.WhitespaceRatio = b
	}
	if v := mm["heading_body_ratio"]; v != nil {
		b, err := decodeBand(v, ctx+".heading_body_ratio", 1, 8)
		if err != nil {
			return err
		}
		dst.HeadingBodyRatio = b
	}
	return nil
}

func decodeTasteFloatMetrics(mm map[string]*coreyaml.Node, dst *TasteMetricBands, ctx string) error {
	for _, fp := range []struct {
		key string
		dst *float64
		lo  float64
		hi  float64
	}{
		{"max_chrome_chroma_share", &dst.MaxChromeChromaShare, 0.01, 1.0},
		{"max_prose_chars_per_line", &dst.MaxProseCharsPerLine, 40, 180},
		{"min_effective_surface_sep", &dst.MinEffectiveSurfaceSep, 0.0, 0.5},
		{"min_body_apca_lc", &dst.MinBodyAPCALc, 15, 106},
		{"min_muted_apca_lc", &dst.MinMutedAPCALc, 15, 106},
		{"max_dark_bright_island_ratio", &dst.MaxDarkBrightIslandRatio, 0.0, 1.0},
		{"max_right_empty_rail_ratio", &dst.MaxRightEmptyRailRatio, 0.05, 0.9},
		{"min_sobel_edge_gini", &dst.MinSobelEdgeGini, 0.0, 0.9},
	} {
		v := mm[fp.key]
		if v == nil {
			continue
		}
		f, err := yamlFloat(v, ctx+"."+fp.key)
		if err != nil || f < fp.lo || f > fp.hi {
			return fmt.Errorf("%s.%s must be in [%.2f, %.2f]", ctx, fp.key, fp.lo, fp.hi)
		}
		*fp.dst = f
	}
	return nil
}

func decodeTasteIntMetrics(mm map[string]*coreyaml.Node, dst *TasteMetricBands, ctx string) error {
	for _, ip := range []struct {
		key string
		dst *int
		lo  int
		hi  int
	}{
		{"max_accent_hues", &dst.MaxAccentHues, 1, 12},
		{"max_primary_ctas_above_fold", &dst.MaxPrimaryCTAsAboveFold, 1, 10},
		{"max_pills_per_card", &dst.MaxPillsPerCard, 1, 20},
		{"max_nested_card_depth", &dst.MaxNestedCardDepth, 1, 5},
		{"max_near_miss_x_align", &dst.MaxNearMissXAlign, 0, 20},
		{"max_distinct_font_sizes", &dst.MaxDistinctFontSizes, 2, 20},
		{"max_distinct_font_families", &dst.MaxDistinctFontFamilies, 1, 8},
	} {
		v := mm[ip.key]
		if v == nil {
			continue
		}
		n, err := yamlInt(v, ctx+"."+ip.key)
		if err != nil || n < ip.lo || n > ip.hi {
			return fmt.Errorf("%s.%s must be an integer in [%d, %d]", ctx, ip.key, ip.lo, ip.hi)
		}
		*ip.dst = n
	}
	return nil
}

func decodeBand(n *coreyaml.Node, ctx string, lo, hi float64) (MetricBand, error) {
	if n.Kind == coreyaml.List && len(n.List) == 2 {
		mn, err1 := yamlFloat(n.List[0], ctx+"[0]")
		mx, err2 := yamlFloat(n.List[1], ctx+"[1]")
		if err1 != nil || err2 != nil || mn < lo || mx > hi || mn > mx {
			return MetricBand{}, fmt.Errorf("%s must be [min, max] within [%.2f, %.2f]", ctx, lo, hi)
		}
		return MetricBand{Min: mn, Max: mx}, nil
	}
	m, err := coreyaml.ExpectMap(n, ctx)
	if err != nil {
		return MetricBand{}, err
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !bandKeys[k] {
			return MetricBand{}, fmt.Errorf("%s: unknown key %q (want min, max)", ctx, k)
		}
	}
	mn, err1 := yamlFloat(m["min"], ctx+".min")
	mx, err2 := yamlFloat(m["max"], ctx+".max")
	if err1 != nil || err2 != nil || mn < lo || mx > hi || mn > mx {
		return MetricBand{}, fmt.Errorf("%s must specify min <= max within [%.2f, %.2f]", ctx, lo, hi)
	}
	return MetricBand{Min: mn, Max: mx}, nil
}

type tasteSignalAdder func(metric, ruleID, sel string, measured float64, band string, penalty float64, summary, fix string)

// EvaluateTasteProfile runs Tier 0.5 + Tier 1a scoring and returns an advisory assessment and findings.
func EvaluateTasteProfile(snap *PageSnapshot, mask *NodeMask, profile *TasteProfile, model *BradleyTerryModel) (*TasteAssessment, []AuditFinding) {
	if snap == nil || snap.Taste == nil {
		return nil, nil
	}
	if profile == nil {
		profile, _ = BuiltinTasteProfile("default-product")
	}
	if model == nil {
		model = DefaultBradleyTerryModel()
	}

	tv := snap.Taste
	isDesktop := snap.Viewport.Width >= 1024
	isDark := strings.EqualFold(snap.Scheme, "dark")
	wsMin, wsMax := effectiveWhitespaceBounds(snap, profile.Metrics, isDesktop)

	var signals []TasteSignal
	add := func(metric, ruleID, sel string, measured float64, band string, penalty float64, summary, fix string) {
		signals = append(signals, TasteSignal{
			Metric:       metric,
			RuleID:       ruleID,
			Selector:     sel,
			Measured:     round3(measured),
			TargetBand:   band,
			Contribution: -round3(penalty),
			Summary:      summary,
			FixHint:      fix,
		})
	}

	if tv.HasDOMTelemetry {
		collectDOMTypographySignals(add, tv, profile.Metrics, isDesktop)
		collectDOMColorSignals(add, tv, profile.Metrics, isDark)
		collectDOMLayoutSignals(add, tv, profile.Metrics)
		collectDOMTemplateTellSignals(add, tv)
	}
	if tv.HasPixelTelemetry {
		collectPixelTasteSignals(add, tv, profile, wsMin, wsMax, isDesktop, isDark)
	}

	bt := model.Score(tv, profile)
	score := blendTasteScore(bt.Score, signals)
	signals = rankTopTasteSignals(signals, 3)

	assessment := &TasteAssessment{
		Profile:       profile.Name,
		Score:         math.Round(score*10) / 10,
		Confidence:    round3(bt.Confidence),
		Escalate:      bt.Escalate,
		EscalateWhy:   bt.EscalateWhy,
		WeakDecisions: signals,
	}
	return assessment, buildTasteFindings(snap, profile, assessment, signals)
}

func effectiveWhitespaceBounds(snap *PageSnapshot, m TasteMetricBands, isDesktop bool) (float64, float64) {
	pageKind := strings.ToLower(strings.TrimSpace(snap.Context.PageKind))
	wsMax := m.WhitespaceRatio.Max
	if pageKind == "form" || strings.Contains(strings.ToLower(snap.Context.Path), "login") {
		wsMax = math.Min(0.92, wsMax+0.16)
	}
	wsMin := m.WhitespaceRatio.Min
	if !isDesktop {
		wsMin = math.Max(0.10, wsMin-0.08)
	}
	return wsMin, wsMax
}

func isFlatTypeHierarchy(tv *TasteVector, m TasteMetricBands) bool {
	return tv.HeadingBodyRatio > 0 && tv.HeadingBodyRatio < m.HeadingBodyRatio.Min && tv.HeadingWeightDelta < 200
}

func isWeakSurfaceSeparation(tv *TasteVector, m TasteMetricBands) bool {
	hasSample := tv.HasSurfaceSamples || tv.WeakSurfaceSepCount > 0 || (tv.MinEffectiveSurfaceSep > 0 && tv.MinEffectiveSurfaceSep < 1.0)
	return hasSample && tv.MinEffectiveSurfaceSep < m.MinEffectiveSurfaceSep
}

func collectDOMTypographySignals(add tasteSignalAdder, tv *TasteVector, m TasteMetricBands, isDesktop bool) {
	if tv.H1FontSizePx > 0 && tv.BodyFontSizePx > 0 && isFlatTypeHierarchy(tv, m) {
		add("heading_body_ratio", "taste.flat_type_hierarchy", "h1", tv.HeadingBodyRatio,
			fmt.Sprintf("[%.2f, %.2f]", m.HeadingBodyRatio.Min, m.HeadingBodyRatio.Max),
			(m.HeadingBodyRatio.Min-tv.HeadingBodyRatio)*22.0,
			fmt.Sprintf("Flat heading hierarchy: h1/body ratio is %.2fx (%.0fpx / %.0fpx) with only %.0f weight delta", tv.HeadingBodyRatio, tv.H1FontSizePx, tv.BodyFontSizePx, tv.HeadingWeightDelta),
			fmt.Sprintf("Raise the primary heading scale into %.2f-%.2fx body size or add stronger weight/tracking contrast.", m.HeadingBodyRatio.Min, m.HeadingBodyRatio.Max))
	}
	if tv.HeadingMonotonicityViolations > 0 {
		add("heading_monotonicity_violations", "taste.heading_scale_inversion", "h1", float64(tv.HeadingMonotonicityViolations),
			"0", float64(tv.HeadingMonotonicityViolations)*14.0,
			fmt.Sprintf("Heading size hierarchy is inverted (%d violation(s), e.g. h2 > h1 or h1 < body)", tv.HeadingMonotonicityViolations),
			"Keep heading sizes strictly monotonic (h1 >= h2 >= h3 >= body) using GoFastr type tokens.")
	}
	if tv.DistinctFontSizes > m.MaxDistinctFontSizes {
		add("distinct_font_sizes", "taste.noisy_type_scale", "main", float64(tv.DistinctFontSizes),
			fmt.Sprintf("<= %d", m.MaxDistinctFontSizes), float64(tv.DistinctFontSizes-m.MaxDistinctFontSizes)*3.5,
			fmt.Sprintf("Noisy type ramp: %d distinct font sizes in main content (target <= %d)", tv.DistinctFontSizes, m.MaxDistinctFontSizes),
			"Consolidate typography onto 4-6 semantic token steps (display, section heading, card title, body, caption).")
	}
	if tv.DistinctFontFamilies > m.MaxDistinctFontFamilies {
		add("distinct_font_families", "taste.font_family_drift", "main", float64(tv.DistinctFontFamilies),
			fmt.Sprintf("<= %d", m.MaxDistinctFontFamilies), float64(tv.DistinctFontFamilies-m.MaxDistinctFontFamilies)*8.0,
			fmt.Sprintf("Incoherent typography: %d distinct non-monospace font families rendered", tv.DistinctFontFamilies),
			"Limit non-monospace typography to 1-2 paired font families via the theme token scale.")
	}
	if isDesktop && tv.MaxProseCharsPerLine > m.MaxProseCharsPerLine {
		add("max_prose_chars_per_line", "taste.wide_prose_measure", tv.ProseMeasureSelector, tv.MaxProseCharsPerLine,
			fmt.Sprintf("<= %.0fch", m.MaxProseCharsPerLine), (tv.MaxProseCharsPerLine-m.MaxProseCharsPerLine)*0.35,
			fmt.Sprintf("Wall-of-text prose measure (~%.0f characters/line > %.0fch target)", tv.MaxProseCharsPerLine, m.MaxProseCharsPerLine),
			"Constrain long-form prose containers to max-inline-size: 65ch-75ch for comfortable scanning.")
	}
	if tv.MaxNestedCardDepth > m.MaxNestedCardDepth {
		add("max_nested_card_depth", "taste.nested_cards", tv.NestedCardSelector, float64(tv.MaxNestedCardDepth),
			fmt.Sprintf("<= %d", m.MaxNestedCardDepth), float64(tv.MaxNestedCardDepth-m.MaxNestedCardDepth)*16.0,
			fmt.Sprintf("Card-inside-card nesting detected (depth=%d)", tv.MaxNestedCardDepth),
			"Replace inner ui.Card wrappers with direct typography, dividers, or DetailList/RecordSummary inside one outer surface.")
	}
}

func collectDOMColorSignals(add tasteSignalAdder, tv *TasteVector, m TasteMetricBands, isDark bool) {
	if isWeakSurfaceSeparation(tv, m) {
		summary := fmt.Sprintf("Surface merges into parent background (effective separation %.3f < %.3f)", tv.MinEffectiveSurfaceSep, m.MinEffectiveSurfaceSep)
		if tv.WeakSurfaceSepCount > 0 {
			summary = fmt.Sprintf("Surface merges into parent background (effective separation %.3f < %.3f on %d surface(s))", tv.MinEffectiveSurfaceSep, m.MinEffectiveSurfaceSep, tv.WeakSurfaceSepCount)
		}
		add("min_effective_surface_sep", "taste.merged_surface_elevation", tv.WorstSurfaceSepSelector, tv.MinEffectiveSurfaceSep,
			fmt.Sprintf(">= %.3f", m.MinEffectiveSurfaceSep), (m.MinEffectiveSurfaceSep-tv.MinEffectiveSurfaceSep)*450.0+6.0,
			summary,
			"Increase surface lightness delta (ΔL >= 0.035 in OKLab) or add a visible contrasting border token so cards separate cleanly in both light and dark modes.")
	}
	if isDark && tv.DarkGlareDetected {
		add("dark_glare_detected", "taste.dark_halation_glare", "body", 1, "false", 12.0,
			"Pure #000 background paired with pure #FFF text causes dark-mode halation glare",
			"Use elevated charcoal surfaces (e.g. #09090B / #111114) and softened off-white ink (#F4F4F5) instead of pure black/white.")
	}
	if isDark && !tv.DarkElevationMonotonic {
		add("dark_elevation_monotonic", "taste.dark_elevation_inverted", tv.WorstSurfaceSepSelector, 0, "true", 10.0,
			"Dark-mode card surface sinks darker than its canvas without a separating border",
			"Keep dark-mode elevation monotonic (L_bg < L_surface < L_surface_soft) so raised containers read above the page canvas.")
	}
	if measured, targetStr, low := worstLowAPCA(tv, m); low {
		summary := fmt.Sprintf("Low rendered perceptual contrast (APCA Lc=%.1f, target %s)", measured, targetStr)
		if tv.LowContrastTextCount > 0 {
			summary = fmt.Sprintf("Low rendered perceptual contrast (APCA Lc=%.1f on %d text element(s))", measured, tv.LowContrastTextCount)
		}
		add("min_apca_lc", "taste.low_apca_contrast", tv.WorstContrastSelector, measured, targetStr,
			math.Max(6.0, (m.MinMutedAPCALc-measured)*0.45+8.0),
			summary,
			"Raise foreground ink contrast against its composited surface background (target APCA Lc >= 60 for body, >= 45 for secondary/muted text).")
	}
}

func worstLowAPCA(tv *TasteVector, m TasteMetricBands) (float64, string, bool) {
	hasBody, hasMuted := textContrastPresence(tv)
	bodyLow := hasBody && tv.MinBodyAPCALc < m.MinBodyAPCALc
	mutedLow := hasMuted && tv.MinMutedAPCALc < m.MinMutedAPCALc
	if !bodyLow && !mutedLow {
		return 0, "", false
	}
	if mutedLow && (!bodyLow || tv.MinMutedAPCALc < tv.MinBodyAPCALc) {
		return tv.MinMutedAPCALc, fmt.Sprintf("Lc >= %.0f (muted)", m.MinMutedAPCALc), true
	}
	return tv.MinBodyAPCALc, fmt.Sprintf("Lc >= %.0f", m.MinBodyAPCALc), true
}

func textContrastPresence(tv *TasteVector) (hasBody, hasMuted bool) {
	hasBody = tv.HasBodyContrast || tv.MinBodyAPCALc > 0
	hasMuted = tv.HasMutedContrast || tv.MinMutedAPCALc > 0
	if !hasBody && !hasMuted && tv.LowContrastTextCount > 0 {
		hasBody = true
	}
	return hasBody, hasMuted
}

func collectDOMLayoutSignals(add tasteSignalAdder, tv *TasteVector, m TasteMetricBands) {
	if tv.NearMissXAlignCount > m.MaxNearMissXAlign {
		add("near_miss_x_align_count", "taste.near_miss_alignment", tv.WorstNearMissSelector, float64(tv.NearMissXAlignCount),
			fmt.Sprintf("<= %d", m.MaxNearMissXAlign), float64(tv.NearMissXAlignCount-m.MaxNearMissXAlign)*4.5,
			fmt.Sprintf("%d near-miss X-axis alignment offset(s) (5-18px drift between stacked sections/blocks)", tv.NearMissXAlignCount),
			"Snap sibling headers, toolbars, and content blocks to one shared container inline padding and grid edge.")
	}
	if tv.CardFooterStaggerCount > 0 {
		add("card_footer_stagger_count", "taste.card_footer_stagger", tv.CardStaggerSelector, float64(tv.CardFooterStaggerCount),
			"0", float64(tv.CardFooterStaggerCount)*9.0,
			fmt.Sprintf("Sibling card footers/CTAs stagger vertically across %d row(s)", tv.CardFooterStaggerCount),
			"Use flex-column cards with margin-block-start: auto on the footer so sibling row actions share a clean baseline.")
	}
	if tv.AboveFoldPrimaryCTACount > m.MaxPrimaryCTAsAboveFold {
		add("above_fold_primary_cta_count", "taste.cta_competition", tv.PrimaryCTASelector, float64(tv.AboveFoldPrimaryCTACount),
			fmt.Sprintf("<= %d", m.MaxPrimaryCTAsAboveFold), float64(tv.AboveFoldPrimaryCTACount-m.MaxPrimaryCTAsAboveFold)*11.0,
			fmt.Sprintf("%d competing primary filled CTAs above the fold (target <= %d)", tv.AboveFoldPrimaryCTACount, m.MaxPrimaryCTAsAboveFold),
			"Keep one primary filled button for the main decision above the fold and demote secondary actions to outline or ghost variants.")
	}
	if tv.MaxPillsPerCard > m.MaxPillsPerCard {
		add("max_pills_per_card", "taste.pill_spam", tv.PillSpamSelector, float64(tv.MaxPillsPerCard),
			fmt.Sprintf("<= %d", m.MaxPillsPerCard), float64(tv.MaxPillsPerCard-m.MaxPillsPerCard)*6.5,
			fmt.Sprintf("Badge/pill clutter: %d pills inside a single card (target <= %d)", tv.MaxPillsPerCard, m.MaxPillsPerCard),
			"Keep at most 1-3 meaningful status badges per card and move metadata attributes into clean key-value text.")
	}
}

func collectDOMTemplateTellSignals(add tasteSignalAdder, tv *TasteVector) {
	if tv.TemplateTrifecta {
		add("template_trifecta", "taste.template_saas_trifecta", tv.TemplateTellSelector, 1, "false", 15.0,
			"Generic SaaS template trifecta detected (centered hero + equal cards + flat stat-card row)",
			"Lead with a domain-specific focal workspace or concrete artifact rather than a generic centered hero + 3-card + KPI row stack.")
	}
	if tv.GradientHeroNoArtifact {
		add("gradient_hero_no_artifact", "taste.decorative_gradient_hero", tv.TemplateTellSelector, 1, "false", 14.0,
			"Tall chromatic gradient hero (>= 260px) contains no concrete domain artifact",
			"Replace decorative empty gradient banners with a real domain artifact (live preview, table, illustration, or structured metric band) or tighten the header.")
	}
	if tv.UniformCardMonotony {
		add("uniform_card_monotony", "taste.uniform_card_monotony", tv.TemplateTellSelector, 1, "false", 11.0,
			"Uniform text-only card wall (>= 6 identical cards covering >55% of main with no focal lead)",
			"Break monotony with a clear lead record, DataTable, or asymmetric hierarchy instead of repeating identical bordered text cards.")
	}
	if tv.RedundantBannerAndSummary {
		add("redundant_banner_and_summary", "taste.redundant_top_chrome", tv.TemplateTellSelector, 1, "false", 9.0,
			"Both an alert banner and a RecordSummary compete above the fold",
			"Fold the status message into the RecordSummary or show alert banners only when an active warning requires action.")
	}
}

func collectPixelTasteSignals(add tasteSignalAdder, tv *TasteVector, profile *TasteProfile, wsMin, wsMax float64, isDesktop, isDark bool) {
	m := profile.Metrics
	collectFoldWhitespaceSignal(add, tv, profile, wsMin, wsMax, isDesktop)
	if isDark && tv.DarkBrightIslandRatio > m.MaxDarkBrightIslandRatio {
		add("dark_bright_island_ratio", "taste.dark_bright_island", "body", tv.DarkBrightIslandRatio,
			fmt.Sprintf("<= %.2f", m.MaxDarkBrightIslandRatio), (tv.DarkBrightIslandRatio-m.MaxDarkBrightIslandRatio)*180.0+10.0,
			fmt.Sprintf("Un-themed bright island in dark mode (%.1f%% of non-media UI pixels have L > 0.85)", tv.DarkBrightIslandRatio*100),
			"Replace hardcoded white backgrounds or unthemed SVGs with semantic surface tokens (var(--color-surface)) so dark mode stays cohesive.")
	}
	if tv.ChromeChromaShare > m.MaxChromeChromaShare {
		add("chrome_chroma_share", "taste.excessive_chrome_chroma", "body", tv.ChromeChromaShare,
			fmt.Sprintf("<= %.2f", m.MaxChromeChromaShare), (tv.ChromeChromaShare-m.MaxChromeChromaShare)*60.0,
			fmt.Sprintf("UI chrome oversaturated with accent color (%.1f%% chromatic chrome > %.0f%% budget for %s)", tv.ChromeChromaShare*100, m.MaxChromeChromaShare*100, profile.Name),
			"Reserve high-chroma fills for primary actions and active states; keep surrounding chrome neutral.")
	}
	if tv.ChromeHueClusters > m.MaxAccentHues {
		add("chrome_hue_clusters", "taste.rainbow_chrome_palette", "body", float64(tv.ChromeHueClusters),
			fmt.Sprintf("<= %d", m.MaxAccentHues), float64(tv.ChromeHueClusters-m.MaxAccentHues)*7.0,
			fmt.Sprintf("Fragmented palette: %d distinct chromatic hue clusters in UI chrome (target <= %d for %s)", tv.ChromeHueClusters, m.MaxAccentHues, profile.Name),
			"Consolidate chrome colors around one primary brand hue plus restrained neutral/semantic tokens.")
	}
	if isDesktop && tv.RightEmptyRailRatio > m.MaxRightEmptyRailRatio {
		add("right_empty_rail_ratio", "taste.asymmetric_right_void", "main", tv.RightEmptyRailRatio,
			fmt.Sprintf("<= %.2f", m.MaxRightEmptyRailRatio), (tv.RightEmptyRailRatio-m.MaxRightEmptyRailRatio)*35.0,
			fmt.Sprintf("Unbalanced layout: %.0f%% right-side empty void on desktop", tv.RightEmptyRailRatio*100),
			"Center the constrained container or pair the left column with a complementary detail/summary rail so the canvas balances horizontally.")
	}
	if isDesktop && tv.SobelMeanEdgeDensity > 0.05 && tv.SobelEdgeGini < m.MinSobelEdgeGini {
		add("sobel_edge_gini", "taste.flat_visual_energy", "main", tv.SobelEdgeGini,
			fmt.Sprintf(">= %.2f", m.MinSobelEdgeGini), (m.MinSobelEdgeGini-tv.SobelEdgeGini)*50.0,
			fmt.Sprintf("Uniform visual energy across 4x4 grid (Sobel Gini=%.2f < %.2f): no clear focal anchor", tv.SobelEdgeGini, m.MinSobelEdgeGini),
			"Establish 1-2 dominant focal anchors surrounded by calmer negative space so the eye lands immediately.")
	}
}

func collectFoldWhitespaceSignal(add tasteSignalAdder, tv *TasteVector, profile *TasteProfile, wsMin, wsMax float64, isDesktop bool) {
	if tv.FoldPixelsMasked {
		return
	}
	if tv.WhitespaceRatioAboveFold < wsMin {
		add("whitespace_ratio_above_fold", "taste.cramped_canvas", "main", tv.WhitespaceRatioAboveFold,
			fmt.Sprintf("[%.2f, %.2f]", wsMin, wsMax), (wsMin-tv.WhitespaceRatioAboveFold)*45.0,
			fmt.Sprintf("Cramped above-the-fold canvas (open figure-ground ratio %.0f%% < %.0f%% target for %s)", tv.WhitespaceRatioAboveFold*100, wsMin*100, profile.Name),
			"Increase outer breathing room and reduce bordered container density so the eye has clear resting space.")
	} else if tv.WhitespaceRatioAboveFold > wsMax && (tv.SobelMeanEdgeDensity < 0.02 || (isDesktop && tv.WhitespaceRatioAboveFold > 0.90)) {
		add("whitespace_ratio_above_fold", "taste.sparse_empty_canvas", "main", tv.WhitespaceRatioAboveFold,
			fmt.Sprintf("[%.2f, %.2f]", wsMin, wsMax), (tv.WhitespaceRatioAboveFold-wsMax)*28.0,
			fmt.Sprintf("Overly sparse above-the-fold canvas (open figure-ground ratio %.0f%% > %.0f%% target for %s)", tv.WhitespaceRatioAboveFold*100, wsMax*100, profile.Name),
			"Bring primary content higher above the fold or tighten excessive empty margins.")
	}
}

func blendTasteScore(btScore float64, signals []TasteSignal) float64 {
	totalPenalty := 0.0
	for _, s := range signals {
		totalPenalty += -s.Contribution
	}
	bandScore := 100.0 - math.Min(70.0, totalPenalty*0.75)
	return math.Max(0, math.Min(100, 0.55*btScore+0.45*bandScore))
}

func rankTopTasteSignals(signals []TasteSignal, limit int) []TasteSignal {
	sort.SliceStable(signals, func(i, j int) bool {
		if signals[i].Contribution != signals[j].Contribution {
			return signals[i].Contribution < signals[j].Contribution
		}
		return signals[i].RuleID < signals[j].RuleID
	})
	if len(signals) > limit {
		return signals[:limit]
	}
	return signals
}

func buildTasteFindings(snap *PageSnapshot, profile *TasteProfile, assessment *TasteAssessment, signals []TasteSignal) []AuditFinding {
	findings := make([]AuditFinding, 0, len(signals))
	hash := snap.LayoutHash()
	for _, sig := range signals {
		sev := SeverityLow
		if -sig.Contribution >= 14.0 {
			sev = SeverityMedium
		}
		findings = append(findings, AuditFinding{
			RuleID:         sig.RuleID,
			Kind:           "taste",
			Advisory:       !profile.Blocking,
			Severity:       sev,
			Route:          snap.Context.Path,
			Viewport:       snap.Viewport.Name,
			Scheme:         snap.Scheme,
			Selector:       sig.Selector,
			SourceFile:     snap.Context.SourceFile,
			Summary:        sig.Summary,
			Evidence:       fmt.Sprintf("profile=%s metric=%s measured=%.3f target=%s (taste_score=%.1f/100)", profile.Name, sig.Metric, sig.Measured, sig.TargetBand, assessment.Score),
			Measured:       &Measurement{Metric: sig.Metric, Size: -sig.Contribution},
			FixHint:        sig.FixHint,
			Stage:          StageTasteEngine,
			Confidence:     assessment.Confidence,
			LayoutHash:     hash,
			ScreenshotPath: snap.ScreenshotPath,
		})
	}
	return findings
}
