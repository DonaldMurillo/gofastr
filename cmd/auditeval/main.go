// Command auditeval validates the gold UI audit benchmark against Go's real
// verifier gate, exports byte-identical prompts for Colab training/eval, and
// scores local calibrated S1, GGUF models, or Colab prediction files.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/auditgguf"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

type goldCase struct {
	ID       string                `json:"id"`
	Category string                `json:"category"`
	Snapshot *uiaudit.PageSnapshot `json:"snapshot"`
	Expected string                `json:"expected"`
}

type exportedPrompt struct {
	ID       string `json:"id"`
	Category string `json:"category"`
	System   string `json:"system"`
	Prompt   string `json:"prompt"`
	Expected string `json:"expected"`
}

type predictionRow struct {
	ID         string  `json:"id"`
	Prediction string  `json:"prediction"`
	Confidence float64 `json:"confidence"`
}

func main() {
	goldPath := flag.String("gold", "ml/audit/benchmark.jsonl", "gold benchmark JSONL file")
	validateGold := flag.Bool("validate-gold", false, "validate 100% of gold benchmark cases through Go's verifier gate")
	exportPrompts := flag.String("export-prompts", "", "export byte-identical audit-prompt-v1 prompts for Colab eval")
	evalLocalS1 := flag.Bool("eval-local-s1", false, "evaluate built-in Tier 0 + Calibrated S1 pipeline against gold benchmark")
	ggufPath := flag.String("gguf", "", "evaluate a pure-Go GGUF model against gold benchmark")
	rawGGUF := flag.Bool("raw-gguf", false, "also score standalone pure-Go GGUF output directly without Tier 0 / Calibrated S1 fallback")
	limit := flag.Int("limit", 0, "optional max gold cases to run during -raw-gguf evaluation")
	predsPath := flag.String("predictions", "", "score a predictions.jsonl file produced by Colab")
	minConf := flag.Float64("min-confidence", 0.85, "minimum confidence threshold for neural acceptance")
	flag.Parse()

	cases, err := loadGold(*goldPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load gold %s: %v\n", *goldPath, err)
		os.Exit(1)
	}

	if *validateGold {
		failures := 0
		for _, gc := range cases {
			_, mask := uiaudit.MaskLayoutSnapshot(gc.Snapshot)
			parsed, err := uiaudit.ParseAuditOutput(gc.Expected)
			if err != nil {
				fmt.Fprintf(os.Stderr, "FAIL %s: parse: %v\n", gc.ID, err)
				failures++
				continue
			}
			if _, err := uiaudit.VerifyParsedOutput(parsed, gc.Snapshot, mask, uiaudit.StageNeuralGGUF, 0.99); err != nil {
				fmt.Fprintf(os.Stderr, "FAIL %s: verify: %v\n", gc.ID, err)
				failures++
			}
		}
		fmt.Printf("Validated %d gold cases: %d passed, %d failed\n", len(cases), len(cases)-failures, failures)
		if failures > 0 {
			os.Exit(1)
		}
	}

	if *exportPrompts != "" {
		if err := writeExportedPrompts(*exportPrompts, cases); err != nil {
			fmt.Fprintf(os.Stderr, "export prompts: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Exported %d byte-identical Go prompts to %s\n", len(cases), *exportPrompts)
	}

	if *evalLocalS1 {
		scorePipeline(cases, nil, *minConf)
	}

	if *ggufPath != "" {
		aud, err := auditgguf.OpenAuditor(*ggufPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "open gguf %s: %v\n", *ggufPath, err)
			os.Exit(1)
		}
		if *rawGGUF {
			subset := cases
			if *limit > 0 && *limit < len(subset) {
				subset = subset[:*limit]
			}
			scoreRawGGUF(subset, aud)
		} else {
			scorePipeline(cases, aud, *minConf)
		}
	}

	if *predsPath != "" {
		scorePredictions(cases, *predsPath, *minConf)
	}
}

func scoreRawGGUF(cases []goldCase, aud *auditgguf.Auditor) {
	valid := 0
	matched := 0
	tagMatched := 0
	var totalMs int64
	for _, gc := range cases {
		prompt, mask := uiaudit.MaskLayoutSnapshot(gc.Snapshot)
		res, err := aud.AuditLayout(context.Background(), prompt, gc.Snapshot)
		if err != nil {
			fmt.Printf("  ERR %s: %v\n", gc.ID, err)
			continue
		}
		totalMs += res.LatencyMs
		expParsed, _ := uiaudit.ParseAuditOutput(gc.Expected)
		parsed, perr := uiaudit.ParseAuditOutput(res.RawText)
		if perr != nil {
			fmt.Printf("  PARSE_ERR %s (%dms): %q (%v)\n", gc.ID, res.LatencyMs, res.RawText, perr)
			continue
		}
		if parsed.Tag == expParsed.Tag {
			tagMatched++
		}
		if _, verr := uiaudit.VerifyParsedOutput(parsed, gc.Snapshot, mask, uiaudit.StageNeuralGGUF, res.Confidence); verr != nil {
			fmt.Printf("  VERIFY_ERR %s (%dms): %q (%v)\n", gc.ID, res.LatencyMs, res.RawText, verr)
			continue
		}
		valid++
		if parsed.Tag == expParsed.Tag {
			if parsed.Tag == uiaudit.TagIssue && len(parsed.Issues) > 0 && len(expParsed.Issues) > 0 {
				if parsed.Issues[0].RuleID == expParsed.Issues[0].RuleID {
					matched++
				} else {
					fmt.Printf("  RULE_MISMATCH %s (%dms): want=%s got=%s\n", gc.ID, res.LatencyMs, expParsed.Issues[0].RuleID, parsed.Issues[0].RuleID)
				}
			} else {
				matched++
			}
		} else {
			fmt.Printf("  TAG_MISMATCH %s (%dms): want=%s got=%s (%q)\n", gc.ID, res.LatencyMs, expParsed.Tag, parsed.Tag, res.RawText)
		}
	}
	avgMs := int64(0)
	if len(cases) > 0 {
		avgMs = totalMs / int64(len(cases))
	}
	fmt.Printf("[RawPureGoGGUF] total=%d tag_match=%d/%d (%.1f%%) verifier_valid=%d (%.1f%%) matched=%d (%.1f%%) avg_ms=%d\n",
		len(cases), tagMatched, len(cases), 100*float64(tagMatched)/float64(len(cases)),
		valid, 100*float64(valid)/float64(len(cases)),
		matched, 100*float64(matched)/float64(len(cases)), avgMs)
}

