package auditcmd

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

func runAuditTaste(args []string) {
	if len(args) == 0 {
		printAuditTasteHelp()
		cli.OsExit(2)
	}
	if args[0] == "--help" || args[0] == "-h" {
		printAuditTasteHelp()
		cli.OsExit(0)
	}
	switch args[0] {
	case "profile":
		runAuditTasteProfile(args[1:])
	case "label":
		runAuditTasteLabel(args[1:])
	case "train":
		runAuditTasteTrain(args[1:])
	default:
		auditFail(2, "audit taste: unknown subcommand %q (want profile, label, or train)", args[0])
	}
}

func printAuditTasteHelp() {
	fmt.Println("Usage: gofastr audit taste <subcommand> [flags]")
	fmt.Println()
	fmt.Println("Manage GoFastr Taste Profiles and pure-Go Bradley-Terry pairwise preference models:")
	fmt.Println("  profile   Inspect the active Taste Profile or list built-in presets")
	fmt.Println("  label     Record a pairwise preference (better > worse) from PNG screenshots or TasteVector/PageSnapshot JSON")
	fmt.Println("  train     Fit an L2-regularized Bradley-Terry preference model + 5-fold bootstrap ensemble in pure Go")
}

func runAuditTasteProfile(args []string) {
	var dir, profileSpec string
	var listPresets, jsonOut, help bool
	res := parseAuditFlags(args, flagParseSpec{
		strings: map[string]*string{"--dir": &dir, "--profile": &profileSpec},
		bools:   map[string]*bool{"--help": &help, "-h": &help, "--list": &listPresets, "--json": &jsonOut},
	})
	if help {
		fmt.Println("Usage: gofastr audit taste profile [--dir <path>] [--profile <preset|file>] [--list] [--json]")
		cli.OsExit(0)
	}
	checkAuditFlagResult("audit taste profile", res)

	if listPresets {
		printBuiltinTasteProfiles(jsonOut)
		return
	}
	if dir == "" {
		dir = "."
	}
	rs, _, err := uiaudit.LoadRuleSetFromProject(dir)
	if err != nil {
		auditFail(1, "audit taste profile: %v", err)
	}
	profile, source, err := uiaudit.ResolveTasteProfile(profileSpec, dir, rs)
	if err != nil {
		auditFail(1, "audit taste profile: %v", err)
	}
	if jsonOut {
		encodeJSONStdout(map[string]any{"source": source, "profile": profile})
		return
	}
	printTasteProfileDetails(profile, source)
}

func printBuiltinTasteProfiles(jsonOut bool) {
	names := uiaudit.BuiltinTasteProfileNames()
	if jsonOut {
		out := make([]*uiaudit.TasteProfile, 0, len(names))
		for _, n := range names {
			if p, ok := uiaudit.BuiltinTasteProfile(n); ok {
				out = append(out, p)
			}
		}
		encodeJSONStdout(out)
		return
	}
	fmt.Println("Built-in GoFastr Taste Profiles:")
	for _, n := range names {
		p, _ := uiaudit.BuiltinTasteProfile(n)
		cli.Printf("  %-16s (%s) — %s\n", p.Name, p.Density, p.Description)
	}
}

func printTasteProfileDetails(profile *uiaudit.TasteProfile, source string) {
	cli.Printf("Active Taste Profile: %s (source=%s, density=%s, blocking=%t)\n", profile.Name, source, profile.Density, profile.Blocking)
	if profile.Description != "" {
		cli.Printf("  %s\n", profile.Description)
	}
	m := profile.Metrics
	cli.Printf("\nTarget Metric Bands:\n")
	cli.Printf("  whitespace_ratio:           [%.2f, %.2f]\n", m.WhitespaceRatio.Min, m.WhitespaceRatio.Max)
	cli.Printf("  heading_body_ratio:         [%.2f, %.2f]\n", m.HeadingBodyRatio.Min, m.HeadingBodyRatio.Max)
	cli.Printf("  max_chrome_chroma_share:    <= %.2f\n", m.MaxChromeChromaShare)
	cli.Printf("  max_accent_hues:            <= %d\n", m.MaxAccentHues)
	cli.Printf("  max_primary_ctas_above_fold:<= %d\n", m.MaxPrimaryCTAsAboveFold)
	cli.Printf("  max_pills_per_card:         <= %d\n", m.MaxPillsPerCard)
	cli.Printf("  max_prose_chars_per_line:   <= %.0fch\n", m.MaxProseCharsPerLine)
	cli.Printf("  min_body_apca_lc:           >= %.0f (muted >= %.0f)\n", m.MinBodyAPCALc, m.MinMutedAPCALc)
	printTasteStringList("\nPreferred Recipes:", "+", profile.PreferredRecipes)
	printTasteStringList("\nAvoid Patterns:", "-", profile.AvoidPatterns)
}

