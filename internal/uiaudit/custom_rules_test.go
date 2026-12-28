package uiaudit_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/browserpath"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

func TestParseRuleSetYAMLValidAndStrictRejection(t *testing.T) {
	valid := `
ui_audit:
  thresholds:
    table_clip_min_viewport_px: 768
    max_controls_fold_ratio: 0.35
  rules:
    - id: custom.hero_cta_limit
      routes: ["/"]
      viewports: [desktop, mobile]
      selector: ".hero .cta"
      severity: medium
      assert:
        max_count: 2
      fix: "Keep at most 2 hero CTAs."
    - id: custom.card_title_lines
      kind: taste
      routes: ["/catalog/*"]
      selector: ".card h3"
      severity: low
      assert:
        max_lines: 2
    - id: custom.pricing_emphasis
      kind: taste
      prompt: "Check whether the recommended pricing tier visually stands out."
`
	rs, err := uiaudit.ParseRuleSetYAML("rules.yml", []byte(valid))
	if err != nil {
		t.Fatalf("ParseRuleSetYAML valid: %v", err)
	}
	if rs.Thresholds.TableClipMinViewportPx != 768 {
		t.Fatalf("TableClipMinViewportPx = %d, want 768", rs.Thresholds.TableClipMinViewportPx)
	}
	if len(rs.Rules) != 3 {
		t.Fatalf("len(Rules) = %d, want 3", len(rs.Rules))
	}
	if rs.Rules[0].IsAdvisory() {
		t.Error("defect rule should be blocking by default")
	}
	if !rs.Rules[1].IsAdvisory() {
		t.Error("taste rule should be advisory (non-blocking) by default")
	}

	badCases := map[string]string{
		"unknown top key":   "bogus: true\n",
		"unknown rule key":  "rules:\n  - id: custom.a\n    selector: .x\n    nope: 1\n    assert:\n      must_exist: true\n",
		"bad rule id":       "rules:\n  - id: Bad_ID\n    selector: .x\n    assert:\n      must_exist: true\n",
		"duplicate id":      "rules:\n  - id: custom.dup\n    selector: .x\n    assert:\n      must_exist: true\n  - id: custom.dup\n    selector: .y\n    assert:\n      must_exist: true\n",
		"missing selector":  "rules:\n  - id: custom.nosel\n    assert:\n      must_exist: true\n",
		"empty rule":        "rules:\n  - id: custom.empty\n",
		"must_exist+forbid": "rules:\n  - id: custom.both\n    selector: .x\n    assert:\n      must_exist: true\n      forbid: true\n",
		"bad viewport":      "rules:\n  - id: custom.vp\n    viewports: [watch]\n    selector: .x\n    assert:\n      must_exist: true\n",
		"bad threshold":     "thresholds:\n  table_clip_min_viewport_px: 100\n",
		"min greater max":   "rules:\n  - id: custom.range\n    selector: .x\n    assert:\n      min_count: 5\n      max_count: 2\n",
	}
	for name, body := range badCases {
		t.Run(name, func(t *testing.T) {
			if _, err := uiaudit.ParseRuleSetYAML("bad.yml", []byte(body)); err == nil {
				t.Errorf("expected error for %s, got nil", name)
			}
		})
	}
}

