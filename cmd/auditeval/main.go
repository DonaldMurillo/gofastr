// Command auditeval validates the gold UI audit benchmark against Go's real
// verifier gate, exports byte-identical prompts for Colab training/eval, and
// scores local calibrated S1, GGUF models, or Colab prediction files.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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
	allowSubset := flag.Bool("allow-subset", false, "score only predicted benchmark cases instead of counting missing cases as unmatched")
	minConf := flag.Float64("min-confidence", 0.85, "minimum confidence threshold for neural acceptance")
	codePrompts := flag.String("code-prompts", "", "held-out code-audit eval_prompts.jsonl from cmd/codeauditdatagen")
	codeGGUF := flag.String("code-gguf", "", "evaluate a pure-Go code-audit GGUF model against -code-prompts")
	codePreds := flag.String("code-predictions", "", "score a code-audit predictions.jsonl file from Colab against -code-prompts")
	flag.Parse()

	if *codePrompts != "" {
		runCodeEvalMode(*codePrompts, *codeGGUF, *codePreds, *limit)
		return
	}

	cases, err := loadGold(*goldPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load gold %s: %v\n", *goldPath, err)
		os.Exit(1)
	}
	if *validateGold {
		runValidateGold(cases)
	}
	if *exportPrompts != "" {
		runExportPrompts(*exportPrompts, cases)
	}
	if *evalLocalS1 {
		scorePipeline(cases, nil, *minConf)
	}
	if *ggufPath != "" {
		runGGUFEval(*ggufPath, *rawGGUF, *limit, cases, *minConf)
	}
	if *predsPath != "" {
		scorePredictions(cases, *predsPath, *minConf, *allowSubset)
	}
}

