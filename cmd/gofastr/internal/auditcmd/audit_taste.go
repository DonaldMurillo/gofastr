package auditcmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
		cli.Fprintf(os.Stderr, "audit taste: unknown subcommand %q (want profile, label, or train)\n", args[0])
		cli.OsExit(2)
	}
}

func printAuditTasteHelp() {
	fmt.Println("Usage: gofastr audit taste <subcommand> [flags]")
	fmt.Println()
	fmt.Println("Manage GoFastr Taste Profiles and pure-Go Bradley-Terry pairwise preference models:")
	fmt.Println("  profile   Inspect the active Taste Profile or list built-in presets")
	fmt.Println("  label     Record a pairwise preference (better > worse) from PNG screenshots or audit JSON")
	fmt.Println("  train     Fit an L2-regularized Bradley-Terry preference model + 5-fold bootstrap ensemble in pure Go")
}

func runAuditTasteProfile(args []string) {
	var dir, profileSpec string
	var listPresets, jsonOut, help bool
	var badFlag, missingVal string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--dir" || arg == "--profile" {
			if i+1 >= len(args) || cli.IsFlagToken(args[i+1]) {
				missingVal = arg
				break
			}
			arg = arg + "=" + args[i+1]
			i++
		}
		if name, val, ok := strings.Cut(arg, "="); ok {
			switch name {
			case "--dir":
				if val == "" {
					missingVal = name
				}
				dir = val
			case "--profile":
				if val == "" {
					missingVal = name
				}
				profileSpec = val
			default:
				badFlag = arg
			}
			continue
		}
		switch arg {
		case "--help", "-h":
			help = true
		case "--list":
			listPresets = true
		case "--json":
			jsonOut = true
		default:
			if badFlag == "" {
				badFlag = arg
			}
		}
	}

	if help {
		fmt.Println("Usage: gofastr audit taste profile [--dir <path>] [--profile <preset|file>] [--list] [--json]")
		cli.OsExit(0)
	}
	if badFlag != "" {
		cli.Fprintf(os.Stderr, "audit taste profile: unknown flag %s\n", badFlag)
		cli.OsExit(2)
	}
	if missingVal != "" {
		cli.Fprintf(os.Stderr, "audit taste profile: %v\n", cli.NeedsValue(missingVal))
		cli.OsExit(2)
	}

	if listPresets {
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
		return
	}

	if dir == "" {
		dir = "."
	}
	rs, _, err := uiaudit.LoadRuleSetFromProject(dir)
	if err != nil {
		cli.Fprintf(os.Stderr, "audit taste profile: %v\n", err)
		cli.OsExit(1)
	}
	profile, source, err := uiaudit.ResolveTasteProfile(profileSpec, dir, rs)
	if err != nil {
		cli.Fprintf(os.Stderr, "audit taste profile: %v\n", err)
		cli.OsExit(1)
	}
	if jsonOut {
		encodeJSONStdout(map[string]any{"source": source, "profile": profile})
		return
	}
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
	if len(profile.PreferredRecipes) > 0 {
		fmt.Println("\nPreferred Recipes:")
		for _, r := range profile.PreferredRecipes {
			cli.Printf("  + %s\n", r)
		}
	}
	if len(profile.AvoidPatterns) > 0 {
		fmt.Println("\nAvoid Patterns:")
		for _, a := range profile.AvoidPatterns {
			cli.Printf("  - %s\n", a)
		}
	}
}

func runAuditTasteLabel(args []string) {
	var betterPath, worsePath, pairsPath, profileName, appID, scheme, note string
	var help bool
	var badFlag, missingVal string
	pairsPath = filepath.Join(".gofastr", "taste", "pairs.jsonl")
	scheme = "light"

	strFlags := map[string]*string{
		"--better":  &betterPath,
		"--worse":   &worsePath,
		"--pairs":   &pairsPath,
		"--profile": &profileName,
		"--app":     &appID,
		"--scheme":  &scheme,
		"--note":    &note,
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if _, ok := strFlags[arg]; ok {
			if i+1 >= len(args) || cli.IsFlagToken(args[i+1]) {
				missingVal = arg
				break
			}
			arg = arg + "=" + args[i+1]
			i++
		}
		if name, val, ok := strings.Cut(arg, "="); ok {
			if dst := strFlags[name]; dst != nil {
				if val == "" {
					missingVal = name
				}
				*dst = val
				continue
			}
			badFlag = arg
			continue
		}
		if arg == "--help" || arg == "-h" {
			help = true
		} else if badFlag == "" {
			badFlag = arg
		}
	}
	if help {
		fmt.Println("Usage: gofastr audit taste label --better <png|json> --worse <png|json> [--pairs .gofastr/taste/pairs.jsonl] [--profile <name>] [--app <id>] [--scheme light|dark] [--note <text>]")
		cli.OsExit(0)
	}
	if badFlag != "" {
		cli.Fprintf(os.Stderr, "audit taste label: unknown flag %s\n", badFlag)
		cli.OsExit(2)
	}
	if missingVal != "" {
		cli.Fprintf(os.Stderr, "audit taste label: %v\n", cli.NeedsValue(missingVal))
		cli.OsExit(2)
	}
	if betterPath == "" || worsePath == "" {
		fmt.Fprintln(os.Stderr, "audit taste label: both --better and --worse are required")
		cli.OsExit(2)
	}

	betterVec, err := extractTasteVectorFromInput(betterPath, scheme)
	if err != nil {
		cli.Fprintf(os.Stderr, "audit taste label (--better): %v\n", err)
		cli.OsExit(1)
	}
	worseVec, err := extractTasteVectorFromInput(worsePath, scheme)
	if err != nil {
		cli.Fprintf(os.Stderr, "audit taste label (--worse): %v\n", err)
		cli.OsExit(1)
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
		cli.Fprintf(os.Stderr, "audit taste label: %v\n", err)
		cli.OsExit(1)
	}
	cli.Printf("Recorded preference pair (%s > %s) into %s\n", pair.BetterLabel, pair.WorseLabel, pairsPath)
}

