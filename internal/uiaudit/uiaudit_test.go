package uiaudit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/browserpath"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

func TestMaskVerifyAndRejectsHallucinations(t *testing.T) {
	snap := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/invoices", PageKind: "entity_list", EntityName: "invoice", SourceFile: "screen_invoices.go:42"},
		Viewport: uiaudit.ViewportSpec{Name: "mobile", Width: 390, Height: 844, Mobile: true},
		Scheme:   "light",
		Nodes: []uiaudit.LayoutNode{
			{Selector: "div.wide-card", Tag: "div", Kind: "card", Rect: uiaudit.DOMRect{X: 0, Y: 80, Width: 520, Height: 120}},
		},
		Overflow: uiaudit.OverflowMeasurement{
			DocScrollWidth:  520,
			DocClientWidth:  390,
			OverflowPx:      130,
			OffenderIdx:     0,
			OffenderSel:     "div.wide-card",
			OffenderRightPx: 520,
		},
	}

	prompt, mask := uiaudit.MaskLayoutSnapshot(snap)
	if !strings.Contains(prompt, "ROUTE: $ROUTE0 kind=entity_list") {
		t.Fatalf("prompt missing masked route: %s", prompt)
	}
	if !strings.Contains(prompt, "OVERFLOW: doc_px=130 offender=$NODE0") {
		t.Fatalf("prompt missing overflow telemetry: %s", prompt)
	}

	// Valid grounded output passes verifier.
	parsed, err := uiaudit.ParseAuditOutput("ISSUE:\nrule=horizontal_overflow node=$NODE0 severity=high reason=card overflows viewport")
	if err != nil {
		t.Fatalf("parse valid output: %v", err)
	}
	verified, err := uiaudit.VerifyParsedOutput(parsed, snap, mask, uiaudit.StageNeuralGGUF, 0.94)
	if err != nil || len(verified) != 1 || verified[0].Selector != "div.wide-card" {
		t.Fatalf("expected verified finding on div.wide-card, got %+v err=%v", verified, err)
	}

	// Hallucinated $NODE9 slot must be rejected.
	badSlot, err := uiaudit.ParseAuditOutput("ISSUE:\nrule=horizontal_overflow node=$NODE9 severity=high reason=hallucinated")
	if err != nil {
		t.Fatalf("parse badSlot: %v", err)
	}
	if _, err := uiaudit.VerifyParsedOutput(badSlot, snap, mask, uiaudit.StageNeuralGGUF, 0.95); err == nil {
		t.Fatal("verifier accepted hallucinated $NODE9 slot")
	}

	// Contradicted claim (sidebar_scroll_out when no sidebar exists) must be rejected.
	badClaim, err := uiaudit.ParseAuditOutput("ISSUE:\nrule=sidebar_scroll_out node=$NODE0 severity=high reason=fake sidebar")
	if err != nil {
		t.Fatalf("parse badClaim: %v", err)
	}
	if _, err := uiaudit.VerifyParsedOutput(badClaim, snap, mask, uiaudit.StageNeuralGGUF, 0.95); err == nil {
		t.Fatal("verifier accepted sidebar claim contradicted by geometry")
	}
}

func TestCalibratedS1DistinguishesFilterBloatFromIntentionalForm(t *testing.T) {
	// 1. Entity list with 3 stacked control rows eating 46% of viewport -> ISSUE.
	bloated := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/orders", PageKind: "entity_list"},
		Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
		Nodes: []uiaudit.LayoutNode{
			{Selector: "div.filters", Tag: "div", Kind: "filter", Rect: uiaudit.DOMRect{X: 20, Y: 80, Width: 1200, Height: 414}},
			{Selector: "table", Tag: "table", Kind: "table", Rect: uiaudit.DOMRect{X: 20, Y: 510, Width: 1200, Height: 400}},
		},
		Hierarchy: uiaudit.HierarchyMeasurement{
			ViewportHeight:     900,
			ControlBandsAbove:  3,
			ControlsHeightPx:   414,
			ControlsFoldRatio:  0.46,
			PrimaryContentTop:  510,
			PrimaryContentIdx:  1,
			FilterContainerIdx: 0,
			SearchControlCount: 1,
			FilterControlCount: 1,
			HasDataDisplay:     true,
		},
	}
	_, maskB := uiaudit.MaskLayoutSnapshot(bloated)
	resB := uiaudit.EvaluateLocalS1(bloated, maskB)
	if resB.Parsed.Tag != uiaudit.TagIssue {
		t.Fatalf("expected ISSUE for bloated entity_list filters, got %+v", resB)
	}

	// 2. Dedicated form page with compact fields -> PASS (not falsely flagged as filter bloat).
	formPage := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/settings", PageKind: "form"},
		Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
		Hierarchy: uiaudit.HierarchyMeasurement{
			ViewportHeight:    900,
			ControlBandsAbove: 2,
			ControlsHeightPx:  180,
			ControlsFoldRatio: 0.20,
			HasDataDisplay:    false,
		},
	}
	_, maskF := uiaudit.MaskLayoutSnapshot(formPage)
	resF := uiaudit.EvaluateLocalS1(formPage, maskF)
	if resF.Parsed.Tag != uiaudit.TagPass {
		t.Fatalf("expected PASS for clean form page, got %+v", resF)
	}

	// 3. Borderline entity_list -> ESCALATE (honest uncertainty).
	borderline := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/tickets", PageKind: "entity_list"},
		Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
		Hierarchy: uiaudit.HierarchyMeasurement{
			ViewportHeight:    900,
			ControlBandsAbove: 2,
			ControlsHeightPx:  252,
			ControlsFoldRatio: 0.28,
			HasDataDisplay:    true,
		},
	}
	_, maskE := uiaudit.MaskLayoutSnapshot(borderline)
	resE := uiaudit.EvaluateLocalS1(borderline, maskE)
	if resE.Parsed.Tag != uiaudit.TagEscalate {
		t.Fatalf("expected ESCALATE for borderline entity_list, got %+v", resE)
	}
}

func TestBaselineWaiverLock(t *testing.T) {
	graph := &uiaudit.AuditGraph{
		Nodes: []uiaudit.AuditNode{{Route: "/wide", Viewport: "mobile", Scheme: "light"}},
		Findings: []uiaudit.AuditFinding{{
			Route:      "/wide",
			Viewport:   "mobile",
			Scheme:     "light",
			RuleID:     uiaudit.RuleHorizontalOverflow,
			LayoutHash: "abc123",
			Summary:    "intentional wide canvas",
		}},
	}
	path := filepath.Join(t.TempDir(), "baseline.json")
	if err := uiaudit.SaveBaseline(path, graph); err != nil {
		t.Fatalf("SaveBaseline: %v", err)
	}
	b, err := uiaudit.LoadBaseline(path)
	if err != nil {
		t.Fatalf("LoadBaseline: %v", err)
	}
	if n := uiaudit.ApplyBaseline(graph, b); n != 1 {
		t.Fatalf("ApplyBaseline waived %d, want 1", n)
	}
	if graph.HasBlockingFailures() {
		t.Fatal("expected zero blocking failures after waiving the only finding")
	}

	// A waiver covers the element and the size it recorded, for every rule.
	accepted := []waiverCase{{"a#one", 10}, {"#save", 60}}
	path = filepath.Join(t.TempDir(), "measured.json")
	if err := uiaudit.SaveBaseline(path, waiverGraph(accepted[0], accepted[1])); err != nil {
		t.Fatalf("SaveBaseline: %v", err)
	}
	if b, err = uiaudit.LoadBaseline(path); err != nil {
		t.Fatalf("LoadBaseline: %v", err)
	}
	for _, tc := range []struct {
		name         string
		link, shift  waiverCase
		width, moved bool
	}{
		{"same findings", accepted[0], accepted[1], true, true},
		{"smaller defects", waiverCase{"a#one", 30}, waiverCase{"#save", 20}, true, true},
		{"another element", waiverCase{"a#two", 10}, waiverCase{"#pay", 60}, false, false},
		{"larger defects", waiverCase{"a#one", 4}, waiverCase{"#save", 380}, false, false},
	} {
		g := waiverGraph(tc.link, tc.shift)
		uiaudit.ApplyBaseline(g, b)
		if len(g.Findings) != 2 {
			t.Fatalf("%s: want 2 findings, got %+v", tc.name, g.Findings)
		}
		want := map[string]bool{"team.width": tc.width, uiaudit.RuleLayoutShiftFeedback: tc.moved}
		for _, f := range g.Findings {
			if f.Waived != want[f.RuleID] {
				t.Errorf("%s: %s on %s waived=%t, want %t (%s)", tc.name, f.RuleID, f.Selector, f.Waived, want[f.RuleID], f.Evidence)
			}
		}
	}
}

