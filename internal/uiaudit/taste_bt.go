package uiaudit

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

//go:embed taste_weights_v1.json
var embeddedTasteWeightsJSON []byte

// TasteFeatureNames returns the canonical ordered feature vector for the Bradley-Terry scorer.
func TasteFeatureNames() []string {
	return []string{
		"heading_body_ratio",
		"heading_weight_delta",
		"distinct_font_sizes",
		"distinct_font_families",
		"heading_monotonicity_violations",
		"max_prose_chars_per_line",
		"body_line_height_dev",
		"gap_cv",
		"whitespace_above_fold",
		"whitespace_dev_from_mid",
		"boxed_ink_ratio",
		"max_nested_card_depth",
		"sobel_mean_edge_density",
		"sobel_edge_gini",
		"right_empty_rail_ratio",
		"min_effective_surface_sep",
		"weak_surface_sep_count",
		"dark_bright_island_ratio",
		"chrome_chroma_share",
		"chrome_hue_clusters",
		"min_apca_lc",
		"near_miss_x_align_count",
		"above_fold_primary_cta_count",
		"template_tell_score",
	}
}

// ExtractTasteFeatures converts a TasteVector into the fixed-length numeric feature vector.
func ExtractTasteFeatures(tv *TasteVector) []float64 {
	if tv == nil {
		tv = &TasteVector{}
	}
	hbr := defaultIfNonPositive(tv.HeadingBodyRatio, 1.8)
	hwd := defaultIfFalse(hasHeadingWeightDelta(tv), tv.HeadingWeightDelta, 200)
	prose := defaultIfNonPositive(tv.MaxProseCharsPerLine, 65)
	ws := defaultIfFalse(tv.HasPixelTelemetry && !tv.FoldPixelsMasked, tv.WhitespaceRatioAboveFold, 0.48)
	minSep := defaultIfFalse(tv.HasDOMTelemetry && tv.HasSurfaceSamples, tv.MinEffectiveSurfaceSep, 0.08)
	gini := defaultIfFalse(tv.HasPixelTelemetry, tv.SobelEdgeGini, 0.28)

	return []float64{
		hbr,
		hwd,
		float64(tv.DistinctFontSizes),
		float64(tv.DistinctFontFamilies),
		float64(tv.HeadingMonotonicityViolations),
		prose,
		bodyLineHeightDeviation(tv.BodyLineHeightRatio),
		tv.GapCV,
		ws,
		math.Abs(ws - 0.50),
		tv.BoxedInkRatio,
		float64(tv.MaxNestedCardDepth),
		tv.SobelMeanEdgeDensity,
		gini,
		tv.RightEmptyRailRatio,
		minSep,
		float64(tv.WeakSurfaceSepCount),
		tv.DarkBrightIslandRatio,
		tv.ChromeChromaShare,
		float64(tv.ChromeHueClusters),
		minTasteAPCA(tv),
		float64(tv.NearMissXAlignCount),
		float64(tv.AboveFoldPrimaryCTACount),
		templateTellScore(tv),
	}
}

func defaultIfNonPositive(v, fallback float64) float64 {
	if v <= 0 {
		return fallback
	}
	return v
}

func defaultIfFalse(ok bool, v, fallback float64) float64 {
	if !ok {
		return fallback
	}
	return v
}

func hasHeadingWeightDelta(tv *TasteVector) bool {
	if !tv.HasDOMTelemetry {
		return false
	}
	if tv.HasHeadingWeight || (tv.H1FontWeight > 0 && tv.BodyFontWeight > 0) || tv.HeadingWeightDelta != 0 {
		return true
	}
	return tv.HeadingBodyRatio > 0 && tv.H1FontWeight == 0 && tv.BodyFontWeight == 0
}

func bodyLineHeightDeviation(ratio float64) float64 {
	if ratio <= 0 {
		return 0
	}
	if ratio < 1.38 {
		return 1.38 - ratio
	}
	if ratio > 1.75 {
		return ratio - 1.75
	}
	return 0
}