func scorePipeline(cases []goldCase, neural uiaudit.NeuralAuditor, minConf float64) {
	correctTag := 0
	correctRule := 0
	falsePos := 0
	falseNeg := 0

	for _, gc := range cases {
		expParsed, _ := uiaudit.ParseAuditOutput(gc.Expected)
		node := uiaudit.EvaluateSnapshot(context.Background(), gc.Snapshot, nil, uiaudit.RunConfig{
			LocalNeural:   neural,
			MinConfidence: minConf,
		})
		gotTag := statusToTag(node.Status)
		if gotTag == expParsed.Tag {
			correctTag++
		}
		if expParsed.Tag == uiaudit.TagPass && gotTag == uiaudit.TagIssue {
			falsePos++
			fmt.Printf("  FP %s (%s): got findings=%v\n", gc.ID, gc.Category, findingRules(node.Findings))
		}
		if expParsed.Tag == uiaudit.TagIssue && gotTag != uiaudit.TagIssue {
			falseNeg++
			fmt.Printf("  FN %s (%s): want %s got status=%s\n", gc.ID, gc.Category, expParsed.Issues[0].RuleID, node.Status)
		}
		if expParsed.Tag == uiaudit.TagIssue && len(expParsed.Issues) > 0 {
			wantRule := expParsed.Issues[0].RuleID
			for _, f := range node.Findings {
				if f.RuleID == wantRule || (wantRule == uiaudit.RuleBrokenHierarchy && f.RuleID == uiaudit.RuleFilterChromeBloat) {
					correctRule++
					break
				}
			}
		} else if gotTag == expParsed.Tag {
			correctRule++
		}
	}

	mode := "Tier0+CalibratedS1"
	if neural != nil {
		mode = "Tier0+GGUF+CalibratedS1"
	}
	fmt.Printf("[%s] total=%d tag_acc=%.1f%% (%d/%d) rule_acc=%.1f%% (%d/%d) FP=%d FN=%d\n",
		mode, len(cases),
		100*float64(correctTag)/float64(len(cases)), correctTag, len(cases),
		100*float64(correctRule)/float64(len(cases)), correctRule, len(cases),
		falsePos, falseNeg)
}

func scorePredictions(cases []goldCase, predsPath string, minConf float64) {
	byID := make(map[string]goldCase, len(cases))
	for _, c := range cases {
		byID[c.ID] = c
	}
	f, err := os.Open(predsPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open predictions: %v\n", err)
		os.Exit(1)
	}
	defer f.Close()

	total, valid, matched, rejected := 0, 0, 0, 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var pr predictionRow
		if err := json.Unmarshal([]byte(line), &pr); err != nil {
			continue
		}
		gc, ok := byID[pr.ID]
		if !ok {
			continue
		}
		total++
		_, mask := uiaudit.MaskLayoutSnapshot(gc.Snapshot)
		parsed, err := uiaudit.ParseAuditOutput(pr.Prediction)
		if err != nil {
			rejected++
			continue
		}
		if _, err := uiaudit.VerifyParsedOutput(parsed, gc.Snapshot, mask, uiaudit.StageNeuralGGUF, pr.Confidence); err != nil {
			rejected++
			continue
		}
		valid++
		expParsed, _ := uiaudit.ParseAuditOutput(gc.Expected)
		if parsed.Tag == expParsed.Tag && (pr.Confidence == 0 || pr.Confidence >= minConf || parsed.Tag == uiaudit.TagEscalate) {
			matched++
		}
	}
	fmt.Printf("[Predictions] total=%d verifier_valid=%d (%.1f%%) matched=%d (%.1f%%) rejected=%d\n",
		total, valid, pct(valid, total), matched, pct(matched, total), rejected)
}

func statusToTag(s uiaudit.AuditStatus) uiaudit.OutputTag {
	switch s {
	case uiaudit.AuditFail:
		return uiaudit.TagIssue
	case uiaudit.AuditEscalate, uiaudit.AuditAmbiguous:
		return uiaudit.TagEscalate
	default:
		return uiaudit.TagPass
	}
}

func findingRules(fs []uiaudit.AuditFinding) []string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, f.RuleID)
	}
	return out
}

func pct(n, d int) float64 {
	if d == 0 {
		return 0
	}
	return 100 * float64(n) / float64(d)
}

func loadGold(path string) ([]goldCase, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []goldCase
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var gc goldCase
		if err := json.Unmarshal([]byte(line), &gc); err != nil {
			return nil, err
		}
		out = append(out, gc)
	}
	return out, sc.Err()
}

func writeExportedPrompts(path string, cases []goldCase) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, gc := range cases {
		if err := enc.Encode(exportedPrompt{
			ID:       gc.ID,
			Category: gc.Category,
			System:   uiaudit.SystemPrompt,
			Prompt:   uiaudit.FormatAuditPrompt(gc.Snapshot),
			Expected: gc.Expected,
		}); err != nil {
			return err
		}
	}
	return w.Flush()
}