func TestBaselineCatchesOneMoreOffender(t *testing.T) {
	audit := func(widths ...float64) *uiaudit.AuditGraph {
		minWidth := 40.0
		maxHeight := 50.0
		snap := &uiaudit.PageSnapshot{
			Context:         uiaudit.PageContext{Path: "/"},
			Viewport:        uiaudit.ViewportSpec{Name: "desktop", Width: 1440, Height: 900},
			Scheme:          "light",
			CustomSelectors: map[string]uiaudit.CustomSelectorProbeResult{},
		}
		var elems []uiaudit.CustomSelectorElement
		for i, w := range widths {
			elems = append(elems, uiaudit.CustomSelectorElement{Selector: fmt.Sprintf("a#n%d", i), Rect: uiaudit.DOMRect{Width: w, Height: w * 2}})
		}
		snap.CustomSelectors["a.btn"] = uiaudit.CustomSelectorProbeResult{Elements: elems}
		rs := &uiaudit.RuleSetConfig{Rules: []uiaudit.DeclarativeRule{{
			ID: "team.box", Kind: "defect", Selector: "a.btn",
			Assert: &uiaudit.CustomAssertions{MinWidthPx: &minWidth, MaxHeightPx: &maxHeight},
		}}}
		n := uiaudit.EvaluateSnapshot(context.Background(), snap, nil, uiaudit.RunConfig{RuleSet: rs})
		return &uiaudit.AuditGraph{Nodes: []uiaudit.AuditNode{n}, Findings: slices.Clone(n.Findings)}
	}
	path := filepath.Join(t.TempDir(), "b.json")
	if err := uiaudit.SaveBaseline(path, audit(10, 45)); err != nil {
		t.Fatal(err)
	}
	b, err := uiaudit.LoadBaseline(path)
	if err != nil {
		t.Fatal(err)
	}
	// a#n1 now breaks the width limit too, behind the element already accepted.
	next := audit(10, 12)
	uiaudit.ApplyBaseline(next, b)
	if !next.HasBlockingFailures() {
		t.Fatalf("a second element breaking the same rule was waived: %+v", next.Findings)
	}
	same := audit(10, 45)
	uiaudit.ApplyBaseline(same, b)
	if same.HasBlockingFailures() {
		t.Fatalf("the accepted findings were not waived: %+v", same.Findings)
	}
}

type waiverCase struct {
	selector string
	px       float64
}

// waiverGraph audits one page with a too-narrow link and a layout shift, which
// the layout hash does not cover.
func waiverGraph(link, shift waiverCase) *uiaudit.AuditGraph {
	minWidth := 40.0
	snap := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/"},
		Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: 1440, Height: 900},
		Scheme:   "light",
		Shifts: []uiaudit.ShiftMeasurement{{
			ActionKind: "invalid_submit", ShiftedSelector: shift.selector,
			MaxShiftPx: shift.px, CLSScore: shift.px / 400, FeedbackAppeared: true,
		}},
		CustomSelectors: map[string]uiaudit.CustomSelectorProbeResult{"a.btn": {
			Elements: []uiaudit.CustomSelectorElement{{Selector: link.selector, Tag: "a", Rect: uiaudit.DOMRect{Width: link.px, Height: 10}}},
		}},
	}
	rs := &uiaudit.RuleSetConfig{Rules: []uiaudit.DeclarativeRule{{
		ID: "team.width", Kind: "defect", Selector: "a.btn", Assert: &uiaudit.CustomAssertions{MinWidthPx: &minWidth},
	}}}
	n := uiaudit.EvaluateSnapshot(context.Background(), snap, nil, uiaudit.RunConfig{RuleSet: rs})
	return &uiaudit.AuditGraph{Nodes: []uiaudit.AuditNode{n}, Findings: slices.Clone(n.Findings)}
}

func escalatingFilterSnapshot() *uiaudit.PageSnapshot {
	return &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/tickets", PageKind: "entity_list"},
		Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
		Nodes: []uiaudit.LayoutNode{
			{Selector: "div.filter-bar", Tag: "div", Kind: "filter", Rect: uiaudit.DOMRect{X: 16, Y: 80, Width: 1200, Height: 260}},
		},
		Hierarchy: uiaudit.HierarchyMeasurement{
			ViewportHeight:     900,
			ControlBandsAbove:  2,
			ControlsHeightPx:   260,
			ControlsFoldRatio:  0.29,
			FilterContainerIdx: 0,
			HasDataDisplay:     true,
		},
	}
}

func TestBYOLLMEscalationUsesVerifierGate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": "ISSUE:\nrule=filter_chrome_bloat node=$NODE0 severity=medium reason=stacked filters crowd the table",
				},
			}},
		})
	}))
	defer srv.Close()

	snap := escalatingFilterSnapshot()

	byo := uiaudit.NewBYOLLMAuditor(uiaudit.LLMConfig{
		Endpoint: srv.URL,
		Model:    "test-llm",
		Provider: "openai",
	})
	node := uiaudit.EvaluateSnapshot(context.Background(), snap, nil, uiaudit.RunConfig{
		BYOLLM: byo,
	})
	if node.Status != uiaudit.AuditFail || node.Stage != uiaudit.StageBYOLLM || len(node.Findings) != 1 {
		t.Fatalf("expected verified BYO-LLM escalation finding, got status=%s stage=%s findings=%+v", node.Status, node.Stage, node.Findings)
	}
}