func minTasteAPCA(tv *TasteVector) float64 {
	if !tv.HasDOMTelemetry {
		return 75.0
	}
	hasBody, hasMuted := textContrastPresence(tv)
	if !hasBody && !hasMuted {
		return 75.0
	}
	minAPCA := 108.0
	if hasBody {
		minAPCA = tv.MinBodyAPCALc
	}
	if hasMuted && tv.MinMutedAPCALc < minAPCA {
		minAPCA = tv.MinMutedAPCALc
	}
	return minAPCA
}

func templateTellScore(tv *TasteVector) float64 {
	tells := 0.0
	if tv.TemplateTrifecta {
		tells += 1.0
	}
	if tv.GradientHeroNoArtifact {
		tells += 1.0
	}
	if tv.UniformCardMonotony {
		tells += 0.8
	}
	if tv.RedundantBannerAndSummary {
		tells += 0.6
	}
	if tv.CardFooterStaggerCount > 0 {
		tells += 0.6
	}
	if tv.MaxPillsPerCard >= 4 {
		tells += 0.5
	}
	return tells
}

// BradleyTerryModel is the Tier 1a pure-Go pairwise preference scorer with bootstrap ensemble.
type BradleyTerryModel struct {
	Version      string               `json:"version"`
	TrainedPairs int                  `json:"trained_pairs,omitempty"`
	ValAccuracy  float64              `json:"val_accuracy,omitempty"`
	FeatureNames []string             `json:"feature_names"`
	Means        []float64            `json:"means"`
	Stds         []float64            `json:"stds"`
	BaseWeights  []float64            `json:"base_weights"`
	Bias         float64              `json:"bias"`
	Ensemble     [][]float64          `json:"ensemble,omitempty"`
	DeltaWeights map[string][]float64 `json:"delta_weights,omitempty"`
}

// BTScoreResult is the output of scoring one TasteVector with BradleyTerryModel.
type BTScoreResult struct {
	Score        float64
	Confidence   float64
	EnsembleStd  float64
	Escalate     bool
	EscalateWhy  string
	Attributions map[string]float64
}

var (
	defaultBTOnce  sync.Once
	defaultBTModel *BradleyTerryModel
)

// DefaultBradleyTerryModel returns the embedded zero-download Tier 1a Bradley-Terry model.
func DefaultBradleyTerryModel() *BradleyTerryModel {
	defaultBTOnce.Do(func() {
		var m BradleyTerryModel
		if err := json.Unmarshal(embeddedTasteWeightsJSON, &m); err == nil && len(m.BaseWeights) == len(TasteFeatureNames()) {
			defaultBTModel = &m
			return
		}
		defaultBTModel = fallbackBradleyTerryModel()
	})
	return defaultBTModel
}

// LoadBradleyTerryModel loads a team-calibrated Bradley-Terry weights JSON file from disk.
func LoadBradleyTerryModel(path string) (*BradleyTerryModel, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read calibration weights %s: %w", path, err)
	}
	var m BradleyTerryModel
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("decode calibration weights %s: %w", path, err)
	}
	wantNames := TasteFeatureNames()
	want := len(wantNames)
	if len(m.BaseWeights) != want || len(m.Means) != want || len(m.Stds) != want {
		return nil, fmt.Errorf("calibration weights %s feature mismatch: got %d, want %d", path, len(m.BaseWeights), want)
	}
	if !slices.Equal(m.FeatureNames, wantNames) {
		return nil, fmt.Errorf("calibration weights %s feature_names mismatch", path)
	}
	return &m, nil
}

// SaveBradleyTerryModel writes a trained Bradley-Terry model as formatted JSON.
func SaveBradleyTerryModel(path string, m *BradleyTerryModel) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return fileperm.ReplaceOwnerOnly(path, append(data, '\n'))
}

func (m *BradleyTerryModel) normalize(raw []float64) []float64 {
	n := len(raw)
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		mean := 0.0
		std := 1.0
		if i < len(m.Means) {
			mean = m.Means[i]
		}
		if i < len(m.Stds) && m.Stds[i] > 1e-6 {
			std = m.Stds[i]
		}
		z := (raw[i] - mean) / std
		if z > 4.0 {
			z = 4.0
		} else if z < -4.0 {
			z = -4.0
		}
		out[i] = z
	}
	return out
}