func runValidateGold(cases []goldCase) {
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

func runExportPrompts(outPath string, cases []goldCase) {
	if err := writeExportedPrompts(outPath, cases); err != nil {
		fmt.Fprintf(os.Stderr, "export prompts: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Exported %d byte-identical Go prompts to %s\n", len(cases), outPath)
}

func runGGUFEval(ggufPath string, rawGGUF bool, limit int, cases []goldCase, minConf float64) {
	aud, err := auditgguf.OpenAuditor(ggufPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open gguf %s: %v\n", ggufPath, err)
		os.Exit(1)
	}
	if !rawGGUF {
		scorePipeline(cases, aud, minConf)
		return
	}
	subset := cases
	if limit > 0 && limit < len(subset) {
		subset = subset[:limit]
	}
	scoreRawGGUF(subset, aud)
}

type rawGGUFOutcome struct {
	latencyMs  int64
	tagMatched bool
	valid      bool
	matched    bool
}

func scoreRawGGUF(cases []goldCase, aud *auditgguf.Auditor) {
	valid, matched, tagMatched := 0, 0, 0
	var totalMs int64
	for _, gc := range cases {
		r := evalRawGGUFCase(gc, aud)
		totalMs += r.latencyMs
		if r.tagMatched {
			tagMatched++
		}
		if r.valid {
			valid++
		}
		if r.matched {
			matched++
		}
	}
	avgMs := int64(0)
	if len(cases) > 0 {
		avgMs = totalMs / int64(len(cases))
	}
	fmt.Printf("[RawPureGoGGUF] total=%d tag_match=%d/%d (%.1f%%) verifier_valid=%d (%.1f%%) matched=%d (%.1f%%) avg_ms=%d\n",
		len(cases), tagMatched, len(cases), pct(tagMatched, len(cases)),
		valid, pct(valid, len(cases)),
		matched, pct(matched, len(cases)), avgMs)
}

func evalRawGGUFCase(gc goldCase, aud *auditgguf.Auditor) rawGGUFOutcome {
	prompt, mask := uiaudit.MaskLayoutSnapshot(gc.Snapshot)
	res, err := aud.AuditLayout(context.Background(), prompt, gc.Snapshot)
	if err != nil {
		fmt.Printf("  ERR %s: %v\n", gc.ID, err)
		return rawGGUFOutcome{}
	}
	out := rawGGUFOutcome{latencyMs: res.LatencyMs}
	expParsed, _ := uiaudit.ParseAuditOutput(gc.Expected)
	parsed, perr := uiaudit.ParseAuditOutput(res.RawText)
	if perr != nil {
		fmt.Printf("  PARSE_ERR %s (%dms): %q (%v)\n", gc.ID, res.LatencyMs, res.RawText, perr)
		return out
	}
	out.tagMatched = parsed.Tag == expParsed.Tag
	if _, verr := uiaudit.VerifyParsedOutput(parsed, gc.Snapshot, mask, uiaudit.StageNeuralGGUF, res.Confidence); verr != nil {
		fmt.Printf("  VERIFY_ERR %s (%dms): %q (%v)\n", gc.ID, res.LatencyMs, res.RawText, verr)
		return out
	}
	out.valid = true
	out.matched = rawGGUFResultMatches(gc.ID, res, parsed, expParsed)
	return out
}

func rawGGUFResultMatches(id string, res uiaudit.NeuralAuditResult, parsed, expParsed uiaudit.ParsedAuditOutput) bool {
	if parsed.Tag != expParsed.Tag {
		fmt.Printf("  TAG_MISMATCH %s (%dms): want=%s got=%s (%q)\n", id, res.LatencyMs, expParsed.Tag, parsed.Tag, res.RawText)
		return false
	}
	if parsed.Tag == uiaudit.TagIssue && len(parsed.Issues) > 0 && len(expParsed.Issues) > 0 {
		if parsed.Issues[0].RuleID != expParsed.Issues[0].RuleID {
			fmt.Printf("  RULE_MISMATCH %s (%dms): want=%s got=%s\n", id, res.LatencyMs, expParsed.Issues[0].RuleID, parsed.Issues[0].RuleID)
			return false
		}
	}
	return true
}

func scorePipeline(cases []goldCase, neural uiaudit.NeuralAuditor, minConf float64) {
	correctTag, correctRule, falsePos, falseNeg := 0, 0, 0, 0
	for _, gc := range cases {
		tagOK, ruleOK, fp, fn := evalPipelineCase(gc, neural, minConf)
		if tagOK {
			correctTag++
		}
		if ruleOK {
			correctRule++
		}
		if fp {
			falsePos++
		}
		if fn {
			falseNeg++
		}
	}

	mode := "Tier0+CalibratedS1"
	if neural != nil {
		mode = "Tier0+GGUF+CalibratedS1"
	}
	fmt.Printf("[%s] total=%d tag_acc=%.1f%% (%d/%d) rule_acc=%.1f%% (%d/%d) FP=%d FN=%d\n",
		mode, len(cases),
		pct(correctTag, len(cases)), correctTag, len(cases),
		pct(correctRule, len(cases)), correctRule, len(cases),
		falsePos, falseNeg)
}

func evalPipelineCase(gc goldCase, neural uiaudit.NeuralAuditor, minConf float64) (tagOK, ruleOK, fp, fn bool) {
	expParsed, _ := uiaudit.ParseAuditOutput(gc.Expected)
	node := uiaudit.EvaluateSnapshot(context.Background(), gc.Snapshot, nil, uiaudit.RunConfig{
		LocalNeural:   neural,
		MinConfidence: minConf,
	})
	gotTag := statusToTag(node.Status)
	tagOK = gotTag == expParsed.Tag
	if expParsed.Tag == uiaudit.TagPass && gotTag == uiaudit.TagIssue {
		fp = true
		fmt.Printf("  FP %s (%s): got findings=%v\n", gc.ID, gc.Category, findingRules(node.Findings))
	}
	if expParsed.Tag == uiaudit.TagIssue && gotTag != uiaudit.TagIssue {
		fn = true
		fmt.Printf("  FN %s (%s): want %s got status=%s\n", gc.ID, gc.Category, expParsed.Issues[0].RuleID, node.Status)
	}
	if expParsed.Tag == uiaudit.TagIssue && len(expParsed.Issues) > 0 {
		ruleOK = matchesExpectedRule(expParsed.Issues[0].RuleID, node.Findings)
	} else {
		ruleOK = tagOK
	}
	return tagOK, ruleOK, fp, fn
}

func matchesExpectedRule(wantRule string, findings []uiaudit.AuditFinding) bool {
	for _, f := range findings {
		if f.RuleID == wantRule || (wantRule == uiaudit.RuleBrokenHierarchy && f.RuleID == uiaudit.RuleFilterChromeBloat) {
			return true
		}
	}
	return false
}

type predictionSummary struct {
	total      int
	benchmark  int
	scored     int
	missing    int
	valid      int
	matched    int
	rejected   int
	subsetMode bool
}

func scorePredictions(cases []goldCase, predsPath string, minConf float64, allowSubset bool) {
	f, err := os.Open(predsPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open predictions: %v\n", err)
		os.Exit(1)
	}
	defer f.Close()

	sum, err := evaluatePredictions(cases, f, minConf, allowSubset)
	if err != nil {
		fmt.Fprintf(os.Stderr, "score predictions: %v\n", err)
		os.Exit(1)
	}
	if sum.subsetMode {
		fmt.Printf("[Predictions(subset)] total=%d/%d missing=%d verifier_valid=%d (%.1f%%) matched=%d (%.1f%%) rejected=%d\n",
			sum.scored, sum.benchmark, sum.missing, sum.valid, pct(sum.valid, sum.total), sum.matched, pct(sum.matched, sum.total), sum.rejected)
		return
	}
	fmt.Printf("[Predictions] total=%d scored=%d missing=%d verifier_valid=%d (%.1f%%) matched=%d (%.1f%%) rejected=%d\n",
		sum.total, sum.scored, sum.missing, sum.valid, pct(sum.valid, sum.total), sum.matched, pct(sum.matched, sum.total), sum.rejected)
}

func evaluatePredictions(cases []goldCase, r io.Reader, minConf float64, allowSubset bool) (predictionSummary, error) {
	byID := make(map[string]goldCase, len(cases))
	for _, c := range cases {
		byID[c.ID] = c
	}
	seen := make(map[string]bool, len(byID))
	sum := predictionSummary{benchmark: len(byID), subsetMode: allowSubset}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), 4<<20)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var pr predictionRow
		if err := json.Unmarshal([]byte(line), &pr); err != nil {
			return predictionSummary{}, fmt.Errorf("line %d: invalid JSON: %w", lineNo, err)
		}
		gc, ok := byID[pr.ID]
		if !ok {
			continue
		}
		if seen[pr.ID] {
			return predictionSummary{}, fmt.Errorf("line %d: duplicate prediction for benchmark case %q", lineNo, pr.ID)
		}
		seen[pr.ID] = true
		sum.scored++
		applyPredictionOutcome(&sum, pr, gc, minConf)
	}
	if err := sc.Err(); err != nil {
		return predictionSummary{}, fmt.Errorf("scan predictions: %w", err)
	}
	sum.missing = len(byID) - len(seen)
	if allowSubset {
		sum.total = sum.scored
	} else {
		sum.total = len(byID)
	}
	return sum, nil
}