// TestLiveBrowserProbesCatchAllFourDefectClassesAndPassCleanPages spins up a real HTTP
// fixture server and runs headless Chrome across all 4 UX defect classes Donald described
// plus a clean control dashboard to verify precision and recall end-to-end.
func TestLiveBrowserProbesCatchAllFourDefectClassesAndPassCleanPages(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/clean", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0;font-family:sans-serif;display:flex;min-height:1800px}
			aside{position:sticky;top:0;height:100vh;width:220px;flex:0 0 220px;background:#f3f4f6;padding:16px;box-sizing:border-box}
			main{flex:1;min-width:0;padding:16px}
			.toolbar{display:flex;gap:8px;align-items:center;margin-bottom:12px}
			.toolbar input{flex:1;min-width:0;font-size:16px;height:40px}
			.toolbar button{height:40px;min-width:44px}
			table{width:100%;border-collapse:collapse}
			td,th{padding:8px;border-bottom:1px solid #ddd;text-align:left}
			@media (max-width:768px){ aside{display:none} }
		</style></head><body>
			<aside><nav><a href="/clean">Dashboard</a></nav></aside>
			<main>
				<form class="toolbar" method="get"><input type="search" placeholder="Search orders"><button type="submit">Go</button></form>
				<table><thead><tr><th>Order</th><th>Status</th></tr></thead><tbody>
					<tr><td>#101</td><td>Paid</td></tr><tr><td>#102</td><td>Open</td></tr>
				</tbody></table>
			</main>
		</body></html>`))
	})

	mux.HandleFunc("/overflow", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0}
			.bad-wide{width:700px;height:80px;background:#fee}
		</style></head><body><main><div id="boom" class="bad-wide">Too wide</div></main></body></html>`))
	})

	mux.HandleFunc("/stacked-filters", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0;font-family:sans-serif;padding:16px}
			.row{margin-bottom:44px}
			input,select,button{display:block;height:48px;font-size:16px;width:280px}
			table{width:100%;margin-top:24px}
		</style></head><body><main>
			<div class="filter-panel">
				<div class="row"><input type="search" placeholder="Search records"></div>
				<div class="row"><button type="button">Apply Search</button></div>
				<div class="row"><select><option>Status: All</option></select></div>
				<div class="row"><select><option>Owner: Any</option></select></div>
			</div>
			<table><thead><tr><th>Name</th><th>State</th></tr></thead><tbody><tr><td>Acme</td><td>Active</td></tr></tbody></table>
		</main></body></html>`))
	})

	mux.HandleFunc("/shift-on-error", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0;font-family:sans-serif;padding:16px}
			#err{display:none;background:#fee;padding:24px;margin-bottom:16px;height:60px}
			input,button{display:block;margin-bottom:12px;font-size:16px;height:40px}
		</style></head><body><main>
			<div id="err" role="alert"></div>
			<form id="f" novalidate>
				<input id="email" type="email" required placeholder="Email">
				<button id="submit-btn" type="submit">Save</button>
			</form>
			<script>
				document.getElementById('f').addEventListener('submit', (e) => {
					e.preventDefault();
					const err = document.getElementById('err');
					err.textContent = 'Email is required!';
					err.style.display = 'block';
				});
			</script>
		</main></body></html>`))
	})

	mux.HandleFunc("/scrolling-sidebar", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0;display:flex;align-items:flex-start}
			aside{width:240px;height:360px;background:#eee;padding:16px}
			main{flex:1;height:2400px;padding:16px}
		</style></head><body>
			<aside id="dash-sidebar"><nav><a href="#">Overview</a></nav></aside>
			<main><h1>Dashboard</h1><p>Long dashboard content...</p></main>
		</body></html>`))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	graph, err := uiaudit.Run(context.Background(), uiaudit.RunConfig{
		Introspection: uiaudit.IntrospectionOptions{
			BaseURL: srv.URL,
			Pages:   []string{"/clean", "/overflow", "/stacked-filters", "/shift-on-error", "/scrolling-sidebar"},
		},
		Viewports: []uiaudit.ViewportSpec{
			{Name: "desktop", Width: 1280, Height: 900, Mobile: false},
			{Name: "mobile", Width: 390, Height: 844, Mobile: true},
		},
		Schemes: []string{"light"},
	})
	if err != nil {
		t.Fatalf("uiaudit.Run: %v", err)
	}

	assertRouteCaptured(t, graph, "/clean", "desktop", "mobile")
	assertNoBlockingFindingsOnRoute(t, graph.Findings, "/clean")
	assertHasFindingRule(t, graph.Findings, "/overflow", uiaudit.RuleHorizontalOverflow, "missed horizontal_overflow on /overflow")
	assertHasFindingRule(t, graph.Findings, "/stacked-filters", uiaudit.RuleFilterChromeBloat, "missed filter_chrome_bloat on /stacked-filters")
	assertHasFindingRule(t, graph.Findings, "/shift-on-error", uiaudit.RuleLayoutShiftFeedback, "missed layout_shift_on_feedback on /shift-on-error")
	assertHasFindingRule(t, graph.Findings, "/scrolling-sidebar", uiaudit.RuleSidebarScrollOut, "missed sidebar_scroll_out on /scrolling-sidebar")
}

func assertHasFindingRule(t *testing.T, findings []uiaudit.AuditFinding, route, rule, msg string) {
	t.Helper()
	for _, f := range findings {
		if f.Route == route && f.RuleID == rule {
			return
		}
	}
	t.Errorf("%s; findings=%+v", msg, findings)
}

func assertRouteCaptured(t *testing.T, graph *uiaudit.AuditGraph, route string, wantViewports ...string) {
	t.Helper()
	if len(graph.Unreachable) > 0 {
		t.Fatalf("unexpected unreachable pages: %+v", graph.Unreachable)
	}
	for _, vp := range wantViewports {
		found := false
		for _, n := range graph.Nodes {
			if n.Route == route && n.Viewport == vp && n.Snapshot != nil {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected captured snapshot for %s@%s, nodes=%d", route, vp, len(graph.Nodes))
		}
	}
}

func assertNoBlockingFindingsOnRoute(t *testing.T, findings []uiaudit.AuditFinding, route string) {
	t.Helper()
	for _, f := range findings {
		if f.Route == route && !f.Advisory {
			t.Errorf("false positive blocking defect on %s: %+v", route, f)
		}
	}
}

func assertNoFindingRuleOnRoute(t *testing.T, findings []uiaudit.AuditFinding, route, rule, msg string) {
	t.Helper()
	for _, f := range findings {
		if f.Route == route && f.RuleID == rule {
			t.Errorf("%s: %+v", msg, f)
		}
	}
}

func TestLiveBrowserProbesEdgeCaseDefectsAndFormExemption(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}

	mux := http.NewServeMux()

	// 1. Crushed text column (like 3-char vertical ribbon in mobile ResponsiveRows or broken CardRow).
	mux.HandleFunc("/crushed", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0;font-family:sans-serif;padding:16px}
			.row{display:grid;grid-template-columns:120px 28px 160px;gap:8px}
			.title{overflow-wrap:anywhere;font-size:14px}
		</style></head><body><main><div class="row"><div>Critical</div><h2 class="title">Elevated 502 error rate on checkout gateway</h2><div><button>Acknowledge</button></div></div></main></body></html>`))
	})

	// 2. Stuck-open dropdown overlay + overlapping card badge/heading.
	mux.HandleFunc("/occluded", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0;font-family:sans-serif}
			main{position:relative;min-height:600px;padding:16px}
			.panel{position:absolute;top:60px;left:16px;width:320px;height:360px;background:#fff;border:1px solid #ccc;z-index:10}
		</style></head><body><main>
			<details open data-hui-disclosure-dismiss=""><summary>Filters</summary><div class="panel">Open popover covering content</div></details>
			<h1>Inbox</h1><p>Tickets</p>
		</main></body></html>`))
	})

	// 3. Squeezed search input (<115px) beside toolbar buttons.
	mux.HandleFunc("/squeezed", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0;font-family:sans-serif;padding:16px}
			form{display:flex;align-items:center;gap:8px;width:358px}
			input{width:64px;height:44px;font-size:16px}
			button{height:44px;min-width:120px}
		</style></head><body><main>
			<form method="get"><input type="search" placeholder="Search deals"><button type="button">Filters</button><button type="button">+ New Deal</button></form>
		</main></body></html>`))
	})

	// 4. Desktop table clipping action buttons inside horizontal scroll wrapper.
	mux.HandleFunc("/desk-clip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0;font-family:sans-serif;padding:24px}
			.wrap{width:900px;overflow-x:auto}
			table{width:1300px;border-collapse:collapse}
			td,th{padding:8px;white-space:nowrap}
		</style></head><body><main><div class="wrap"><table><thead><tr><th>Title</th><th>Col2</th><th>Col3</th><th>Actions</th></tr></thead><tbody>
			<tr><td>Item One</td><td>Data</td><td>More</td><td><button>Edit</button> <button>Delete</button></td></tr>
		</tbody></table></div></main></body></html>`))
	})

	// 5. Card-grid catalog with mobile-stacked <aside> filter tower above it.
	mux.HandleFunc("/card-catalog", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0;font-family:sans-serif;padding:16px}
			aside{width:100%}
			aside .row{margin-bottom:44px}
			aside input, aside select, aside button{display:block;height:48px;font-size:16px;width:280px}
			.grid{display:grid;grid-template-columns:1fr;gap:12px;margin-top:24px}
			article.fui-card{height:120px;border:1px solid #ddd;padding:12px}
		</style></head><body>
			<aside><div class="row"><input type="search" placeholder="Search"></div><div class="row"><select><option>Category</option></select></div><div class="row"><select><option>Price</option></select></div><div class="row"><button type="button">Apply</button></div></aside>
			<main><div class="grid"><article class="fui-card">Card 1</article><article class="fui-card">Card 2</article><article class="fui-card">Card 3</article></div></main>
		</body></html>`))
	})

	// 6. Clean dedicated POST creation form above a helper <ul> guidelines list (App 09 /jobs/new pattern — MUST PASS).
	mux.HandleFunc("/jobs/new", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0;font-family:sans-serif;padding:16px}
			form{display:flex;flex-direction:column;gap:24px;margin-bottom:32px}
			input,select,button{height:44px;font-size:16px;width:300px}
			ul{min-height:160px}
		</style></head><body><main>
			<h1>Post a Job</h1>
			<form method="post">
				<input type="text" placeholder="Job Title">
				<select><option>Engineering</option></select>
				<select><option>Remote</option></select>
				<input type="text" placeholder="Salary Range">
				<button type="submit">Publish Job</button>
			</form>
			<ul><li>Be specific about compensation</li><li>Include remote policy</li><li>List interview stages</li><li>State response timeline</li></ul>
		</main></body></html>`))
	})

	// 7. Dashboard with a 4-card KPI StatStrip above a 4-row stacked FilterToolbar above a table.
	// The KPI StatStrip must NOT be misclassified as primaryTop (which previously masked filter_chrome_bloat).
	mux.HandleFunc("/kpi-stacked-filters", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0;font-family:sans-serif;padding:16px}
			.fui-stack{display:flex;flex-direction:column;gap:16px}
			.fui-stat-strip{display:grid;grid-template-columns:1fr 1fr;gap:8px;margin-bottom:16px}
			.fui-stat-card{height:76px;border:1px solid #ddd;padding:10px}
			.ft{display:flex;flex-direction:column;gap:28px;margin-bottom:24px}
			.ft input,.ft select,.ft button{height:48px;font-size:16px;width:300px;display:block}
			table{width:100%;border-collapse:collapse}
			td,th{padding:10px;border-bottom:1px solid #eee}
		</style></head><body><main><div class="fui-layout fui-stack" data-cui-comp="ui-layout">
			<header data-cui-comp="ui-page-header"><h1>Claims Queue</h1></header>
			<section class="fui-stat-strip" data-cui-comp="ui-stat-strip">
				<article class="fui-stat-card" data-cui-comp="ui-stat-card">Open: 14</article>
				<article class="fui-stat-card" data-cui-comp="ui-stat-card">Pending: 8</article>
				<article class="fui-stat-card" data-cui-comp="ui-stat-card">Approved: 42</article>
				<article class="fui-stat-card" data-cui-comp="ui-stat-card">Flagged: 3</article>
			</section>
			<form class="ft" method="get" data-cui-comp="ui-filter-toolbar">
				<input type="search" placeholder="Search claims">
				<select><option>All Statuses</option></select>
				<select><option>All Tiers</option></select>
				<select><option>All Adjusters</option></select>
				<button type="submit">Apply Filters</button>
			</form>
			<div data-cui-comp="ui-data-table"><table><thead><tr><th>Claim</th><th>Status</th></tr></thead><tbody><tr><td>CLM-101</td><td>Open</td></tr><tr><td>CLM-102</td><td>Pending</td></tr></tbody></table></div>
		</div></main></body></html>`))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	graph, err := uiaudit.Run(context.Background(), uiaudit.RunConfig{
		Introspection: uiaudit.IntrospectionOptions{
			BaseURL: srv.URL,
			Pages:   []string{"/crushed", "/occluded", "/squeezed", "/desk-clip", "/card-catalog", "/jobs/new", "/kpi-stacked-filters"},
		},
		Viewports: []uiaudit.ViewportSpec{
			{Name: "desktop", Width: 1280, Height: 900, Mobile: false},
			{Name: "mobile", Width: 390, Height: 844, Mobile: true},
		},
		Schemes: []string{"light"},
	})
	if err != nil {
		t.Fatalf("uiaudit.Run: %v", err)
	}

	assertHasFindingRule(t, graph.Findings, "/crushed", uiaudit.RuleCrushedTextColumn, "missed crushed_text_column on /crushed")
	assertHasFindingRule(t, graph.Findings, "/occluded", uiaudit.RuleElementOcclusion, "missed element_occlusion on /occluded")
	assertHasFindingRule(t, graph.Findings, "/squeezed", uiaudit.RuleSqueezedInput, "missed squeezed_input_control on /squeezed")
	assertHasFindingRule(t, graph.Findings, "/desk-clip", uiaudit.RuleDesktopTableClip, "missed desktop_table_clip on /desk-clip")
	assertHasFindingRule(t, graph.Findings, "/card-catalog", uiaudit.RuleFilterChromeBloat, "missed filter_chrome_bloat on /card-catalog (card-grid + stacked aside)")
	assertHasFindingRule(t, graph.Findings, "/kpi-stacked-filters", uiaudit.RuleFilterChromeBloat, "missed filter_chrome_bloat on /kpi-stacked-filters (KPI StatStrip must not steal primaryTop)")
	assertRouteCaptured(t, graph, "/jobs/new", "desktop", "mobile")
	assertNoFindingRuleOnRoute(t, graph.Findings, "/jobs/new", uiaudit.RuleFilterChromeBloat, "false positive filter_chrome_bloat on POST creation form /jobs/new")
}

