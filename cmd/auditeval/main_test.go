package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/outputtest"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

func brokenHierarchyGoldCase(id string) goldCase {
	snap := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/orders", PageKind: "entity_list", EntityName: "order"},
		Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
		Overflow: uiaudit.OverflowMeasurement{DocScrollWidth: 1280, DocClientWidth: 1280, OffenderIdx: -1},
		Sidebar:  uiaudit.SidebarMeasurement{NodeIdx: -1},
		Nodes: []uiaudit.LayoutNode{
			{Selector: "div.controls", Tag: "div", Kind: "filter", Rect: uiaudit.DOMRect{X: 16, Y: 68, Width: 1248, Height: 300}},
			{Selector: "table", Tag: "table", Kind: "table", Rect: uiaudit.DOMRect{X: 16, Y: 388, Width: 1248, Height: 320}},
		},
		Hierarchy: uiaudit.HierarchyMeasurement{
			ViewportHeight:        900,
			HeaderHeight:          56,
			ControlBandsAbove:     3,
			ControlsHeightPx:      300,
			ControlsFoldRatio:     0.33,
			PrimaryContentTop:     388,
			PrimaryContentIdx:     1,
			FilterContainerIdx:    0,
			OrphanWrapCount:       1,
			FirstOrphanIdx:        0,
			HasDataDisplay:        true,
			FirstTinyTargetIdx:    -1,
			FirstIOSZoomIdx:       -1,
			FirstCrushedTextIdx:   -1,
			FirstOcclusionIdx:     -1,
			FirstSqueezedInputIdx: -1,
			DesktopTableClipIdx:   -1,
			FirstTextClipIdx:      -1,
		},
	}
	_, mask := uiaudit.MaskLayoutSnapshot(snap)
	slot := mask.IndexToSlot[0]
	return goldCase{
		ID:       id,
		Category: "broken_hierarchy",
		Snapshot: snap,
		Expected: "ISSUE:\nrule=" + uiaudit.RuleBrokenHierarchy + " node=" + slot + " severity=medium reason=fragmented control hierarchy",
	}
}

func cleanPassGoldCase(id string) goldCase {
	snap := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/settings", PageKind: "form"},
		Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
		Overflow: uiaudit.OverflowMeasurement{DocScrollWidth: 1280, DocClientWidth: 1280, OffenderIdx: -1},
		Sidebar:  uiaudit.SidebarMeasurement{NodeIdx: -1},
		Nodes: []uiaudit.LayoutNode{
			{Selector: "main", Tag: "main", Kind: "main", Rect: uiaudit.DOMRect{X: 16, Y: 68, Width: 1248, Height: 600}},
		},
		Hierarchy: uiaudit.HierarchyMeasurement{
			ViewportHeight:        900,
			HeaderHeight:          56,
			PrimaryContentIdx:     -1,
			FilterContainerIdx:    -1,
			FirstOrphanIdx:        -1,
			FirstTinyTargetIdx:    -1,
			FirstIOSZoomIdx:       -1,
			FirstCrushedTextIdx:   -1,
			FirstOcclusionIdx:     -1,
			FirstSqueezedInputIdx: -1,
			DesktopTableClipIdx:   -1,
			FirstTextClipIdx:      -1,
		},
	}
	return goldCase{
		ID:       id,
		Category: "clean_form",
		Snapshot: snap,
		Expected: "PASS: clean form screen",
	}
}

