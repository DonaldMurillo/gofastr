package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/auditgguf"
	"github.com/DonaldMurillo/gofastr/internal/codeaudit"
)

type codeEvalPrompt struct {
	ID       string   `json:"id"`
	Category string   `json:"category"`
	System   string   `json:"system"`
	Prompt   string   `json:"prompt"`
	Expected []string `json:"expected"`
}

type codePredictionRow struct {
	ID         string `json:"id"`
	Prediction string `json:"prediction"`
}

type codeEvalSummary struct {
	total      int
	scored     int
	missing    int
	valid      int
	tagMatched int
	matched    int
	avgMs      int64
}

func limitCodePrompts(prompts []codeEvalPrompt, limit int) []codeEvalPrompt {
	if limit > 0 && limit < len(prompts) {
		return prompts[:limit]
	}
	return prompts
}

func runCodeEvalMode(promptsPath, ggufPath, predsPath string, limit int) {
	prompts, err := loadCodeEvalPrompts(promptsPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load code prompts %s: %v\n", promptsPath, err)
		os.Exit(1)
	}
	if ggufPath != "" {
		aud, err := auditgguf.OpenCodeAuditor(ggufPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "open code gguf %s: %v\n", ggufPath, err)
			os.Exit(1)
		}
		sum := scoreCodeGGUF(limitCodePrompts(prompts, limit), aud)
		printCodeEvalSummary("CodePureGoGGUF", sum)
	}
	if predsPath != "" {
		f, err := os.Open(predsPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "open code predictions %s: %v\n", predsPath, err)
			os.Exit(1)
		}
		defer f.Close()
		sum, err := evaluateCodePredictions(prompts, f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "evaluate code predictions: %v\n", err)
			os.Exit(1)
		}
		printCodeEvalSummary("CodePredictions", sum)
	}
}

func loadCodeEvalPrompts(path string) ([]codeEvalPrompt, error) {
	var out []codeEvalPrompt
	err := scanJSONLines(path, 64<<10, 2<<20, func(line []byte) error {
		var row codeEvalPrompt
		if err := json.Unmarshal(line, &row); err != nil {
			return err
		}
		out = append(out, row)
		return nil
	})
	return out, err
}

func scoreCodeGGUF(prompts []codeEvalPrompt, aud *auditgguf.CodeAuditor) codeEvalSummary {
	sum := codeEvalSummary{total: len(prompts)}
	var totalMs int64
	for _, p := range prompts {
		res, err := aud.AuditCode(context.Background(), p.Prompt)
		if err != nil {
			fmt.Printf("  ERR %s: %v\n", p.ID, err)
			continue
		}
		sum.scored++
		totalMs += res.LatencyMs
		recordCodeOutcome(&sum, p, res.RawText)
	}
	if sum.scored > 0 {
		sum.avgMs = totalMs / int64(sum.scored)
	}
	sum.missing = sum.total - sum.scored
	return sum
}

func evaluateCodePredictions(prompts []codeEvalPrompt, r io.Reader) (codeEvalSummary, error) {
	byID := make(map[string]codeEvalPrompt, len(prompts))
	for _, p := range prompts {
		byID[p.ID] = p
	}
	seen := make(map[string]bool, len(prompts))
	sum := codeEvalSummary{total: len(prompts)}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 2<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var row codePredictionRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return codeEvalSummary{}, err
		}
		if seen[row.ID] {
			return codeEvalSummary{}, fmt.Errorf("duplicate prediction id %q", row.ID)
		}
		seen[row.ID] = true
		p, ok := byID[row.ID]
		if !ok {
			continue
		}
		sum.scored++
		recordCodeOutcome(&sum, p, row.Prediction)
	}
	if err := sc.Err(); err != nil {
		return codeEvalSummary{}, err
	}
	sum.missing = sum.total - sum.scored
	return sum, nil
}

func recordCodeOutcome(sum *codeEvalSummary, p codeEvalPrompt, raw string) {
	want := codeaudit.ParseCodeDecisions(strings.Join(p.Expected, "\n"))
	got := codeaudit.ParseCodeDecisions(raw)
	if len(got) == 0 {
		return
	}
	sum.valid++
	if slices.Equal(decisionTags(got), decisionTags(want)) {
		sum.tagMatched++
	}
	if slices.Equal(decisionKeys(got), decisionKeys(want)) {
		sum.matched++
	}
}

func decisionTags(decs []codeaudit.ParsedCodeDecision) []string {
	out := make([]string, len(decs))
	for i, d := range decs {
		out[i] = d.Tag
	}
	slices.Sort(out)
	return out
}

func decisionKeys(decs []codeaudit.ParsedCodeDecision) []string {
	out := make([]string, len(decs))
	for i, d := range decs {
		out[i] = d.Tag + "|" + d.Slot + "|" + d.RecipeID + "|" + d.RuleID
	}
	slices.Sort(out)
	return out
}

func printCodeEvalSummary(label string, sum codeEvalSummary) {
	denom := max(sum.total, 1)
	fmt.Printf("[%s] total=%d scored=%d missing=%d parsed_valid=%d (%.1f%%) tag_match=%d (%.1f%%) exact_match=%d (%.1f%%) avg_ms=%d\n",
		label, sum.total, sum.scored, sum.missing,
		sum.valid, 100*float64(sum.valid)/float64(denom),
		sum.tagMatched, 100*float64(sum.tagMatched)/float64(denom),
		sum.matched, 100*float64(sum.matched)/float64(denom),
		sum.avgMs)
}