func TestLiveBrowserProbesTabletHeaderMediaAndBrokenAssets(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}

	mux := http.NewServeMux()
	// 1. Tablet DetailList + MetricBand text collision fixture.
	mux.HandleFunc("/tablet-overlap", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><style>
			body{margin:0;padding:16px;font-family:sans-serif}
			.fui-detail-list__row{display:grid;grid-template-columns:auto minmax(0,1fr);gap:8px;width:150px;white-space:nowrap}
			.fui-detail-list__term{margin:0}
			.fui-detail-list__value{margin:0;min-width:0;display:flex;justify-content:flex-end;overflow:visible}
		</style></head><body><main>
			<dl class="fui-detail-list">
				<div class="fui-detail-list__row">
					<dt class="fui-detail-list__term">Forecaster</dt>
					<dd class="fui-detail-list__value">E. Lindholm</dd>
				</div>
			</dl>
		</main></body></html>`))
	})
	// 2. Wrapped top header nav links on tablet (768px).
	mux.HandleFunc("/header-wrap", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><style>
			body{margin:0;font-family:sans-serif}
			header{display:flex;align-items:center;gap:12px;padding:12px 16px;border-bottom:1px solid #ddd}
			header nav{display:flex;gap:12px;max-width:220px}
			header nav a{line-height:20px;white-space:normal}
		</style></head><body>
			<header><strong>Brand</strong><nav>
				<a href="/a">Now Showing Calendar</a>
				<a href="/b">Special Repertory Series</a>
				<a href="/c">Membership &amp; Passes</a>
			</nav></header>
			<main><p>Content</p></main>
		</body></html>`))
	})
	// 3. Sibling card grid with staggered cover art tops (>=14px delta).
	mux.HandleFunc("/card-stagger", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		svg := `data:image/svg+xml;utf8,<svg xmlns="http://www.w3.org/2000/svg" width="200" height="200"><rect width="200" height="200" fill="%23334155"/></svg>`
		_, _ = w.Write([]byte(`<!doctype html><html><head><style>
			body{margin:0;padding:16px;font-family:sans-serif}
			.grid{display:grid;grid-template-columns:repeat(2,280px);gap:16px}
			article{border:1px solid #ccc;padding:16px}
			p{margin:0 0 8px;line-height:22px}
			img{display:block;width:240px;height:140px}
		</style></head><body><main><div class="grid">
			<article data-cui-comp="ui-card"><h3>Card A</h3><p>Long wrapping subtitle that spans two full lines inside the header box here</p><img alt="A" src='` + svg + `'></article>
			<article data-cui-comp="ui-card"><h3>Card B</h3><p>Short</p><img alt="B" src='` + svg + `'></article>
		</div></main></body></html>`))
	})
	// 4. Broken visible <img> asset (404).
	mux.HandleFunc("/broken-img", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><body><main>
			<h1>Gallery</h1>
			<img src="/does-not-exist.svg" alt="Missing artwork" width="320" height="200">
		</main></body></html>`))
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	graph, err := uiaudit.Run(context.Background(), uiaudit.RunConfig{
		Introspection: uiaudit.IntrospectionOptions{
			BaseURL: srv.URL,
			Pages:   []string{"/tablet-overlap", "/header-wrap", "/card-stagger", "/broken-img"},
		},
		Viewports: []uiaudit.ViewportSpec{
			{Name: "tablet", Width: 768, Height: 1024, Mobile: true},
		},
		Schemes: []string{"light"},
	})
	if err != nil {
		t.Fatalf("uiaudit.Run: %v", err)
	}

	hasRule := func(route, rule string) bool {
		for _, f := range graph.Findings {
			if f.Route == route && f.RuleID == rule {
				return true
			}
		}
		return false
	}

	if !hasRule("/tablet-overlap", uiaudit.RuleElementOcclusion) {
		t.Errorf("missed element_occlusion on /tablet-overlap; findings=%+v", graph.Findings)
	}
	if !hasRule("/header-wrap", uiaudit.RuleHeaderWrapBloat) {
		t.Errorf("missed header_wrap_bloat on /header-wrap; findings=%+v", graph.Findings)
	}
	if !hasRule("/card-stagger", uiaudit.RuleCardMediaMisaligned) {
		t.Errorf("missed card_media_misaligned on /card-stagger; findings=%+v", graph.Findings)
	}
	if !hasRule("/broken-img", uiaudit.RuleBrokenMedia) {
		t.Errorf("missed broken_media on /broken-img; findings=%+v", graph.Findings)
	}
}

func TestProbeMutationsDefaultDoesNotSubmitPostForms(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}

	var postHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/delete-item", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			postHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("mutated"))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"></head><body><main>
			<h1>Danger Zone</h1>
			<form method="post" action="/delete-item">
				<select name="target" required><option value="prod" selected>Production</option></select>
				<button type="submit">Delete Forever</button>
			</form>
			<form method="get" action="/delete-item">
				<button type="submit" formmethod="post">Formmethod Override</button>
			</form>
		</main></body></html>`))
	})
	mux.HandleFunc("/delete-spa", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			postHits.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"></head><body><main>
			<h1>SPA Danger</h1>
			<form action="/delete-spa" data-cui-spa><button type="submit">Delete SPA</button></form>
			<form action="/delete-spa" enctype="application/json"><button type="submit">Delete JSON</button></form>
		</main></body></html>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	graph, err := uiaudit.Run(context.Background(), uiaudit.RunConfig{
		Introspection: uiaudit.IntrospectionOptions{
			BaseURL: srv.URL,
			Pages:   []string{"/delete-item", "/delete-spa"},
		},
		Viewports: []uiaudit.ViewportSpec{{Name: "desktop", Width: 1280, Height: 900}},
		Schemes:   []string{"light"},
	})
	if err != nil {
		t.Fatalf("uiaudit.Run: %v", err)
	}
	assertRouteCaptured(t, graph, "/delete-item", "desktop")
	assertRouteCaptured(t, graph, "/delete-spa", "desktop")
	if got := postHits.Load(); got != 0 {
		t.Fatalf("ProbeMutations=false submitted POST form %d time(s); read-only audit must never mutate data", got)
	}
}