func (m *BradleyTerryModel) profileDelta(profile *TasteProfile, dim int) []float64 {
	if profile == nil || len(m.DeltaWeights) == 0 {
		return nil
	}
	if d, ok := m.DeltaWeights[profile.Name]; ok && len(d) == dim {
		return d
	}
	if d, ok := m.DeltaWeights[profile.BasePreset]; ok && len(d) == dim {
		return d
	}
	return nil
}

func (m *BradleyTerryModel) effectiveWeights(profile *TasteProfile) []float64 {
	w := append([]float64(nil), m.BaseWeights...)
	for i, d := range m.profileDelta(profile, len(w)) {
		w[i] += d
	}
	return w
}

// Score computes a 0..100 preference score, bootstrap agreement, ESCALATE flag, and attributions.
func (m *BradleyTerryModel) Score(vec *TasteVector, profile *TasteProfile) BTScoreResult {
	if m == nil {
		m = DefaultBradleyTerryModel()
	}
	names := TasteFeatureNames()
	x := m.normalize(ExtractTasteFeatures(vec))
	w := m.effectiveWeights(profile)

	logit := m.Bias
	attr := make(map[string]float64, len(names))
	for i := 0; i < len(w) && i < len(x); i++ {
		c := w[i] * x[i]
		logit += c
		if i < len(names) {
			attr[names[i]] = round3(c)
		}
	}
	score := sigmoid(logit) * 100.0
	ensStd := m.ensembleStd(x, profile)
	conf := math.Max(0.30, math.Min(0.98, 1.0-ensStd/28.0))
	escalate, why := classifyBTEscalation(score, ensStd, len(m.Ensemble))

	return BTScoreResult{
		Score:        score,
		Confidence:   conf,
		EnsembleStd:  round3(ensStd),
		Escalate:     escalate,
		EscalateWhy:  why,
		Attributions: attr,
	}
}

func (m *BradleyTerryModel) ensembleStd(x []float64, profile *TasteProfile) float64 {
	if len(m.Ensemble) < 2 {
		return 0
	}
	delta := m.profileDelta(profile, len(x))
	scores := make([]float64, 0, len(m.Ensemble))
	meanS := 0.0
	for _, fw := range m.Ensemble {
		if len(fw) != len(x) {
			continue
		}
		fs := sigmoid(m.foldLogit(fw, delta, x)) * 100.0
		scores = append(scores, fs)
		meanS += fs
	}
	if len(scores) < 2 {
		return 0
	}
	meanS /= float64(len(scores))
	variance := 0.0
	for _, fs := range scores {
		d := fs - meanS
		variance += d * d
	}
	return math.Sqrt(variance / float64(len(scores)))
}

func (m *BradleyTerryModel) foldLogit(fw, delta, x []float64) float64 {
	fl := m.Bias
	for i := range x {
		wi := fw[i]
		if len(delta) == len(x) {
			wi += delta[i]
		}
		fl += wi * x[i]
	}
	return fl
}

func classifyBTEscalation(score, ensStd float64, folds int) (bool, string) {
	if ensStd >= 11.0 {
		return true, fmt.Sprintf("Bradley-Terry bootstrap ensemble disagreement (std=%.1f pts across %d folds)", ensStd, folds)
	}
	if score >= 42.0 && score <= 58.0 && ensStd >= 6.5 {
		return true, fmt.Sprintf("borderline taste score %.1f/100 with ensemble uncertainty std=%.1f", score, ensStd)
	}
	return false, ""
}

// PredictPairProb returns P(better > worse) in (0, 1) under this Bradley-Terry model.
func (m *BradleyTerryModel) PredictPairProb(better, worse *TasteVector, profile *TasteProfile) float64 {
	xA := m.normalize(ExtractTasteFeatures(better))
	xB := m.normalize(ExtractTasteFeatures(worse))
	w := m.effectiveWeights(profile)
	dotVal := 0.0
	for i := 0; i < len(w) && i < len(xA); i++ {
		dotVal += w[i] * (xA[i] - xB[i])
	}
	return sigmoid(dotVal)
}

// TastePair is one pairwise aesthetic preference label: Better > Worse.
type TastePair struct {
	AppID       string       `json:"app_id,omitempty"`
	Profile     string       `json:"profile,omitempty"`
	Scheme      string       `json:"scheme,omitempty"`
	BetterLabel string       `json:"better_label,omitempty"`
	WorseLabel  string       `json:"worse_label,omitempty"`
	Note        string       `json:"note,omitempty"`
	Better      *TasteVector `json:"better"`
	Worse       *TasteVector `json:"worse"`
}

