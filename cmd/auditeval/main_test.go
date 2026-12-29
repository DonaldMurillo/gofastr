package main

import (
	"strings"
	"testing"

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