func TestProbeSubmitterRPCRequiresMutationOptIn(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}
	var reads, writes atomic.Int32
	mux := http.NewServeMux()
	runtime := router.New()
	widget.MountRuntime(runtime)
	mux.Handle("/__gofastr/", runtime)
	mux.HandleFunc("/operation", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			reads.Add(1)
		} else {
			writes.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("/probe", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><body>
			<form method="get"><button data-cui-rpc="/operation">Save</button></form>
			<form method="get" data-cui-rpc="/operation" data-cui-rpc-method="GET">
				<button data-cui-rpc="/operation" data-cui-rpc-method="DELETE">Remove</button>
			</form>` + widget.RuntimeTag() + `</body></html>`))
	})
	mux.HandleFunc("/read", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><body>
			<form method="post" action="/operation"><button data-cui-rpc="/operation" data-cui-rpc-method="GET">Search</button></form>
			<form method="get" data-cui-spa action="/operation"><button formmethod="">Save</button></form>` + widget.RuntimeTag() + `</body></html>`))
	})
	mux.HandleFunc("/form-rpc", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><body>
			<form method="post" data-cui-rpc="/operation" data-cui-rpc-method="GET"><button>Search</button></form>
			<form method="get" data-cui-rpc="/operation"><button>Save</button></form>` + widget.RuntimeTag() + `</body></html>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, allow := range []bool{false, true} {
		graph, err := uiaudit.Run(context.Background(), uiaudit.RunConfig{
			Introspection: uiaudit.IntrospectionOptions{BaseURL: srv.URL, Pages: []string{"/probe", "/read", "/form-rpc"}},
			Viewports:     []uiaudit.ViewportSpec{{Name: "desktop", Width: 1280, Height: 900}},
			Schemes:       []string{"light"}, ProbeMutations: allow,
		})
		if err != nil {
			t.Fatal(err)
		}
		assertRouteCaptured(t, graph, "/probe", "desktop")
		assertRouteCaptured(t, graph, "/read", "desktop")
		assertRouteCaptured(t, graph, "/form-rpc", "desktop")
		want := int32(0)
		if allow {
			want = 4
		}
		if gotReads, gotWrites := reads.Swap(0), writes.Swap(0); gotReads != 2 || gotWrites != want {
			t.Errorf("ProbeMutations=%t: got %d GET and %d writes, want 2 GET and %d writes", allow, gotReads, gotWrites, want)
		}
	}
}

func TestBrokenCalibrationWeightsErrorsAndS1ScoresHierarchyAfterTier0Shift(t *testing.T) {
	prof, ok := uiaudit.BuiltinTasteProfile("default-product")
	if !ok {
		t.Fatal("default-product profile missing")
	}
	prof.CalibrationWeights = filepath.Join(t.TempDir(), "missing-weights.json")
	if _, err := uiaudit.Run(context.Background(), uiaudit.RunConfig{
		Introspection: uiaudit.IntrospectionOptions{BaseURL: "http://127.0.0.1:1", Pages: []string{"/"}},
		TasteProfile:  prof,
	}); err == nil || !strings.Contains(err.Error(), "calibration_weights") {
		t.Fatalf("expected error for missing calibration_weights, got %v", err)
	}

	snap := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/orders", PageKind: "entity_list"},
		Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
		Nodes: []uiaudit.LayoutNode{
			{Selector: "div.filter-bar", Tag: "div", Kind: "filter", Rect: uiaudit.DOMRect{X: 16, Y: 80, Width: 1200, Height: 260}},
			{Selector: "main > table", Tag: "table", Kind: "table", Rect: uiaudit.DOMRect{X: 16, Y: 360, Width: 1200, Height: 400}},
		},
		Shifts: []uiaudit.ShiftMeasurement{{
			TriggerSelector:  "form",
			ShiftedSelector:  "main > table",
			MaxShiftPx:       16,
			CLSScore:         0.08,
			FeedbackAppeared: true,
		}},
		Hierarchy: uiaudit.HierarchyMeasurement{
			ViewportHeight:     900,
			ControlBandsAbove:  3,
			ControlsHeightPx:   260,
			ControlsFoldRatio:  0.29,
			FilterContainerIdx: 0,
			PrimaryContentIdx:  1,
			HasDataDisplay:     true,
		},
	}
	node := uiaudit.EvaluateSnapshot(context.Background(), snap, nil, uiaudit.RunConfig{})
	hasHierarchy := false
	for _, f := range node.Findings {
		if f.RuleID == uiaudit.RuleFilterChromeBloat || f.RuleID == uiaudit.RuleBrokenHierarchy {
			hasHierarchy = true
		}
	}
	if !hasHierarchy && node.Status != uiaudit.AuditEscalate {
		t.Fatalf("expected S1 to evaluate borderline hierarchy despite Tier 0 shift, got status=%s findings=%+v traces=%+v", node.Status, node.Findings, node.Traces)
	}
}