func TestLoadRuleSetFromProjectSettings(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	settingsYAML := `version: 1

ui_audit:
  thresholds:
    table_clip_min_viewport_px: 768
  rules:
    - id: custom.brand_cta
      routes: ["/"]
      selector: ".cta"
      assert:
        must_exist: true
`
	if err := os.WriteFile(filepath.Join(dir, "gofastr.settings.yml"), []byte(settingsYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	rs, src, err := uiaudit.LoadRuleSetFromProject(dir)
	if err != nil {
		t.Fatalf("LoadRuleSetFromProject: %v", err)
	}
	if rs == nil || len(rs.Rules) != 1 || rs.Rules[0].ID != "custom.brand_cta" {
		t.Fatalf("unexpected rule set: %+v (src=%q)", rs, src)
	}
	if rs.Thresholds.TableClipMinViewportPx != 768 {
		t.Fatalf("thresholds not decoded: %+v", rs.Thresholds)
	}
}

func TestLiveCustomRulesDeclarativeProgrammaticThresholdsAndAdvisory(t *testing.T) {
	if _, ok := browserpath.Find(); !ok {
		t.Skip("no Chrome/Chromium binary installed")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
			body{margin:0;padding:16px;font-family:sans-serif}
			.hero-ctas{display:flex;gap:8px}
			.hero-cta{display:inline-flex;align-items:center;padding:10px 14px;min-height:44px}
			.cards{display:grid;grid-template-columns:repeat(2,260px);gap:16px;margin-top:20px}
			.card{border:1px solid #ddd;padding:12px}
			.card h3{margin:0 0 8px;font-size:16px;line-height:20px}
			.card .thumb{height:80px;background:#334155}
			.table-wrap{width:100%;overflow-x:auto;margin-top:24px}
			table{width:980px;border-collapse:collapse}
			td,th{padding:8px 16px;border-bottom:1px solid #ddd;white-space:nowrap}
		</style></head><body><main>
			<div class="hero-ctas">
				<a class="hero-cta" href="/a">Start</a>
				<a class="hero-cta" href="/b">Docs</a>
				<a class="hero-cta" href="/c">Pricing</a>
			</div>
			<div class="cards">
				<article class="card">
					<h3>This is an intentionally verbose multi-line card title that wraps onto three full lines</h3>
					<div class="thumb"></div>
				</article>
				<article class="card">
					<h3>Short</h3>
					<div class="thumb"></div>
				</article>
			</div>
			<div class="table-wrap"><table>
				<thead><tr><th>Col1</th><th>Col2</th><th>Col3</th><th>Col4</th><th>Action</th></tr></thead>
				<tbody><tr><td>Alpha</td><td>Beta</td><td>Gamma</td><td>Delta</td><td><button type="button">Inspect</button></td></tr></tbody>
			</table></div>
		</main></body></html>`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	rulesYAML := `
ui_audit:
  thresholds:
    table_clip_min_viewport_px: 768
  rules:
    - id: custom.hero_cta_limit
      routes: ["/"]
      selector: ".hero-cta"
      severity: medium
      assert:
        max_count: 2
      fix: "Keep at most 2 hero CTAs."
    - id: custom.card_title_lines
      kind: taste
      routes: ["/"]
      selector: ".card h3"
      severity: low
      assert:
        max_lines: 2
    - id: custom.thumb_alignment
      kind: taste
      routes: ["/"]
      selector: ".card .thumb"
      severity: low
      assert:
        aligned_top_delta_px: 8
    - id: custom.offline_prompt
      kind: taste
      prompt: "Check visual harmony."
`
	rs, err := uiaudit.ParseRuleSetYAML("test.yml", []byte(rulesYAML))
	if err != nil {
		t.Fatalf("ParseRuleSetYAML: %v", err)
	}

	progRule := uiaudit.CustomRuleFunc("custom.go_hook", func(snap *uiaudit.PageSnapshot, mask *uiaudit.NodeMask) []uiaudit.AuditFinding {
		return []uiaudit.AuditFinding{{
			RuleID:   "custom.go_hook",
			Kind:     "taste",
			Advisory: true,
			Severity: uiaudit.SeverityLow,
			Summary:  "Programmatic Go hook executed",
			Evidence: "captured nodes=" + string(rune('0'+min(9, len(snap.Nodes)))),
			FixHint:  "Informational only",
		}}
	})

	graph, err := uiaudit.Run(context.Background(), uiaudit.RunConfig{
		Introspection: uiaudit.IntrospectionOptions{
			BaseURL: srv.URL,
			Pages:   []string{"/"},
		},
		Viewports: []uiaudit.ViewportSpec{
			{Name: "tablet", Width: 768, Height: 1024, Mobile: true},
		},
		Schemes:     []string{"light"},
		RuleSet:     rs,
		CustomRules: []uiaudit.CustomRule{progRule},
	})
	if err != nil {
		t.Fatalf("uiaudit.Run: %v", err)
	}

	found := map[string]uiaudit.AuditFinding{}
	for _, f := range graph.Findings {
		found[f.RuleID] = f
	}
	for _, want := range []string{
		"custom.hero_cta_limit",
		"custom.card_title_lines",
		"custom.thumb_alignment",
		"custom.go_hook",
		uiaudit.RuleDesktopTableClip, // fired at 768px because table_clip_min_viewport_px: 768!
	} {
		if _, ok := found[want]; !ok {
			t.Errorf("missing expected finding %q; got=%+v", want, graph.Findings)
		}
	}
	if !found["custom.card_title_lines"].Advisory {
		t.Error("expected custom.card_title_lines (kind=taste) to be advisory")
	}
	if found["custom.hero_cta_limit"].Advisory {
		t.Error("expected custom.hero_cta_limit (kind=defect) to be blocking")
	}
	report := uiaudit.FormatReport(graph)
	if !strings.Contains(report, "[LOW|ADVISORY] custom.card_title_lines") {
		t.Errorf("report missing advisory tag:\n%s", report)
	}

	// Verify advisory-only rules do NOT fail HasBlockingFailures().
	advisoryOnly := &uiaudit.AuditGraph{
		Nodes:    graph.Nodes,
		Findings: []uiaudit.AuditFinding{found["custom.card_title_lines"]},
	}
	if advisoryOnly.HasBlockingFailures() {
		t.Fatal("advisory-only findings must not trigger HasBlockingFailures()")
	}

	// Verify baseline waiver works on custom rule findings.
	basePath := filepath.Join(t.TempDir(), "baseline.json")
	if err := uiaudit.SaveBaseline(basePath, graph); err != nil {
		t.Fatalf("SaveBaseline: %v", err)
	}
	b, err := uiaudit.LoadBaseline(basePath)
	if err != nil {
		t.Fatalf("LoadBaseline: %v", err)
	}
	if waived := uiaudit.ApplyBaseline(graph, b); waived == 0 {
		t.Fatal("expected custom findings to be waived by baseline")
	}
	if graph.HasBlockingFailures() {
		t.Fatal("expected 0 blocking failures after applying baseline")
	}
}

func TestCustomPromptRuleWithBYOLLMAndHallucinationRejection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": "ISSUE:\nrule=custom.cta_clarity node=$NODE0 severity=low reason=Primary button blends into card background",
				},
			}},
		})
	}))
	defer srv.Close()

	rs, err := uiaudit.ParseRuleSetYAML("p.yml", []byte(`
rules:
  - id: custom.cta_clarity
    kind: taste
    severity: low
    prompt: "Flag if primary CTA blends into the background."
`))
	if err != nil {
		t.Fatal(err)
	}
	snap := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: "/pricing", PageKind: "custom"},
		Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
		Scheme:   "light",
		Nodes: []uiaudit.LayoutNode{
			{Selector: "button.buy", Tag: "button", Kind: "button", Rect: uiaudit.DOMRect{X: 20, Y: 100, Width: 120, Height: 44}},
		},
	}

	// 1. Offline: cleanly skipped with zero findings.
	offlineNode := uiaudit.EvaluateSnapshot(context.Background(), snap, nil, uiaudit.RunConfig{
		RuleSet:   rs,
		DisableS1: true,
	})
	if len(offlineNode.Findings) != 0 {
		t.Fatalf("expected 0 findings offline, got %+v", offlineNode.Findings)
	}

	// 2. With BYO-LLM: grounded to $NODE0 -> button.buy, advisory=true.
	byo := uiaudit.NewBYOLLMAuditor(uiaudit.LLMConfig{
		Endpoint: srv.URL,
		Model:    "test-llm",
		Provider: "openai",
	})
	onlineNode := uiaudit.EvaluateSnapshot(context.Background(), snap, nil, uiaudit.RunConfig{
		RuleSet:   rs,
		DisableS1: true,
		BYOLLM:    byo,
	})
	if len(onlineNode.Findings) != 1 {
		t.Fatalf("expected 1 custom prompt finding, got %+v", onlineNode.Findings)
	}
	f := onlineNode.Findings[0]
	if f.RuleID != "custom.cta_clarity" || f.Selector != "button.buy" || !f.Advisory {
		t.Fatalf("unexpected custom prompt finding: %+v", f)
	}

	// 3. Reject bare ISSUE:, mismatched rule=, unrecognized output, and trailing conflict after PASS:.
	badOutputs := []string{
		"ISSUE:",
		"ISSUE:\nrule=custom.other_rule node=$NODE0 severity=low reason=wrong rule",
		"I think this looks fine",
		"PASS: looks good\nISSUE:\nrule=custom.cta_clarity node=$NODE0 severity=low reason=conflict",
	}
	for _, bad := range badOutputs {
		badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{"message": map[string]any{"content": bad}}},
			})
		}))
		badBYO := uiaudit.NewBYOLLMAuditor(uiaudit.LLMConfig{Endpoint: badSrv.URL, Model: "test-llm", Provider: "openai"})
		badNode := uiaudit.EvaluateSnapshot(context.Background(), snap, nil, uiaudit.RunConfig{
			RuleSet:   rs,
			DisableS1: true,
			BYOLLM:    badBYO,
		})
		badSrv.Close()
		if len(badNode.Findings) != 0 {
			t.Fatalf("expected 0 findings for malformed output %q, got %+v", bad, badNode.Findings)
		}
		if len(badNode.Traces) == 0 || badNode.Traces[len(badNode.Traces)-1].Decision != "REJECTED" {
			t.Fatalf("expected REJECTED trace for %q, got %+v", bad, badNode.Traces)
		}
	}
}

func TestDefaultAuditThresholds(t *testing.T) {
	hasRule := func(findings []uiaudit.AuditFinding, ruleID string) bool {
		for _, f := range findings {
			if f.RuleID == ruleID {
				return true
			}
		}
		return false
	}

	tableSnap := func(width int) *uiaudit.PageSnapshot {
		return &uiaudit.PageSnapshot{
			Context:  uiaudit.PageContext{Path: "/orders", PageKind: "list"},
			Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: width, Height: 900},
			Scheme:   "light",
			Nodes: []uiaudit.LayoutNode{
				{Selector: "table.orders", Tag: "table", Kind: "table", Rect: uiaudit.DOMRect{X: 16, Y: 120, Width: 960, Height: 300}},
			},
			Hierarchy: uiaudit.HierarchyMeasurement{
				DesktopTableClipPx:   64,
				DesktopTableClipActs: true,
				DesktopTableClipIdx:  0,
			},
		}
	}
	eval := func(snap *uiaudit.PageSnapshot) []uiaudit.AuditFinding {
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		return uiaudit.EvaluateTier0Invariants(snap, mask)
	}
	for _, w := range []int{768, 1023} {
		if got := eval(tableSnap(w)); hasRule(got, uiaudit.RuleDesktopTableClip) {
			t.Fatalf("width=%d should not trigger %s under default 1024px threshold; got=%+v", w, uiaudit.RuleDesktopTableClip, got)
		}
	}
	if got := eval(tableSnap(1024)); !hasRule(got, uiaudit.RuleDesktopTableClip) {
		t.Fatalf("width=1024 should trigger %s under default 1024px threshold; got=%+v", uiaudit.RuleDesktopTableClip, got)
	}

	foldSnap := func(ratio float64) *uiaudit.PageSnapshot {
		return &uiaudit.PageSnapshot{
			Context:  uiaudit.PageContext{Path: "/orders", PageKind: "list"},
			Viewport: uiaudit.ViewportSpec{Name: "desktop", Width: 1280, Height: 900},
			Scheme:   "light",
			Nodes: []uiaudit.LayoutNode{
				{Selector: "form.filters", Tag: "form", Kind: "form", Rect: uiaudit.DOMRect{X: 16, Y: 80, Width: 1200, Height: 380}},
			},
			Hierarchy: uiaudit.HierarchyMeasurement{
				HasDataDisplay:     true,
				ControlBandsAbove:  3,
				ControlsFoldRatio:  ratio,
				ControlsHeightPx:   ratio * 900,
				ViewportHeight:     900,
				PrimaryContentTop:  ratio*900 + 40,
				FilterContainerIdx: 0,
			},
		}
	}
	if got := eval(foldSnap(0.41)); hasRule(got, uiaudit.RuleFilterChromeBloat) {
		t.Fatalf("controls_fold_ratio=0.41 should not trigger %s under default 0.42 threshold; got=%+v", uiaudit.RuleFilterChromeBloat, got)
	}
	if got := eval(foldSnap(0.42)); !hasRule(got, uiaudit.RuleFilterChromeBloat) {
		t.Fatalf("controls_fold_ratio=0.42 should trigger %s under default 0.42 threshold; got=%+v", uiaudit.RuleFilterChromeBloat, got)
	}
}

func checkCustomPromptPayload(t *testing.T, r *http.Request) {
	t.Helper()
	var req json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		t.Error(err)
		return
	}
	body := string(req)
	for _, bad := range []string{"PROBE:", "ESCALATE:", "horizontal_overflow", "audit-output-v1"} {
		if strings.Contains(body, bad) {
			t.Errorf("custom request included %q", bad)
		}
	}
	for _, want := range []string{"rule=custom.clarity", "PASS:", "ISSUE:", "$NODE0", "Check clarity", "image/png"} {
		if !strings.Contains(body, want) {
			t.Errorf("custom request missing %q", want)
		}
	}
}

func TestCustomPromptProviderInstructions(t *testing.T) {
	for _, provider := range []string{"openai", "anthropic"} {
		t.Run(provider, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				checkCustomPromptPayload(t, r)
				const reply = "ISSUE: rule=custom.clarity node=$NODE0 severity=low reason=unclear"
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []any{map[string]any{"message": map[string]string{"content": reply}}},
					"content": []any{map[string]string{"type": "text", "text": reply}},
				})
			}))
			defer srv.Close()
			cfg := uiaudit.LLMConfig{Provider: provider, Endpoint: srv.URL, Model: "mock", IncludeImage: true}
			rs := &uiaudit.RuleSetConfig{Rules: []uiaudit.DeclarativeRule{{ID: "custom.clarity", Prompt: "Check clarity", Severity: "low"}}}
			snap := &uiaudit.PageSnapshot{Context: uiaudit.PageContext{Path: "/"}, Nodes: []uiaudit.LayoutNode{{Kind: "button", Tag: "button", Selector: "button.buy"}}, ScreenshotPNG: []byte("fixture")}
			n := uiaudit.EvaluateSnapshot(context.Background(), snap, nil, uiaudit.RunConfig{RuleSet: rs, DisableS1: true, DisableTaste: true, BYOLLM: uiaudit.NewBYOLLMAuditor(cfg)})
			if len(n.Findings) != 1 || n.Findings[0].Selector != "button.buy" {
				t.Fatalf("unexpected findings: %+v", n.Findings)
			}
		})
	}
}

type layoutOnlyProvider struct{ prompt string }

func (p *layoutOnlyProvider) AuditLayout(_ context.Context, prompt string, _ *uiaudit.PageSnapshot) (uiaudit.NeuralAuditResult, error) {
	p.prompt = prompt
	return uiaudit.NeuralAuditResult{RawText: "ISSUE: rule=custom.clarity node=none severity=low reason=unclear"}, nil
}

func TestCustomPromptLayoutOnlyProvider(t *testing.T) {
	provider := &layoutOnlyProvider{}
	rs := &uiaudit.RuleSetConfig{Rules: []uiaudit.DeclarativeRule{{ID: "custom.clarity", Prompt: "Check clarity", Severity: "low"}}}
	node := uiaudit.EvaluateSnapshot(context.Background(), &uiaudit.PageSnapshot{}, nil, uiaudit.RunConfig{
		RuleSet: rs, DisableS1: true, DisableTaste: true, BYOLLM: provider,
	})
	if !strings.Contains(provider.prompt, "rule=custom.clarity") || !strings.Contains(provider.prompt, "Check clarity") || len(node.Findings) != 1 {
		t.Fatalf("provider got %q, findings %+v", provider.prompt, node.Findings)
	}
}