// AppendTastePair appends a labeled pairwise record to a JSONL file.
func AppendTastePair(path string, pair TastePair) error {
	if pair.Better == nil || pair.Worse == nil {
		return fmt.Errorf("taste pair requires both better and worse TasteVectors")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(pair)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// LoadTastePairs reads a JSONL file of labeled TastePair entries.
func LoadTastePairs(path string) ([]TastePair, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var pairs []TastePair
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var p TastePair
		if err := json.Unmarshal([]byte(line), &p); err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, lineNo, err)
		}
		if p.Better == nil || p.Worse == nil {
			return nil, fmt.Errorf("%s:%d: missing better/worse taste vector", path, lineNo)
		}
		pairs = append(pairs, p)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return pairs, nil
}

// TrainBTOpts configures pure-Go L2-regularized Bradley-Terry training.
type TrainBTOpts struct {
	Lambda      float64
	Steps       int
	LR          float64
	Folds       int
	Seed        int64
	PriorModel  *BradleyTerryModel
	PriorWeight float64
}

// TrainBTReport summarizes Bradley-Terry training and app-grouped held-out validation.
type TrainBTReport struct {
	Pairs          int     `json:"pairs"`
	DistinctApps   int     `json:"distinct_apps"`
	TrainAccuracy  float64 `json:"train_accuracy"`
	ValAccuracy    float64 `json:"val_accuracy"`
	ValSplitMethod string  `json:"val_split_method"`
	EnsembleFolds  int     `json:"ensemble_folds"`
}

// TrainBradleyTerry fits an L2-regularized Bradley-Terry model, bootstrap ensemble, and CV report.
func TrainBradleyTerry(pairs []TastePair, opts TrainBTOpts) (*BradleyTerryModel, TrainBTReport, error) {
	pairs = filterDistinctTastePairs(pairs)
	if len(pairs) < 4 {
		return nil, TrainBTReport{}, fmt.Errorf("need at least 4 distinct labeled pairs to train Bradley-Terry model (got %d)", len(pairs))
	}
	opts = defaultTrainBTOpts(opts)

	names := TasteFeatureNames()
	d := len(names)
	betterRaw, worseRaw, means, stds := extractPairFeatureStats(pairs, d)

	model := &BradleyTerryModel{
		Version:      "bt-v1",
		TrainedPairs: len(pairs),
		FeatureNames: names,
		Means:        roundSlice3(means),
		Stds:         roundSlice3(stds),
		Bias:         1.15,
		DeltaWeights: defaultProfileDeltas(),
	}

	diffs := buildNormalizedPairDiffs(model, betterRaw, worseRaw, d)
	priorW, priorPull := resolvePriorPull(opts, d)

	allIdx := make([]int, len(pairs))
	for i := range allIdx {
		allIdx[i] = i
	}
	model.BaseWeights = roundSlice4(fitBTLogistic(diffs, allIdx, d, opts.Lambda, opts.LR, opts.Steps, priorW, priorPull))
	model.Ensemble = fitBootstrapEnsemble(diffs, d, opts, priorW, priorPull)
	fitProfileDeltas(pairs, diffs, model.BaseWeights, model.DeltaWeights, opts)

	trainCorrect := countCorrectDiffs(model.BaseWeights, diffs)
	trainAcc := float64(trainCorrect) / float64(len(pairs))

	appsMap, appKeys, allNamed := groupPairsByApp(pairs)
	splitMethod, valCorrect, valTotal := evaluateBTValidation(diffs, appsMap, appKeys, allNamed, d, opts, priorW, priorPull)
	valAcc := 0.0
	if valTotal > 0 {
		valAcc = float64(valCorrect) / float64(valTotal)
	}
	model.ValAccuracy = round3(valAcc)
	distinctApps := countDistinctNamedApps(pairs)

	return model, TrainBTReport{
		Pairs:          len(pairs),
		DistinctApps:   distinctApps,
		TrainAccuracy:  round3(trainAcc),
		ValAccuracy:    round3(valAcc),
		ValSplitMethod: splitMethod,
		EnsembleFolds:  len(model.Ensemble),
	}, nil
}