func TestA11yBaselineWaiverIncludesIdentity(t *testing.T) {
	graph := &uiaudit.AuditGraph{
		Findings: []uiaudit.AuditFinding{{
			Route:      "/page",
			Viewport:   "desktop",
			Scheme:     "light",
			RuleID:     uiaudit.RuleA11yViolation,
			Selector:   "#btn",
			Summary:    "[color-contrast] low contrast",
			LayoutHash: "samehash",
		}},
	}
	path := filepath.Join(t.TempDir(), "baseline.json")
	if err := uiaudit.SaveBaseline(path, graph); err != nil {
		t.Fatal(err)
	}
	b, err := uiaudit.LoadBaseline(path)
	if err != nil {
		t.Fatal(err)
	}
	next := &uiaudit.AuditGraph{
		Findings: []uiaudit.AuditFinding{
			{Route: "/page", Viewport: "desktop", Scheme: "light", RuleID: uiaudit.RuleA11yViolation, Selector: "#btn", Summary: "[color-contrast] low contrast", LayoutHash: "samehash"},
			{Route: "/page", Viewport: "desktop", Scheme: "light", RuleID: uiaudit.RuleA11yViolation, Selector: "#btn", Summary: "[button-name] missing label", LayoutHash: "samehash"},
			{Route: "/page", Viewport: "desktop", Scheme: "light", RuleID: uiaudit.RuleA11yViolation, Selector: "#other", Summary: "[color-contrast] low contrast", LayoutHash: "samehash"},
		},
	}
	if waived := uiaudit.ApplyBaseline(next, b); waived != 1 {
		t.Fatalf("ApplyBaseline waived %d, want 1", waived)
	}
	if !next.Findings[0].Waived || next.Findings[1].Waived || next.Findings[2].Waived {
		t.Fatalf("unexpected waiver flags: %+v", next.Findings)
	}
}

func TestParseAuditOutputRejectsConflictingTrailingPass(t *testing.T) {
	raw := "PASS: clean\nISSUE:\nrule=filter_chrome_bloat node=none severity=medium reason=stacked controls"
	if _, err := uiaudit.ParseAuditOutput(raw); err == nil {
		t.Fatal("expected ParseAuditOutput to reject conflicting trailing output after PASS")
	}
}

func TestVerifierKeepsMeasuredOffenderAndMobileGate(t *testing.T) {
	snap := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/p", PageKind: "custom"},
		Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: 1280, Height: 900, Mobile: false},
		Scheme:   "light",
		Nodes: []uiaudit.LayoutNode{
			{Selector: "#header", Tag: "header", Kind: "header", Rect: uiaudit.DOMRect{X: 0, Y: 0, Width: 1280, Height: 60}},
			{Selector: "#wide-card", Tag: "div", Kind: "card", Rect: uiaudit.DOMRect{X: 0, Y: 80, Width: 1400, Height: 100}},
		},
		Overflow: uiaudit.OverflowMeasurement{
			DocScrollWidth: 1400,
			DocClientWidth: 1280,
			OverflowPx:     120,
			OffenderIdx:    1,
			OffenderSel:    "#wide-card",
		},
		Hierarchy: uiaudit.HierarchyMeasurement{
			TinyTouchTargetCount: 2,
			IOSZoomInputCount:    2,
		},
	}
	_, mask := uiaudit.MaskLayoutSnapshot(snap)
	parsed, err := uiaudit.ParseAuditOutput("ISSUE:\nrule=horizontal_overflow node=$NODE0 severity=high reason=overflow")
	if err != nil {
		t.Fatal(err)
	}
	findings, err := uiaudit.VerifyParsedOutput(parsed, snap, mask, uiaudit.StageBYOLLM, 0.9)
	if err != nil || len(findings) != 1 {
		t.Fatalf("VerifyParsedOutput: %+v err=%v", findings, err)
	}
	if findings[0].Selector != "#wide-card" || !strings.Contains(findings[0].Evidence, "#wide-card") {
		t.Fatalf("unrelated slot overwrote measured offender: %+v", findings[0])
	}
	for _, rule := range []string{uiaudit.RuleTouchTargetTooSmall, uiaudit.RuleIOSInputZoom} {
		p, err := uiaudit.ParseAuditOutput("ISSUE:\nrule=" + rule + " node=none severity=medium reason=mobile rule on desktop")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := uiaudit.VerifyParsedOutput(p, snap, mask, uiaudit.StageBYOLLM, 0.9); err == nil {
			t.Fatalf("expected desktop viewport to reject mobile-only rule %s", rule)
		}
	}
}

func TestBYOLLMEscalateAndProbePreserveEscalation(t *testing.T) {
	for _, reply := range []string{"ESCALATE: needs visual review", "PROBE:\nCLICK $NODE0"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{"content": reply},
				}},
			})
		}))
		byo := uiaudit.NewBYOLLMAuditor(uiaudit.LLMConfig{Endpoint: srv.URL, Model: "m", Provider: "openai"})
		node := uiaudit.EvaluateSnapshot(context.Background(), escalatingFilterSnapshot(), nil, uiaudit.RunConfig{BYOLLM: byo})
		srv.Close()
		if node.Status != uiaudit.AuditEscalate {
			t.Fatalf("reply %q changed status to %s, want escalate", reply, node.Status)
		}
	}
}

func TestDiscoverAppAsUserFailureAndCrossOriginRedirectGuard(t *testing.T) {
	if _, err := uiaudit.DiscoverApp(context.Background(), uiaudit.IntrospectionOptions{
		BaseURL: "http://127.0.0.1:1",
		AsUser:  "admin@example.com",
	}); err == nil {
		t.Fatal("expected DiscoverApp to fail when AsUser is set without MCP key")
	}

	var gotKey atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Dev-Key") != "" || r.Header.Get("X-API-Key") != "" {
			gotKey.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			http.Redirect(w, r, other.URL+"/mcp", http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer redir.Close()

	_, _ = uiaudit.DiscoverApp(context.Background(), uiaudit.IntrospectionOptions{
		BaseURL: redir.URL,
		MCPKey:  "secret-proof",
		Pages:   []string{"/"},
		Client:  &http.Client{},
	})
	if gotKey.Load() != 0 {
		t.Fatal("X-Gofastr-Dev-Key leaked across cross-origin redirect")
	}
}

func TestLiveBrowserHTTP500AndTableClipPriority(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/boom", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`<!doctype html><html><body><main><h1>Server Error</h1></main></body></html>`))
	})
	mux.HandleFunc("/two-tables", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head><style>
			body{margin:0;padding:16px}
			.wrap{width:600px;overflow-x:auto;margin-bottom:24px}
			.t1{width:645px;border-collapse:collapse}
			.t2{width:690px;border-collapse:collapse}
			td,th{white-space:nowrap;padding:8px}
		</style></head><body><main>
			<div class="wrap"><table class="t1"><tbody><tr><td>Item</td><td style="width:520px">Detail</td><td><button>Edit</button></td></tr></tbody></table></div>
			<div class="wrap"><table class="t2"><tbody><tr><td>Wide text only</td><td style="width:620px">No action controls here</td></tr></tbody></table></div>
		</main></body></html>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	graph, err := uiaudit.Run(context.Background(), uiaudit.RunConfig{
		Introspection: uiaudit.IntrospectionOptions{
			BaseURL: srv.URL,
			Pages:   []string{"/boom", "/two-tables"},
		},
		// Two viewports: a failing route is listed once, not once for each.
		Viewports: []uiaudit.ViewportSpec{{Name: "desktop", Width: 1280, Height: 900}, {Name: "mobile", Width: 390, Height: 844, Mobile: true}},
		Schemes:   []string{"light"},
	})
	if err != nil {
		t.Fatalf("uiaudit.Run: %v", err)
	}
	if len(graph.Unreachable) != 1 || graph.Unreachable[0].Route != "/boom" {
		t.Fatalf("expected /boom HTTP 500 in Unreachable, got %+v", graph.Unreachable)
	}
	assertHasFindingRule(t, graph.Findings, "/two-tables", uiaudit.RuleDesktopTableClip, "second wider non-action table overwrote clipped-action table")
}