func TestEvaluatePredictionsTracksMissingCases(t *testing.T) {
	cases := []goldCase{
		brokenHierarchyGoldCase("gold_033_broken_hierarchy_1"),
		cleanPassGoldCase("gold_001_clean_form_1"),
	}
	preds := `{"id":"gold_001_clean_form_1","prediction":"PASS: clean","confidence":0.95}` + "\n"
	sum, err := evaluatePredictions(cases, strings.NewReader(preds), 0.85, false)
	if err != nil {
		t.Fatalf("evaluatePredictions: %v", err)
	}
	if sum.total != 2 || sum.scored != 1 || sum.missing != 1 || sum.matched != 1 {
		t.Fatalf("unexpected full summary: %+v", sum)
	}
	sub, err := evaluatePredictions(cases, strings.NewReader(preds), 0.85, true)
	if err != nil {
		t.Fatalf("evaluatePredictions subset: %v", err)
	}
	if !sub.subsetMode || sub.total != 1 || sub.scored != 1 || sub.missing != 1 || sub.matched != 1 {
		t.Fatalf("unexpected subset summary: %+v", sub)
	}
}

func TestEvaluatePredictionsRejectsDuplicates(t *testing.T) {
	cases := []goldCase{cleanPassGoldCase("gold_001_clean_form_1")}
	dup := `{"id":"gold_001_clean_form_1","prediction":"PASS: clean","confidence":0.95}` + "\n" +
		`{"id":"gold_001_clean_form_1","prediction":"PASS: clean","confidence":0.95}` + "\n"
	if _, err := evaluatePredictions(cases, strings.NewReader(dup), 0.85, false); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate error, got %v", err)
	}
}

func TestEvaluatePredictionsChecksIssueRuleMatch(t *testing.T) {
	c1 := brokenHierarchyGoldCase("gold_033_broken_hierarchy_1")
	_, mask := uiaudit.MaskLayoutSnapshot(c1.Snapshot)
	slot := mask.IndexToSlot[0]

	wrongRule := `{"id":"gold_033_broken_hierarchy_1","prediction":"ISSUE:\nrule=` + uiaudit.RuleOrphanControlWrap + ` node=` + slot + ` severity=medium reason=wrap","confidence":0.95}` + "\n"
	sum, err := evaluatePredictions([]goldCase{c1}, strings.NewReader(wrongRule), 0.85, false)
	if err != nil {
		t.Fatalf("evaluatePredictions: %v", err)
	}
	if sum.valid != 1 || sum.matched != 0 {
		t.Fatalf("expected valid=1 matched=0 for wrong issue rule, got %+v", sum)
	}

	rightRule := `{"id":"gold_033_broken_hierarchy_1","prediction":"ISSUE:\nrule=` + uiaudit.RuleBrokenHierarchy + ` node=` + slot + ` severity=medium reason=hierarchy","confidence":0.95}` + "\n"
	sum2, err := evaluatePredictions([]goldCase{c1}, strings.NewReader(rightRule), 0.85, false)
	if err != nil {
		t.Fatalf("evaluatePredictions: %v", err)
	}
	if sum2.valid != 1 || sum2.matched != 1 {
		t.Fatalf("expected valid=1 matched=1 for matching issue rule, got %+v", sum2)
	}
}

func writeGoldFile(t *testing.T, cases []goldCase) string {
	t.Helper()
	var b strings.Builder
	for _, gc := range cases {
		line, err := json.Marshal(gc)
		if err != nil {
			t.Fatalf("marshal gold: %v", err)
		}
		b.Write(line)
		b.WriteString("\n\n")
	}
	path := filepath.Join(t.TempDir(), "gold.jsonl")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write gold: %v", err)
	}
	return path
}

func twoGoldCases() []goldCase {
	return []goldCase{brokenHierarchyGoldCase("gold_issue"), cleanPassGoldCase("gold_pass")}
}