func filterDistinctTastePairs(pairs []TastePair) []TastePair {
	filtered := make([]TastePair, 0, len(pairs))
	for _, p := range pairs {
		if featureDiffNormSq(ExtractTasteFeatures(p.Better), ExtractTasteFeatures(p.Worse)) > 1e-8 {
			filtered = append(filtered, p)
		}
	}
	return filtered
}

func featureDiffNormSq(fa, fb []float64) float64 {
	diffNorm := 0.0
	for i := range fa {
		d := fa[i] - fb[i]
		diffNorm += d * d
	}
	return diffNorm
}

func defaultTrainBTOpts(opts TrainBTOpts) TrainBTOpts {
	if opts.Lambda <= 0 {
		opts.Lambda = 0.6
	}
	if opts.Steps <= 0 {
		opts.Steps = 350
	}
	if opts.LR <= 0 {
		opts.LR = 0.15
	}
	if opts.Folds <= 0 {
		opts.Folds = 5
	}
	if opts.Seed == 0 {
		opts.Seed = 42
	}
	return opts
}

func resolvePriorPull(opts TrainBTOpts, d int) ([]float64, float64) {
	var priorW []float64
	if opts.PriorModel != nil && len(opts.PriorModel.BaseWeights) == d {
		priorW = opts.PriorModel.BaseWeights
	}
	priorPull := opts.PriorWeight
	if priorPull <= 0 && priorW != nil {
		priorPull = 0.25
	}
	return priorW, priorPull
}

func extractPairFeatureStats(pairs []TastePair, d int) (betterRaw, worseRaw [][]float64, means, stds []float64) {
	betterRaw = make([][]float64, len(pairs))
	worseRaw = make([][]float64, len(pairs))
	means = make([]float64, d)
	for i, p := range pairs {
		betterRaw[i] = ExtractTasteFeatures(p.Better)
		worseRaw[i] = ExtractTasteFeatures(p.Worse)
		for j := 0; j < d; j++ {
			means[j] += betterRaw[i][j] + worseRaw[i][j]
		}
	}
	nSamples := float64(len(pairs) * 2)
	for j := 0; j < d; j++ {
		means[j] /= nSamples
	}
	stds = make([]float64, d)
	for i := range pairs {
		for j := 0; j < d; j++ {
			da := betterRaw[i][j] - means[j]
			db := worseRaw[i][j] - means[j]
			stds[j] += da*da + db*db
		}
	}
	for j := 0; j < d; j++ {
		stds[j] = math.Sqrt(stds[j] / nSamples)
		if stds[j] < 1e-4 {
			stds[j] = 1.0
		}
	}
	return betterRaw, worseRaw, means, stds
}

func buildNormalizedPairDiffs(model *BradleyTerryModel, betterRaw, worseRaw [][]float64, d int) [][]float64 {
	diffs := make([][]float64, len(betterRaw))
	for i := range betterRaw {
		xa := model.normalize(betterRaw[i])
		xb := model.normalize(worseRaw[i])
		diff := make([]float64, d)
		for j := 0; j < d; j++ {
			diff[j] = xa[j] - xb[j]
		}
		diffs[i] = diff
	}
	return diffs
}

func fitBootstrapEnsemble(diffs [][]float64, d int, opts TrainBTOpts, priorW []float64, priorPull float64) [][]float64 {
	rng := rand.New(rand.NewSource(opts.Seed))
	ensemble := make([][]float64, opts.Folds)
	for f := 0; f < opts.Folds; f++ {
		sampleIdx := make([]int, len(diffs))
		for i := range sampleIdx {
			sampleIdx[i] = rng.Intn(len(diffs))
		}
		ensemble[f] = roundSlice4(fitBTLogistic(diffs, sampleIdx, d, opts.Lambda, opts.LR, opts.Steps, priorW, priorPull))
	}
	return ensemble
}