// An app that checks form posts for a CSRF token still answers the audit's own calls.
func TestDiscoverAppSignsInPastCSRF(t *testing.T) {
	guard := middleware.CSRF(middleware.CSRFConfig{Skip: middleware.SkipBearerAuth()})
	srv := httptest.NewServer(guard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"structuredContent":{"name":"session","value":"abc"}}}`)
	})))
	defer srv.Close()
	got, err := uiaudit.DiscoverApp(t.Context(), uiaudit.IntrospectionOptions{BaseURL: srv.URL, MCPKey: "proof", AsUser: "ada@example.com", Pages: []string{"/"}})
	if err != nil || got.Cookie == nil || got.Cookie.Value != "abc" {
		t.Fatalf("sign in past CSRF: %+v, %v", got, err)
	}
}

// The accessibility scan leaves the next page to open in the scheme it is audited in.
func TestLiveScanKeepsEachScheme(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}
	script, err := runtime.ColorSchemeJS()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><html lang="en"><head><title>Notes</title><meta name="viewport" content="width=device-width"><script>%s</script><style>
			body{background:#fff;color:#111}
			[data-color-scheme="dark"] body{background:#111;color:#eee}
		</style></head><body><main><h1>Notes</h1><p>Nothing yet.</p><p>Write one.</p><p>It is saved.</p></main></body></html>`, script)
	}))
	defer srv.Close()
	graph, err := uiaudit.Run(t.Context(), uiaudit.RunConfig{
		Introspection: uiaudit.IntrospectionOptions{BaseURL: srv.URL, Pages: []string{"/"}},
		Viewports:     []uiaudit.ViewportSpec{{Name: "desktop", Width: 1280, Height: 900}},
		Schemes:       []string{"light", "dark"},
		IncludeA11y:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(graph.Nodes) != 2 {
		t.Fatalf("audited %d of 2 schemes: %+v", len(graph.Nodes), graph.Unreachable)
	}
	assertNoFindingRuleOnRoute(t, graph.Findings, "/", "taste.dark_bright_island", "the dark page was audited in light")
}

func TestLiveReadsButtonsColorsAndHiddenHeadings(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		text, trail := "#1c4a38", "fui-breadcrumbs--compact-mobile"
		button := `<button type="submit" class="fui-button fui-button--secondary">Mark done</button>`
		if r.URL.Path == "/faint" {
			text, trail = "color-mix(in oklab, #1c4a38 20%, white)", ""
			button = `<button type="submit" class="fui-button fui-button--primary">Mark done</button>`
		}
		fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta name="viewport" content="width=device-width"><style>
			body{margin:0;padding:24px;background:#fff;color:#111}
			button{min-width:120px;min-height:44px}
			.unseen{position:absolute;inline-size:1px;block-size:1px;overflow:hidden;clip-path:inset(50%%);white-space:nowrap}
			.sliver{inline-size:1px;block-size:24px;overflow:hidden;white-space:nowrap}
			.fui-breadcrumbs a{display:block;inline-size:120px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
			.tinted{display:inline-block;padding:16px;color:%s;background:color-mix(in oklab, #1c4a38 9%%, transparent)}
		</style></head><body><nav class="fui-breadcrumbs %s"><a href="/">Rotate the signing keys without signing anyone out</a></nav><main><h1>Sessions</h1>%s<h2 class="unseen">What was said that day</h2><h2 class="sliver">What was decided that day</h2><p>Pick a day.</p><a class="tinted" href="/">Monday the fourth</a></main></body></html>`, text, trail, strings.Repeat(button, 4))
	}))
	defer srv.Close()
	graph, err := uiaudit.Run(t.Context(), uiaudit.RunConfig{
		Introspection: uiaudit.IntrospectionOptions{BaseURL: srv.URL, Pages: []string{"/", "/faint"}},
		Viewports:     []uiaudit.ViewportSpec{{Name: "desktop", Width: 1280, Height: 900}, {Name: "mobile", Width: 390, Height: 844}},
		Schemes:       []string{"light"},
	})
	if err != nil {
		t.Fatal(err)
	}
	clipped := map[string]string{}
	for _, f := range graph.Findings {
		if f.Route == "/" && f.RuleID == uiaudit.RuleTextTruncationClip {
			clipped[f.Viewport], _, _ = strings.Cut(f.Summary, " ")
		}
	}
	// The narrow heading counts everywhere, the trail only where it is not meant to shorten, the unseen heading never.
	if clipped["desktop"] != "2" || clipped["mobile"] != "1" {
		t.Errorf("clipped texts = %v, want 2 on desktop and 1 on mobile", clipped)
	}
	assertHasFindingRule(t, graph.Findings, "/faint", uiaudit.RuleTextTruncationClip, "a clipped trail that is not meant to shorten")
	assertNoFindingRuleOnRoute(t, graph.Findings, "/", "taste.low_apca_contrast", "a 9% tint is not a solid background")
	assertNoFindingRuleOnRoute(t, graph.Findings, "/", "taste.cta_competition", "four secondary buttons are not competing primary ones")
	assertHasFindingRule(t, graph.Findings, "/faint", "taste.low_apca_contrast", "missed faint text written as color-mix()")
	assertHasFindingRule(t, graph.Findings, "/faint", "taste.cta_competition", "missed four primary buttons")
}

// signedInApp sends a signed-in visitor away from /login, as most apps do.
func signedInApp(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := r.Cookie("session")
		signedIn := err == nil
		w.Header().Set("Content-Type", "text/html")
		switch {
		case r.URL.Path == "/login" && r.Method == http.MethodPost:
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "1", Path: "/"})
			http.Redirect(w, r, "/", http.StatusSeeOther)
		case r.URL.Path == "/login" && signedIn:
			http.Redirect(w, r, "/", http.StatusFound)
		case r.URL.Path == "/login":
			fmt.Fprint(w, `<!doctype html><html lang="en"><body><main><form method="post" action="/login"><input name="email"><input name="password" type="password"><button type="submit">Sign in</button></form></main></body></html>`)
		default:
			fmt.Fprint(w, `<!doctype html><html lang="en"><body><main><h1>Home</h1><p>Welcome back.</p></main></body></html>`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestLiveRunSaysWhatItDidNotCheck(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}
	base := signedInApp(t)
	desktop := uiaudit.RunConfig{
		Viewports: []uiaudit.ViewportSpec{{Name: "desktop", Width: 1280, Height: 900}},
		Email:     "a@example.com", Password: "secret", // not-a-secret: a login for the test server
		DisableTaste: true, DisableS1: true,
		RuleSet: &uiaudit.RuleSetConfig{Rules: []uiaudit.DeclarativeRule{
			{ID: "team.admin", Kind: "defect", Routes: []string{"/admin/**"}, Selector: "h1", Assert: &uiaudit.CustomAssertions{MustExist: true}},
			{ID: "team.home", Kind: "defect", Routes: []string{"/**"}, Selector: "h1", Assert: &uiaudit.CustomAssertions{MustExist: true}},
		}},
	}
	for _, tc := range []struct {
		pages        []string
		fails        bool
		want, refuse string
	}{
		{[]string{"/login"}, true, "/login", "All checked pages passed"},
		{[]string{"/", "/login"}, false, "/login", "team.home"},
		{[]string{"/", "/login"}, false, "team.admin", "No page was checked"},
	} {
		cfg := desktop
		cfg.Introspection = uiaudit.IntrospectionOptions{BaseURL: base, Pages: tc.pages}
		g, err := uiaudit.Run(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		report := uiaudit.FormatReport(g)
		if g.HasBlockingFailures() != tc.fails || !strings.Contains(report, tc.want) || strings.Contains(report, tc.refuse) {
			t.Errorf("pages %v: fails=%t, want %t, with %q and without %q in:\n%s", tc.pages, g.HasBlockingFailures(), tc.fails, tc.want, tc.refuse, report)
		}
	}
}

func TestLiveSmoothScrollAndLazyImages(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}
	const doc = `<!doctype html><html lang="en"><head><meta name="viewport" content="width=device-width"><style>body{margin:0;font:16px sans-serif}%s</style></head><body>%s</body></html>`
	const sidebar = `<div style="display:flex"><aside class="sidebar" style="width:220px;height:600px;background:#eee"><nav><a href="/a">A</a><br><a href="/b">B</a><br><a href="/c">C</a></nav></aside><main style="flex:1"><h1>Title</h1><div style="height:4000px">x</div></main></div>`
	const farImage = `<main><h1>Title</h1><div style="height:9000px">x</div><img src="/%s" loading="lazy" alt="x" width="200" height="200"></main>`
	bodies := map[string]string{
		"/smooth":    fmt.Sprintf(doc, "html{scroll-behavior:smooth}", sidebar),
		"/lazy":      fmt.Sprintf(doc, "", fmt.Sprintf(farImage, "missing.png")),
		"/lazy-fine": fmt.Sprintf(doc, "", fmt.Sprintf(farImage, "fine.svg")),
		"/lazy-hung": fmt.Sprintf(doc, "", fmt.Sprintf(farImage, "hung.png")),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch body, ok := bodies[r.URL.Path]; {
		case ok:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, body)
		case r.URL.Path == "/fine.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg" width="40" height="40"><rect width="40" height="40"/></svg>`)
		case r.URL.Path == "/hung.png":
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	// Loading a lazy image must leave the page as the app wrote it, or a
	// team's own rule on the attribute reads what the audit changed.
	rules, err := uiaudit.ParseRuleSetYAML("test.yml", []byte("rules:\n  - id: team.lazy_below_fold\n    routes: [\"/lazy-fine\"]\n    selector: 'img[loading=\"lazy\"]'\n    assert:\n      must_exist: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	g, err := uiaudit.Run(context.Background(), uiaudit.RunConfig{
		Introspection: uiaudit.IntrospectionOptions{BaseURL: srv.URL, Pages: []string{"/smooth", "/lazy", "/lazy-fine", "/lazy-hung"}},
		Viewports:     []uiaudit.ViewportSpec{{Name: "desktop", Width: 1280, Height: 900}},
		RuleSet:       rules,
		DisableTaste:  true, DisableS1: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, f := range g.Findings {
		found[f.Route+" "+f.RuleID] = true
	}
	for want, present := range map[string]bool{
		"/smooth " + uiaudit.RuleSidebarScrollOut: true,
		"/lazy " + uiaudit.RuleBrokenMedia:        true,
		"/lazy-fine " + uiaudit.RuleBrokenMedia:   false,
		"/lazy-fine team.lazy_below_fold":         false,
	} {
		if found[want] != present {
			t.Errorf("%s reported=%t, want %t", want, found[want], present)
		}
	}
	hung := slices.ContainsFunc(g.AllNotChecked(), func(n uiaudit.NotChecked) bool {
		return n.Route == "/lazy-hung" && n.Check == "broken images"
	})
	if !hung {
		t.Errorf("an image that never finished loading is not listed as not checked: %+v", g.AllNotChecked())
	}
}

func TestTier0FocusClipDVHAndErrorRecovery(t *testing.T) {
	t.Parallel()
	snap := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/settings"},
		Viewport: uiaudit.ViewportSpec{Name: "mobile", Width: 390, Height: 844, Mobile: true},
		Scheme:   "light",
		Nodes: []uiaudit.LayoutNode{
			{Selector: "#save-btn", Tag: "button", Kind: "button", Rect: uiaudit.DOMRect{X: 0, Y: 40, Width: 80, Height: 44}},
			{Selector: "#drawer", Tag: "aside", Kind: "overlay", Rect: uiaudit.DOMRect{X: 0, Y: 0, Width: 300, Height: 844}},
			{Selector: "#submit-form", Tag: "button", Kind: "button", Rect: uiaudit.DOMRect{X: 16, Y: 120, Width: 100, Height: 44}},
		},
		Hierarchy: uiaudit.HierarchyMeasurement{
			FocusRingClipCount:      1,
			FirstFocusRingClipIdx:   0,
			DVHOverlayCount:         1,
			FirstDVHOverlayIdx:      1,
			ErrorRecoveryWedgeCount: 1,
			FirstErrorWedgeIdx:      2,
		},
	}
	_, mask := uiaudit.MaskLayoutSnapshot(snap)
	findings := uiaudit.EvaluateTier0InvariantsWithConfig(snap, mask, uiaudit.AuditThresholds{})
	got := map[string]bool{}
	for _, f := range findings {
		got[f.RuleID] = true
	}
	for _, want := range []string{
		uiaudit.RuleFocusRingClipped,
		uiaudit.RuleViewportDVHOverlay,
		uiaudit.RuleErrorRecoveryWedge,
	} {
		if !got[want] {
			t.Errorf("expected Tier-0 finding %s, got %+v", want, findings)
		}
		if !uiaudit.ValidRuleID(want) {
			t.Errorf("ValidRuleID(%q) = false", want)
		}
	}
}

func TestLiveFocusClipDVHAndErrorRecovery(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}
	const doc = `<!doctype html><html lang="en"><head><meta name="viewport" content="width=device-width"><style>body{margin:0;font:16px sans-serif}%s</style></head><body>%s</body></html>`
	bodies := map[string]string{
		"/broken": fmt.Sprintf(doc,
			`.clip{overflow-x:hidden;width:120px;padding:0}@layer gofastr-kit{@media (max-width: 768px){.drawer{position:fixed;inset:0;width:320px;height:100dvh;background:#eee}}}`,
			`<main><div class="clip"><button id="b" style="width:120px;height:44px">Save</button></div><aside class="drawer">Drawer</aside><form data-cui-rpc="/api/save" onsubmit="event.preventDefault();const btn=this.querySelector('button[type=submit]');btn.disabled=true;fetch('/api/save',{method:'POST'})"><input name="title" required><button id="go" type="submit" style="height:44px">Go</button></form></main>`),
		"/clean": fmt.Sprintf(doc,
			`.safe{overflow-x:hidden;width:140px;padding:0 8px}.drawer{position:fixed;inset:0;width:320px;height:100svh;background:#eee}@media (min-width: 1200px){.drawer{height:100dvh}}`,
			`<main><div class="safe"><button id="b" style="width:120px;height:44px">Save</button></div><aside class="drawer">Drawer</aside><form data-cui-rpc="/api/save" onsubmit="event.preventDefault();const btn=this.querySelector('button[type=submit]');btn.disabled=true;fetch('/api/save',{method:'POST'}).finally(()=>{btn.disabled=false})"><input name="title" required><button id="go" type="submit" style="height:44px">Go</button></form></main>`),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := bodies[r.URL.Path]; ok {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, body)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	g, err := uiaudit.Run(context.Background(), uiaudit.RunConfig{
		Introspection:  uiaudit.IntrospectionOptions{BaseURL: srv.URL, Pages: []string{"/broken", "/clean"}},
		Viewports:      []uiaudit.ViewportSpec{{Name: "mobile", Width: 390, Height: 844, Mobile: true}},
		ProbeMutations: true,
		DisableTaste:   true,
		DisableS1:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, f := range g.Findings {
		found[f.Route+" "+f.RuleID] = true
	}
	for key, want := range map[string]bool{
		"/broken " + uiaudit.RuleFocusRingClipped:   true,
		"/broken " + uiaudit.RuleViewportDVHOverlay: true,
		"/broken " + uiaudit.RuleErrorRecoveryWedge: true,
		"/clean " + uiaudit.RuleFocusRingClipped:    false,
		"/clean " + uiaudit.RuleViewportDVHOverlay:  false,
		"/clean " + uiaudit.RuleErrorRecoveryWedge:  false,
	} {
		if found[key] != want {
			t.Errorf("%s reported=%t, want %t (findings=%+v)", key, found[key], want, g.Findings)
		}
	}
}