func printTasteStringList(header, prefix string, items []string) {
	if len(items) == 0 {
		return
	}
	cli.Println(header)
	for _, item := range items {
		cli.Printf("  %s %s\n", prefix, item)
	}
}

func runAuditTasteLabel(args []string) {
	var betterPath, worsePath, profileName, appID, note string
	var help bool
	pairsPath := filepath.Join(".gofastr", "taste", "pairs.jsonl")
	scheme := "light"

	res := parseAuditFlags(args, flagParseSpec{
		strings: map[string]*string{
			"--better":  &betterPath,
			"--worse":   &worsePath,
			"--pairs":   &pairsPath,
			"--profile": &profileName,
			"--app":     &appID,
			"--scheme":  &scheme,
			"--note":    &note,
		},
		bools: map[string]*bool{"--help": &help, "-h": &help},
	})
	if help {
		fmt.Println("Usage: gofastr audit taste label --better <png|taste-json> --worse <png|taste-json> [--pairs .gofastr/taste/pairs.jsonl] [--profile <name>] [--app <id>] [--scheme light|dark] [--note <text>]")
		cli.OsExit(0)
	}
	checkAuditFlagResult("audit taste label", res)
	if betterPath == "" || worsePath == "" {
		auditFail(2, "audit taste label: both --better and --worse are required")
	}
	schemes, err := parseSchemeList([]string{scheme})
	if err != nil {
		auditFail(2, "audit taste label (--scheme): %v", err)
	}
	scheme = schemes[0]

	betterVec, err := extractTasteVectorFromInput(betterPath, scheme)
	if err != nil {
		auditFail(1, "audit taste label (--better): %v", err)
	}
	worseVec, err := extractTasteVectorFromInput(worsePath, scheme)
	if err != nil {
		auditFail(1, "audit taste label (--worse): %v", err)
	}
	pair := uiaudit.TastePair{
		AppID:       appID,
		Profile:     profileName,
		Scheme:      scheme,
		BetterLabel: filepath.Base(betterPath),
		WorseLabel:  filepath.Base(worsePath),
		Note:        note,
		Better:      betterVec,
		Worse:       worseVec,
	}
	if err := uiaudit.AppendTastePair(pairsPath, pair); err != nil {
		auditFail(1, "audit taste label: %v", err)
	}
	cli.Printf("Recorded preference pair (%s > %s) into %s\n", pair.BetterLabel, pair.WorseLabel, pairsPath)
}

func runAuditTasteTrain(args []string) {
	pairsPath := filepath.Join(".gofastr", "taste", "pairs.jsonl")
	outPath := filepath.Join(".gofastr", "taste", "weights.json")
	var lambdaStr, foldsStr string
	var jsonOut, help bool

	res := parseAuditFlags(args, flagParseSpec{
		strings: map[string]*string{
			"--pairs":  &pairsPath,
			"--out":    &outPath,
			"--lambda": &lambdaStr,
			"--folds":  &foldsStr,
		},
		bools: map[string]*bool{"--help": &help, "-h": &help, "--json": &jsonOut},
	})
	if help {
		fmt.Println("Usage: gofastr audit taste train --pairs <pairs.jsonl> [--out .gofastr/taste/weights.json] [--lambda 0.6] [--folds 5] [--json]")
		cli.OsExit(0)
	}
	checkAuditFlagResult("audit taste train", res)
	lambda, folds := parseTrainHyperparams(lambdaStr, foldsStr)

	pairs, err := uiaudit.LoadTastePairs(pairsPath)
	if err != nil {
		auditFail(1, "audit taste train: %v", err)
	}
	model, report, err := uiaudit.TrainBradleyTerry(pairs, uiaudit.TrainBTOpts{
		Lambda:      lambda,
		Folds:       folds,
		PriorModel:  uiaudit.DefaultBradleyTerryModel(),
		PriorWeight: 0.25,
	})
	if err != nil {
		auditFail(1, "audit taste train: %v", err)
	}
	if err := uiaudit.SaveBradleyTerryModel(outPath, model); err != nil {
		auditFail(1, "audit taste train: %v", err)
	}
	if jsonOut {
		encodeJSONStdout(map[string]any{"weights_path": outPath, "report": report})
		return
	}
	cli.Printf("Trained Bradley-Terry taste model -> %s\n", outPath)
	cli.Printf("  Pairs: %d (%d app(s)) | Train acc: %.1f%% | Held-out (%s): %.1f%% | Folds: %d\n",
		report.Pairs, report.DistinctApps, report.TrainAccuracy*100, report.ValSplitMethod, report.ValAccuracy*100, report.EnsembleFolds)
	cli.Printf("  Enable in gofastr.settings.yml under ui_audit: calibration_weights: %s\n", outPath)
}