func fitProfileDeltas(pairs []TastePair, diffs [][]float64, baseWeights []float64, dst map[string][]float64, opts TrainBTOpts) {
	byProfile := map[string][]int{}
	for i, p := range pairs {
		if prof := strings.TrimSpace(p.Profile); prof != "" && prof != "default-product" {
			byProfile[prof] = append(byProfile[prof], i)
		}
	}
	d := len(baseWeights)
	for prof, idxs := range byProfile {
		if len(idxs) < 4 {
			continue
		}
		wProf := fitBTLogistic(diffs, idxs, d, opts.Lambda*1.5, opts.LR, opts.Steps, baseWeights, 0.5)
		delta := make([]float64, d)
		for j := 0; j < d; j++ {
			delta[j] = round4(wProf[j] - baseWeights[j])
		}
		dst[prof] = delta
	}
}

func countCorrectDiffs(w []float64, diffs [][]float64) int {
	correct := 0
	for _, diff := range diffs {
		if dot(w, diff) > 0 {
			correct++
		}
	}
	return correct
}

func countDistinctNamedApps(pairs []TastePair) int {
	seen := map[string]bool{}
	for _, p := range pairs {
		if p.AppID != "" {
			seen[p.AppID] = true
		}
	}
	return len(seen)
}

func groupPairsByApp(pairs []TastePair) (map[string][]int, []string, bool) {
	appsMap := map[string][]int{}
	allNamed := true
	for i, p := range pairs {
		aid := p.AppID
		if aid == "" {
			allNamed = false
			aid = fmt.Sprintf("pair-%d", i)
		}
		appsMap[aid] = append(appsMap[aid], i)
	}
	appKeys := make([]string, 0, len(appsMap))
	for k := range appsMap {
		appKeys = append(appKeys, k)
	}
	sort.Strings(appKeys)
	return appsMap, appKeys, allNamed
}

func evaluateBTValidation(diffs [][]float64, appsMap map[string][]int, appKeys []string, allNamed bool, d int, opts TrainBTOpts, priorW []float64, priorPull float64) (string, int, int) {
	maxFolds := max(2, opts.Folds)
	if allNamed && len(appKeys) >= 2 {
		folds := partitionAppFolds(appsMap, appKeys, maxFolds)
		correct, total := runBTFolds(diffs, folds, d, opts, priorW, priorPull)
		return "app_grouped_cv", correct, total
	}
	folds := partitionPairFolds(len(diffs), maxFolds)
	correct, total := runBTFolds(diffs, folds, d, opts, priorW, priorPull)
	return "pair_cv", correct, total
}

func partitionAppFolds(appsMap map[string][]int, appKeys []string, maxFolds int) [][]int {
	k := min(len(appKeys), maxFolds)
	folds := make([][]int, k)
	for i, key := range appKeys {
		folds[i%k] = append(folds[i%k], appsMap[key]...)
	}
	return folds
}

func partitionPairFolds(n, maxFolds int) [][]int {
	k := min(n, maxFolds)
	folds := make([][]int, k)
	for i := 0; i < n; i++ {
		folds[i%k] = append(folds[i%k], i)
	}
	return folds
}

func runBTFolds(diffs [][]float64, folds [][]int, d int, opts TrainBTOpts, priorW []float64, priorPull float64) (int, int) {
	valCorrect, valTotal := 0, 0
	for _, heldIdx := range folds {
		trainIdx := excludePairIndices(len(diffs), heldIdx)
		if len(trainIdx) == 0 {
			continue
		}
		wFold := fitBTLogistic(diffs, trainIdx, d, opts.Lambda, opts.LR, opts.Steps, priorW, priorPull)
		for _, idx := range heldIdx {
			valTotal++
			if dot(wFold, diffs[idx]) > 0 {
				valCorrect++
			}
		}
	}
	return valCorrect, valTotal
}

func excludePairIndices(total int, excluded []int) []int {
	heldSet := make(map[int]bool, len(excluded))
	for _, idx := range excluded {
		heldSet[idx] = true
	}
	trainIdx := make([]int, 0, total-len(excluded))
	for i := 0; i < total; i++ {
		if !heldSet[i] {
			trainIdx = append(trainIdx, i)
		}
	}
	return trainIdx
}