func runAuditTasteTrain(args []string) {
	pairsPath := filepath.Join(".gofastr", "taste", "pairs.jsonl")
	outPath := filepath.Join(".gofastr", "taste", "weights.json")
	lambda := 0.6
	folds := 5
	var jsonOut, help bool
	var badFlag, missingVal string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--pairs" || arg == "--out" || arg == "--lambda" || arg == "--folds" {
			if i+1 >= len(args) || cli.IsFlagToken(args[i+1]) {
				missingVal = arg
				break
			}
			arg = arg + "=" + args[i+1]
			i++
		}
		if name, val, ok := strings.Cut(arg, "="); ok {
			if val == "" {
				missingVal = name
				continue
			}
			switch name {
			case "--pairs":
				pairsPath = val
			case "--out":
				outPath = val
			case "--lambda":
				f, err := strconv.ParseFloat(val, 64)
				if err != nil || f <= 0 {
					cli.Fprintf(os.Stderr, "audit taste train: --lambda must be > 0\n")
					cli.OsExit(2)
				}
				lambda = f
			case "--folds":
				n, err := strconv.Atoi(val)
				if err != nil || n < 1 || n > 25 {
					cli.Fprintf(os.Stderr, "audit taste train: --folds must be 1..25\n")
					cli.OsExit(2)
				}
				folds = n
			default:
				badFlag = arg
			}
			continue
		}
		switch arg {
		case "--help", "-h":
			help = true
		case "--json":
			jsonOut = true
		default:
			if badFlag == "" {
				badFlag = arg
			}
		}
	}
	if help {
		fmt.Println("Usage: gofastr audit taste train --pairs <pairs.jsonl> [--out .gofastr/taste/weights.json] [--lambda 0.6] [--folds 5] [--json]")
		cli.OsExit(0)
	}
	if badFlag != "" {
		cli.Fprintf(os.Stderr, "audit taste train: unknown flag %s\n", badFlag)
		cli.OsExit(2)
	}
	if missingVal != "" {
		cli.Fprintf(os.Stderr, "audit taste train: %v\n", cli.NeedsValue(missingVal))
		cli.OsExit(2)
	}

	pairs, err := uiaudit.LoadTastePairs(pairsPath)
	if err != nil {
		cli.Fprintf(os.Stderr, "audit taste train: %v\n", err)
		cli.OsExit(1)
	}
	model, report, err := uiaudit.TrainBradleyTerry(pairs, uiaudit.TrainBTOpts{
		Lambda:      lambda,
		Folds:       folds,
		PriorModel:  uiaudit.DefaultBradleyTerryModel(),
		PriorWeight: 0.25,
	})
	if err != nil {
		cli.Fprintf(os.Stderr, "audit taste train: %v\n", err)
		cli.OsExit(1)
	}
	if err := uiaudit.SaveBradleyTerryModel(outPath, model); err != nil {
		cli.Fprintf(os.Stderr, "audit taste train: %v\n", err)
		cli.OsExit(1)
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
		}, nil
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var direct uiaudit.TasteVector
	if err := json.Unmarshal(raw, &direct); err == nil && (direct.HasDOMTelemetry || direct.HasPixelTelemetry || direct.HeadingBodyRatio > 0 || direct.WhitespaceRatioAboveFold > 0) {
		return &direct, nil
	}
	var snap uiaudit.PageSnapshot
	if err := json.Unmarshal(raw, &snap); err == nil && snap.Taste != nil {
		return snap.Taste, nil
	}
	return nil, fmt.Errorf("input %s is neither a PNG image nor a JSON file containing a TasteVector", path)
}

func encodeJSONStdout(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		cli.Fprintf(os.Stderr, "audit taste: encode json: %v\n", err)
		cli.OsExit(1)
	}
}