func parseTrainHyperparams(lambdaStr, foldsStr string) (float64, int) {
	lambda := 0.6
	if lambdaStr != "" {
		f, err := strconv.ParseFloat(lambdaStr, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
			auditFail(2, "audit taste train: --lambda must be a finite number > 0")
		}
		lambda = f
	}
	folds := 5
	if foldsStr != "" {
		n, err := strconv.Atoi(foldsStr)
		if err != nil || n < 1 || n > 25 {
			auditFail(2, "audit taste train: --folds must be 1..25")
		}
		folds = n
	}
	return lambda, folds
}

func extractTasteVectorFromInput(path, scheme string) (*uiaudit.TasteVector, error) {
	lower := strings.ToLower(path)
	if strings.HasSuffix(lower, ".png") {
		px, err := uiaudit.AnalyzePNGFilePixels(path, scheme)
		if err != nil {
			return nil, err
		}
		return &uiaudit.TasteVector{
			WhitespaceRatioAboveFold: px.WhitespaceRatioAboveFold,
			WhitespaceRatioFull:      px.WhitespaceRatioFull,
			SobelMeanEdgeDensity:     px.SobelMeanEdgeDensity,
			SobelEdgeGini:            px.SobelEdgeGini,
			RightEmptyRailRatio:      px.RightEmptyRailRatio,
			DarkBrightIslandRatio:    px.DarkBrightIslandRatio,
			ChromeChromaShare:        px.ChromeChromaShare,
			PrimaryHueAlignmentShare: px.PrimaryHueAlignmentShare,
			ChromeHueClusters:        px.ChromeHueClusters,
			OverSaturatedFillRatio:   px.OverSaturatedFillRatio,
			DarkElevationMonotonic:   true,
			HasPixelTelemetry:        true,
			FoldPixelsMasked:         !px.HasFoldPixels,
		}, nil
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if vec, ok := decodeTasteVectorJSON(raw); ok {
		return vec, nil
	}
	return nil, fmt.Errorf("input %s is neither a PNG image nor a TasteVector/PageSnapshot JSON (audit ui --json graph output does not carry raw taste vectors)", path)
}

func decodeTasteVectorJSON(raw []byte) (*uiaudit.TasteVector, bool) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, false
	}
	if _, hasTaste := obj["taste"]; hasTaste {
		var snap uiaudit.PageSnapshot
		if err := json.Unmarshal(raw, &snap); err == nil && snap.Taste != nil {
			return snap.Taste, true
		}
	}
	if hasTasteVectorKey(obj) {
		var direct uiaudit.TasteVector
		if err := json.Unmarshal(raw, &direct); err == nil {
			return &direct, true
		}
	}
	return nil, false
}

var tasteVectorKeys = func() map[string]bool {
	out := map[string]bool{}
	collectJSONTags(reflect.TypeFor[uiaudit.TasteVector](), out)
	return out
}()

func collectJSONTags(rt reflect.Type, out map[string]bool) {
	if rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	if rt.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := strings.Split(f.Tag.Get("json"), ",")[0]
		if f.Anonymous && tag == "" {
			collectJSONTags(f.Type, out)
			continue
		}
		if tag != "" && tag != "-" {
			out[tag] = true
		}
	}
}

func hasTasteVectorKey(obj map[string]json.RawMessage) bool {
	for k := range obj {
		if tasteVectorKeys[k] {
			return true
		}
	}
	return false
}

func checkAuditFlagResult(prefix string, res flagParseResult) {
	if res.badFlag != "" {
		auditFail(2, "%s: unknown flag %s", prefix, res.badFlag)
	}
	if res.missingValue != "" {
		auditFail(2, "%s: %v", prefix, cli.NeedsValue(res.missingValue))
	}
}

func auditFail(code int, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if cli.InJSONSession() {
		_ = cli.EmitJSON(map[string]any{"error": msg, "exit_code": code})
	} else {
		cli.Fprintf(os.Stderr, "%s\n", msg)
	}
	cli.OsExit(code)
}

func encodeJSONStdout(v any) {
	if err := cli.EmitJSON(v); err != nil {
		cli.Fprintf(os.Stderr, "audit: encode json: %v\n", err)
		cli.OsExit(1)
	}
}