func TestLoadGoldReadsEveryNonBlankLine(t *testing.T) {
	want := twoGoldCases()
	got, err := loadGold(writeGoldFile(t, want))
	if err != nil {
		t.Fatalf("loadGold: %v", err)
	}
	if len(got) != 2 || got[0].ID != "gold_issue" || got[1].ID != "gold_pass" {
		t.Fatalf("loaded %+v", got)
	}
	if got[0].Expected != want[0].Expected || got[0].Snapshot.Hierarchy.ControlBandsAbove != 3 || got[1].Category != "clean_form" {
		t.Fatalf("gold fields did not round-trip: %+v", got)
	}
	if _, err := loadGold(filepath.Join(t.TempDir(), "absent.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("missing file: want not-exist error, got %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.jsonl")
	if err := os.WriteFile(bad, []byte("{\"id\":\"a\"}\nnot json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var syn *json.SyntaxError
	if got, err := loadGold(bad); !errors.As(err, &syn) || got != nil {
		t.Fatalf("malformed line: want syntax error and no cases, got %v, %v", got, err)
	}
	blank := filepath.Join(t.TempDir(), "blank.jsonl")
	if err := os.WriteFile(blank, []byte("\n  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := loadGold(blank); err == nil || !strings.Contains(err.Error(), "no benchmark cases") || got != nil {
		t.Fatalf("file without cases: want a no-cases error and no cases, got %v, %v", got, err)
	}
}

func TestExportPromptsWritesOneGoPromptPerCase(t *testing.T) {
	cases := twoGoldCases()
	path := filepath.Join(t.TempDir(), "prompts.jsonl")
	out := outputtest.Stdout(t, func() { runExportPrompts(path, cases) })
	if want := "Exported 2 byte-identical Go prompts to " + path + "\n"; out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != len(cases) {
		t.Fatalf("exported %d lines, want %d", len(lines), len(cases))
	}
	for i, line := range lines {
		var got exportedPrompt
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("line %d: %v", i, err)
		}
		want := exportedPrompt{
			ID: cases[i].ID, Category: cases[i].Category, System: uiaudit.SystemPrompt,
			Prompt: uiaudit.FormatAuditPrompt(cases[i].Snapshot), Expected: cases[i].Expected,
		}
		if got != want {
			t.Errorf("line %d = %+v, want %+v", i, got, want)
		}
	}
	if err := writeExportedPrompts(filepath.Join(t.TempDir(), "no-such-dir", "p.jsonl"), cases); !os.IsNotExist(err) {
		t.Fatalf("unwritable path: want not-exist error, got %v", err)
	}
}

func TestRunValidateGoldCountsVerifiedCases(t *testing.T) {
	out := outputtest.Stdout(t, func() { runValidateGold(twoGoldCases()) })
	if want := "Validated 2 gold cases: 2 passed, 0 failed\n"; out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
}

func TestScorePipelineReportsAccuracyAndMisses(t *testing.T) {
	out := outputtest.Stdout(t, func() { scorePipeline(twoGoldCases(), nil, 0.85) })
	if want := "[Tier0+CalibratedS1] total=2 tag_acc=100.0% (2/2) rule_acc=100.0% (2/2) FP=0 FN=0\n"; out != want {
		t.Fatalf("agreeing gold: stdout = %q, want %q", out, want)
	}

	falsePos := brokenHierarchyGoldCase("fp_case")
	falsePos.Expected = "PASS: looks fine"
	falseNeg := cleanPassGoldCase("fn_case")
	falseNeg.Expected = brokenHierarchyGoldCase("x").Expected
	out = outputtest.Stdout(t, func() { scorePipeline([]goldCase{falsePos, falseNeg}, nil, 0.85) })
	for _, want := range []string{
		"  FP fp_case (broken_hierarchy): got findings=[",
		"  FN fn_case (clean_form): want " + uiaudit.RuleBrokenHierarchy + " got status=pass\n",
		"total=2 tag_acc=0.0% (0/2) rule_acc=0.0% (0/2) FP=1 FN=1\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("disagreeing gold: stdout %q lacks %q", out, want)
		}
	}
}

func TestScorePredictionsPrintsFullAndSubsetSummaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preds.jsonl")
	preds := `{"id":"gold_pass","prediction":"PASS: clean","confidence":0.95}` + "\n"
	if err := os.WriteFile(path, []byte(preds), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		subset bool
		want   string
	}{
		{false, "[Predictions] total=2 scored=1 missing=1 verifier_valid=1 (50.0%) matched=1 (50.0%) rejected=0\n"},
		{true, "[Predictions(subset)] total=1/2 missing=1 verifier_valid=1 (100.0%) matched=1 (100.0%) rejected=0\n"},
	} {
		out := outputtest.Stdout(t, func() { scorePredictions(twoGoldCases(), path, 0.85, tc.subset) })
		if out != tc.want {
			t.Errorf("subset=%v: stdout = %q, want %q", tc.subset, out, tc.want)
		}
	}
}

func TestEvaluatePredictionsRejectsAndSkips(t *testing.T) {
	cases := twoGoldCases()
	preds := "\n" +
		`{"id":"not_in_benchmark","prediction":"PASS: x","confidence":0.9}` + "\n" +
		`{"id":"gold_pass","prediction":"gibberish","confidence":0.9}` + "\n" +
		`{"id":"gold_issue","prediction":"ISSUE:\nrule=` + uiaudit.RuleBrokenHierarchy + ` node=<N999> severity=medium reason=x","confidence":0.9}` + "\n"
	sum, err := evaluatePredictions(cases, strings.NewReader(preds), 0.85, false)
	if err != nil {
		t.Fatalf("evaluatePredictions: %v", err)
	}
	want := predictionSummary{total: 2, benchmark: 2, scored: 2, rejected: 2}
	if sum != want {
		t.Fatalf("summary = %+v, want %+v", sum, want)
	}
	_, err = evaluatePredictions(cases, strings.NewReader("{\"id\":\"gold_pass\"}\n{broken\n"), 0.85, false)
	if err == nil || !strings.Contains(err.Error(), "line 2: invalid JSON") {
		t.Fatalf("malformed row: got %v", err)
	}
}

func TestPredictionMatchesExpected(t *testing.T) {
	issue := func(rule string) uiaudit.ParsedAuditOutput {
		return uiaudit.ParsedAuditOutput{Tag: uiaudit.TagIssue, Issues: []uiaudit.ParsedIssue{{RuleID: rule}}}
	}
	pass := uiaudit.ParsedAuditOutput{Tag: uiaudit.TagPass}
	escalate := uiaudit.ParsedAuditOutput{Tag: uiaudit.TagEscalate}
	for _, tc := range []struct {
		name        string
		parsed, exp uiaudit.ParsedAuditOutput
		conf        float64
		want        bool
	}{
		{"tag differs", pass, escalate, 0.99, false},
		{"confident pass", pass, pass, 0.99, true},
		{"unconfident pass", pass, pass, 0.5, false},
		{"absent confidence counts as confident", pass, pass, 0, true},
		{"unconfident escalate still matches", escalate, escalate, 0.5, true},
		{"same rule", issue("a"), issue("a"), 0.99, true},
		{"other rule", issue("a"), issue("b"), 0.99, false},
		{"issue without lines", uiaudit.ParsedAuditOutput{Tag: uiaudit.TagIssue}, issue("a"), 0.99, false},
	} {
		if got := predictionMatchesExpected(tc.parsed, tc.exp, tc.conf, 0.85); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRawGGUFResultMatchesExplainsMismatch(t *testing.T) {
	issue := func(rule string) uiaudit.ParsedAuditOutput {
		return uiaudit.ParsedAuditOutput{Tag: uiaudit.TagIssue, Issues: []uiaudit.ParsedIssue{{RuleID: rule}}}
	}
	res := uiaudit.NeuralAuditResult{RawText: "raw", LatencyMs: 7}
	for _, tc := range []struct {
		name        string
		parsed, exp uiaudit.ParsedAuditOutput
		want        bool
		wantOut     string
	}{
		{"tag", uiaudit.ParsedAuditOutput{Tag: uiaudit.TagPass}, issue("a"), false, "  TAG_MISMATCH c1 (7ms): want=ISSUE got=PASS (\"raw\")\n"},
		{"rule", issue("b"), issue("a"), false, "  RULE_MISMATCH c1 (7ms): want=a got=b\n"},
		{"same", issue("a"), issue("a"), true, ""},
	} {
		var got bool
		out := outputtest.Stdout(t, func() { got = rawGGUFResultMatches("c1", res, tc.parsed, tc.exp) })
		if got != tc.want || out != tc.wantOut {
			t.Errorf("%s: got %v with stdout %q, want %v with %q", tc.name, got, out, tc.want, tc.wantOut)
		}
	}
}

func TestScoringHelpers(t *testing.T) {
	tags := map[uiaudit.AuditStatus]uiaudit.OutputTag{
		uiaudit.AuditFail: uiaudit.TagIssue, uiaudit.AuditEscalate: uiaudit.TagEscalate,
		uiaudit.AuditAmbiguous: uiaudit.TagEscalate, uiaudit.AuditPass: uiaudit.TagPass,
	}
	for status, want := range tags {
		if got := statusToTag(status); got != want {
			t.Errorf("statusToTag(%s) = %s, want %s", status, got, want)
		}
	}
	if pct(1, 4) != 25 || pct(3, 0) != 0 {
		t.Errorf("pct(1,4)=%v pct(3,0)=%v, want 25 and 0", pct(1, 4), pct(3, 0))
	}
	for name, fn := range map[string]func(){
		"pipeline": func() { scorePipeline(nil, nil, 0.85) },
		"raw gguf": func() { scoreRawGGUF(nil, nil) },
	} {
		if out := outputtest.Stdout(t, fn); !strings.Contains(out, "total=0 ") || !strings.Contains(out, "0.0%") || strings.Contains(out, "NaN") {
			t.Errorf("%s summary of no cases = %q, want total=0 and 0.0%%, never NaN", name, out)
		}
	}
	bloat := []uiaudit.AuditFinding{{RuleID: uiaudit.RuleFilterChromeBloat}}
	if got := findingRules(bloat); len(got) != 1 || got[0] != uiaudit.RuleFilterChromeBloat {
		t.Errorf("findingRules = %v", got)
	}
	if !matchesExpectedRule(uiaudit.RuleBrokenHierarchy, bloat) {
		t.Error("filter chrome bloat should satisfy an expected broken hierarchy")
	}
	if matchesExpectedRule(uiaudit.RuleOrphanControlWrap, bloat) || matchesExpectedRule(uiaudit.RuleBrokenHierarchy, nil) {
		t.Error("an unrelated or absent finding must not match")
	}
}

func TestEvaluateCodePredictionsMatchesDecisions(t *testing.T) {
	prompts := []codeEvalPrompt{
		{
			ID:       "code_1",
			Category: "private_route",
			Expected: []string{"RECIPE: slot=$ROUTE0 recipe=auth reason=private route fix=wrap with RequireAuth"},
		},
		{
			ID:       "code_2",
			Category: "public_route",
			Expected: []string{"PASS: public marketing route"},
		},
	}
	preds := `{"id":"code_1","prediction":"RECIPE: slot=$ROUTE0 recipe=auth reason=needs auth fix=add middleware"}` + "\n" +
		`{"id":"code_2","prediction":"PASS: ok"}` + "\n"
	sum, err := evaluateCodePredictions(prompts, strings.NewReader(preds))
	if err != nil {
		t.Fatalf("evaluateCodePredictions: %v", err)
	}
	if sum.total != 2 || sum.scored != 2 || sum.valid != 2 || sum.tagMatched != 2 || sum.matched != 2 {
		t.Fatalf("unexpected exact code eval summary: %+v", sum)
	}

	wrongRecipe := `{"id":"code_1","prediction":"RECIPE: slot=$ROUTE0 recipe=middleware reason=wrong fix=wrong"}` + "\n"
	sum2, err := evaluateCodePredictions(prompts, strings.NewReader(wrongRecipe))
	if err != nil {
		t.Fatalf("evaluateCodePredictions wrong recipe: %v", err)
	}
	if sum2.scored != 1 || sum2.missing != 1 || sum2.tagMatched != 1 || sum2.matched != 0 {
		t.Fatalf("expected tag match without exact recipe match, got %+v", sum2)
	}
	if got := limitCodePrompts(prompts, 1); len(got) != 1 || got[0].ID != "code_1" {
		t.Fatalf("limitCodePrompts(1) = %+v, want only code_1", got)
	}
	if got := limitCodePrompts(prompts, 0); len(got) != 2 {
		t.Fatalf("limitCodePrompts(0) = %d, want 2", len(got))
	}
	if got := limitCodePrompts(prompts, 3); len(got) != 2 {
		t.Fatalf("limitCodePrompts(3) = %d, want 2", len(got))
	}

	multi := []codeEvalPrompt{{
		ID: "multi_1",
		Expected: []string{
			"PASS: slot=$ROUTE0 reason=public",
			"RECIPE: slot=$ROUTE1 recipe=auth reason=private fix=RequireAuth",
		},
	}}
	reversed := `{"id":"multi_1","prediction":"RECIPE: slot=$ROUTE1 recipe=auth reason=private fix=RequireAuth\nPASS: slot=$ROUTE0 reason=public"}` + "\n"
	sum3, err := evaluateCodePredictions(multi, strings.NewReader(reversed))
	if err != nil {
		t.Fatalf("evaluateCodePredictions multi reversed: %v", err)
	}
	if sum3.tagMatched != 1 || sum3.matched != 1 {
		t.Fatalf("reordered multi-decision should match both tags and exact decisions, got %+v", sum3)
	}
}

func TestCodeEvalModeScoresAPredictionsFileAgainstItsPrompts(t *testing.T) {
	dir := t.TempDir()
	file := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	prompts := file("eval_prompts.jsonl", `{"id":"code_1","category":"private_route","expected":["RECIPE: slot=$ROUTE0 recipe=auth reason=private route fix=wrap with RequireAuth"]}`+
		"\n\n"+`{"id":"code_2","category":"public_route","expected":["PASS: public marketing route"]}`+"\n")
	preds := file("predictions.jsonl", `{"id":"code_1","prediction":"RECIPE: slot=$ROUTE0 recipe=auth reason=needs auth fix=add middleware"}`+"\n"+
		`{"id":"not_in_the_prompts","prediction":"PASS: ok"}`+"\n")
	out := outputtest.Stdout(t, func() { runCodeEvalMode(prompts, "", preds, 0) })
	if want := "[CodePredictions] total=2 scored=1 missing=1 parsed_valid=1 (50.0%) tag_match=1 (50.0%) exact_match=1 (50.0%) avg_ms=0\n"; out != want {
		t.Errorf("code eval printed %q, want %q", out, want)
	}
	if out := outputtest.Stdout(t, func() { printCodeEvalSummary("Empty", codeEvalSummary{}) }); !strings.Contains(out, "total=0 ") || strings.Contains(out, "NaN") {
		t.Errorf("an empty summary printed %q", out)
	}
	if _, err := loadCodeEvalPrompts(filepath.Join(dir, "missing.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing prompts file: err = %v", err)
	}
	if got, err := loadCodeEvalPrompts(file("bad.jsonl", `{"id":"code_1"}`+"\n{not json\n")); err == nil {
		t.Errorf("a prompts file with a bad line loaded %d prompts and no error", len(got))
	}
	twice := `{"id":"code_1","prediction":"PASS: ok"}` + "\n" + `{"id":"code_1","prediction":"PASS: ok"}` + "\n"
	for name, body := range map[string]string{"a repeated id": twice, "a bad line": "{not json\n"} {
		if sum, err := evaluateCodePredictions([]codeEvalPrompt{{ID: "code_1"}}, strings.NewReader(body)); err == nil || sum != (codeEvalSummary{}) {
			t.Errorf("%s: summary %+v, err %v; want an error and no summary", name, sum, err)
		}
	}
}