func applyPredictionOutcome(sum *predictionSummary, pr predictionRow, gc goldCase, minConf float64) {
	_, mask := uiaudit.MaskLayoutSnapshot(gc.Snapshot)
	parsed, err := uiaudit.ParseAuditOutput(pr.Prediction)
	if err != nil {
		sum.rejected++
		return
	}
	if _, err := uiaudit.VerifyParsedOutput(parsed, gc.Snapshot, mask, uiaudit.StageNeuralGGUF, pr.Confidence); err != nil {
		sum.rejected++
		return
	}
	sum.valid++
	expParsed, _ := uiaudit.ParseAuditOutput(gc.Expected)
	if predictionMatchesExpected(parsed, expParsed, pr.Confidence, minConf) {
		sum.matched++
	}
}

func predictionMatchesExpected(parsed, expParsed uiaudit.ParsedAuditOutput, conf, minConf float64) bool {
	if parsed.Tag != expParsed.Tag {
		return false
	}
	if conf != 0 && conf < minConf && parsed.Tag != uiaudit.TagEscalate {
		return false
	}
	if parsed.Tag == uiaudit.TagIssue {
		if len(parsed.Issues) == 0 || len(expParsed.Issues) == 0 {
			return false
		}
		return parsed.Issues[0].RuleID == expParsed.Issues[0].RuleID
	}
	return true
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

func scanJSONLines(path string, initCap, maxCap int, fn func([]byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, initCap), maxCap)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if err := fn([]byte(line)); err != nil {
			return err
		}
	}
	return sc.Err()
}

func loadGold(path string) ([]goldCase, error) {
	var out []goldCase
	err := scanJSONLines(path, 1<<20, 4<<20, func(line []byte) error {
		var gc goldCase
		if err := json.Unmarshal(line, &gc); err != nil {
			return err
		}
		out = append(out, gc)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("the file holds no benchmark cases")
	}
	return out, nil
}

func writeExportedPrompts(path string, cases []goldCase) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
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