func fitBTLogistic(diffs [][]float64, idxs []int, d int, lambda, lr float64, steps int, priorW []float64, priorPull float64) []float64 {
	w := make([]float64, d)
	if len(priorW) == d {
		copy(w, priorW)
	}
	if len(idxs) == 0 {
		return w
	}
	grad := make([]float64, d)
	for step := 0; step < steps; step++ {
		computeBTGradient(grad, w, diffs, idxs, lambda, priorW, priorPull)
		stepLR := lr * (0.15 + 0.85*0.5*(1.0+math.Cos(math.Pi*float64(step)/float64(steps))))
		for j := 0; j < d; j++ {
			w[j] -= stepLR * grad[j]
		}
	}
	return w
}

func computeBTGradient(grad, w []float64, diffs [][]float64, idxs []int, lambda float64, priorW []float64, priorPull float64) {
	d := len(w)
	usePrior := len(priorW) == d && priorPull > 0
	for j := 0; j < d; j++ {
		grad[j] = lambda * w[j]
		if usePrior {
			grad[j] += priorPull * (w[j] - priorW[j])
		}
	}
	n := float64(len(idxs))
	for _, idx := range idxs {
		diff := diffs[idx]
		errCoeff := -(1.0 - sigmoid(dot(w, diff))) / n
		for j := 0; j < d; j++ {
			grad[j] += errCoeff * diff[j]
		}
	}
}

func defaultProfileDeltas() map[string][]float64 {
	return map[string][]float64{
		"swiss-editorial": {
			0.35, 0.15, -0.10, -0.15, 0, -0.25, 0, -0.10, 0.35, 0,
			-0.25, -0.10, -0.15, 0.25, 0, 0, 0, 0, -0.35, -0.25, 0, -0.15, -0.20, -0.15,
		},
		"dense-terminal": {
			-0.15, 0, 0, 0, 0, 0, 0, 0, -0.35, 0.15,
			0.10, 0, 0.20, -0.10, 0, 0.10, 0, -0.20, -0.10, 0.10, 0.10, 0, 0.05, 0,
		},
		"warm-tactile": {
			0.10, 0.05, 0, 0, 0, -0.05, 0, 0, 0.10, 0,
			-0.10, -0.10, 0, 0.15, 0, 0.05, 0, -0.10, 0.05, -0.05, 0, 0, -0.05, -0.10,
		},
		"brutal": {
			0.25, 0.15, 0, 0, 0, 0, 0, 0, 0, 0,
			0.15, 0, 0.10, 0.10, 0, 0.10, 0, 0, 0.45, -0.20, 0.10, -0.10, 0, 0,
		},
	}
}

func fallbackBradleyTerryModel() *BradleyTerryModel {
	names := TasteFeatureNames()
	base := []float64{
		0.45, 0.25, -0.20, -0.25, -0.55, -0.30, -0.20, -0.15,
		0.15, -0.40, -0.22, -0.55, -0.15, 0.40, -0.35, 0.45,
		-0.45, -0.65, -0.35, -0.35, 0.45, -0.35, -0.45, -0.70,
	}
	means := []float64{
		1.85, 220, 4.5, 1.2, 0.05, 62, 0.04, 0.28,
		0.48, 0.12, 0.45, 1.0, 0.10, 0.30, 0.05, 0.08,
		0.10, 0.01, 0.08, 1.8, 76, 0.5, 1.2, 0.15,
	}
	stds := []float64{
		0.55, 140, 1.8, 0.5, 0.35, 22, 0.10, 0.22,
		0.18, 0.12, 0.35, 0.35, 0.06, 0.14, 0.12, 0.06,
		0.45, 0.05, 0.08, 1.1, 18, 1.2, 0.9, 0.45,
	}
	return &BradleyTerryModel{
		Version:      "bt-v1-fallback",
		FeatureNames: names,
		Means:        means,
		Stds:         stds,
		BaseWeights:  base,
		Bias:         1.15,
		DeltaWeights: defaultProfileDeltas(),
	}
}

func dot(a, b []float64) float64 {
	s := 0.0
	for i := 0; i < len(a) && i < len(b); i++ {
		s += a[i] * b[i]
	}
	return s
}

func round4(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return math.Round(v*10000) / 10000
}

func roundSlice3(in []float64) []float64 {
	out := make([]float64, len(in))
	for i, v := range in {
		out[i] = round3(v)
	}
	return out
}

func roundSlice4(in []float64) []float64 {
	out := make([]float64, len(in))
	for i, v := range in {
		out[i] = round4(v)
	}
	return out
}
