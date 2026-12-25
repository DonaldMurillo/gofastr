// Command auditdatagen generates verified synthetic (audit-prompt-v1 -> audit-output-v1)
// ChatML training and validation datasets for GoFastr's local S1 UI auditor using Go's
// single-source-of-truth prompt formatter, with automatic benchmark leakage exclusion.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type trainRow struct {
	Category string        `json:"category"`
	Messages []chatMessage `json:"messages"`
}

type goldCase struct {
	ID       string                `json:"id"`
	Category string                `json:"category"`
	Snapshot *uiaudit.PageSnapshot `json:"snapshot"`
	Expected string                `json:"expected"`
}

func main() {
	outDir := flag.String("out-dir", "ml/audit/data", "output directory for train.jsonl and val.jsonl")
	goldPath := flag.String("gold", "ml/audit/benchmark.jsonl", "gold benchmark JSONL path for leakage exclusion")
	nTrain := flag.Int("train", 20000, "number of training examples")
	nVal := flag.Int("val", 1500, "number of validation examples")
	seed := flag.Int64("seed", 42, "deterministic RNG seed")
	writeGold := flag.Bool("write-gold", false, "also regenerate the curated gold benchmark file at -gold")
	flag.Parse()

	if *writeGold {
		if err := generateGoldBenchmark(*goldPath); err != nil {
			fmt.Fprintf(os.Stderr, "write gold benchmark: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Wrote curated gold benchmark to %s\n", *goldPath)
	}

	blocked := loadGoldPromptHashes(*goldPath)
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "mkdir %s: %v\n", *outDir, err)
		os.Exit(1)
	}

	rng := rand.New(rand.NewSource(*seed))
	trainRows := generateDataset(rng, *nTrain, blocked)
	valRows := generateDataset(rng, *nVal, blocked)

	if err := writeJSONL(filepath.Join(*outDir, "train.jsonl"), trainRows); err != nil {
		fmt.Fprintf(os.Stderr, "write train.jsonl: %v\n", err)
		os.Exit(1)
	}
	if err := writeJSONL(filepath.Join(*outDir, "val.jsonl"), valRows); err != nil {
		fmt.Fprintf(os.Stderr, "write val.jsonl: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Generated %d train and %d val verified rows in %s (excluded %d gold prompt hashes)\n",
		len(trainRows), len(valRows), *outDir, len(blocked))
}

func promptHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func loadGoldPromptHashes(path string) map[string]bool {
	out := map[string]bool{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var gc goldCase
		if err := json.Unmarshal([]byte(line), &gc); err == nil && gc.Snapshot != nil {
			out[promptHash(uiaudit.FormatAuditPrompt(gc.Snapshot))] = true
		}
	}
	return out
}

func generateDataset(rng *rand.Rand, count int, blocked map[string]bool) []trainRow {
	categories := []string{
		"clean_dashboard",
		"clean_entity_list",
		"clean_form",
		"clean_inner_scroll",
		"clean_zero_bounce_form",
		"clean_post_form_with_list",
		"horizontal_overflow",
		"filter_chrome_bloat",
		"broken_hierarchy",
		"layout_shift_feedback",
		"sidebar_scroll_out",
		"orphan_control_wrap",
		"ios_input_zoom",
		"touch_target_small",
		"crushed_text_column",
		"element_occlusion",
		"squeezed_input_control",
		"desktop_table_clip",
		"text_truncation_clip",
		"borderline_escalate",
	}

	perCat := max(1, count/len(categories))
	rows := make([]trainRow, 0, count)
	seen := map[string]bool{}

	for _, cat := range categories {
		got := 0
		attempts := 0
		maxAttempts := perCat * 12
		for got < perCat && attempts < maxAttempts {
			attempts++
			snap, expected := synthesizeCase(rng, cat)
			prompt, mask := uiaudit.MaskLayoutSnapshot(snap)
			h := promptHash(prompt)
			if blocked[h] || seen[h] {
				continue
			}
			// Hard verification gate: every generated training label MUST parse and pass Go's real verifier.
			parsed, err := uiaudit.ParseAuditOutput(expected)
			if err != nil {
				continue
			}
			if _, err := uiaudit.VerifyParsedOutput(parsed, snap, mask, uiaudit.StageNeuralGGUF, 0.95); err != nil {
				continue
			}
			seen[h] = true
			rows = append(rows, trainRow{
				Category: cat,
				Messages: []chatMessage{
					{Role: "system", Content: uiaudit.SystemPrompt},
					{Role: "user", Content: prompt},
					{Role: "assistant", Content: expected},
				},
			})
			got++
		}
	}
	rng.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	return rows
}

// addNoiseNodes appends 1-3 realistic benign header/nav/button/card nodes with randomized
// coordinates so every category generates thousands of distinct, realistic layout snapshots
// while preserving the target invariant and shifting $NODEk slot numbers realistically.
func addNoiseNodes(rng *rand.Rand, snap *uiaudit.PageSnapshot) {
	w := float64(snap.Viewport.Width)
	hdrH := snap.Hierarchy.HeaderHeight
	if hdrH <= 0 {
		hdrH = 56
	}
	snap.Nodes = append(snap.Nodes, uiaudit.LayoutNode{
		Selector: "header.app-bar",
		Tag:      "header",
		Kind:     "header",
		Position: "sticky",
		Rect:     uiaudit.DOMRect{X: 0, Y: 0, Width: w, Height: hdrH},
	})
	extra := 1 + rng.Intn(3)
	for i := range extra {
		y := hdrH + 420 + float64(i*72+rng.Intn(240))
		x := float64(12 + rng.Intn(40))
		bw := float64(84 + rng.Intn(160))
		if x+bw > w-8 {
			bw = math.Max(48, w-x-12)
		}
		switch rng.Intn(3) {
		case 0:
			snap.Nodes = append(snap.Nodes, uiaudit.LayoutNode{
				Selector: fmt.Sprintf("button.action-%d", i+1),
				Tag:      "button",
				Kind:     "button",
				Rect:     uiaudit.DOMRect{X: x, Y: y, Width: bw, Height: float64(40 + rng.Intn(12))},
			})
		case 1:
			snap.Nodes = append(snap.Nodes, uiaudit.LayoutNode{
				Selector: fmt.Sprintf("section.panel-%d", i+1),
				Tag:      "section",
				Kind:     "card",
				Rect:     uiaudit.DOMRect{X: x, Y: y, Width: math.Max(140, w-2*x), Height: float64(90 + rng.Intn(160))},
			})
		default:
			snap.Nodes = append(snap.Nodes, uiaudit.LayoutNode{
				Selector: fmt.Sprintf("nav.crumb-%d", i+1),
				Tag:      "nav",
				Kind:     "nav",
				Rect:     uiaudit.DOMRect{X: x, Y: hdrH + float64(4+rng.Intn(16)), Width: math.Max(120, w-2*x), Height: float64(28 + rng.Intn(12))},
			})
		}
	}
}

func synthesizeCase(rng *rand.Rand, cat string) (*uiaudit.PageSnapshot, string) {
	viewports := uiaudit.DefaultViewports()
	vp := viewports[rng.Intn(len(viewports))]
	scheme := "light"
	if rng.Intn(2) == 1 {
		scheme = "dark"
	}
	routes := []string{"/dashboard", "/orders", "/invoices", "/customers", "/tickets", "/settings", "/users", "/reports", "/projects"}
	route := routes[rng.Intn(len(routes))]
	hdrH := float64(48 + rng.Intn(28))
	pad := float64(12 + rng.Intn(20))

	snap := &uiaudit.PageSnapshot{
		Context:  uiaudit.PageContext{Path: route, PageKind: "entity_list", EntityName: "item"},
		Viewport: vp,
		Scheme:   scheme,
		Overflow: uiaudit.OverflowMeasurement{
			DocScrollWidth: float64(vp.Width),
			DocClientWidth: float64(vp.Width),
			OffenderIdx:    -1,
		},
		Sidebar: uiaudit.SidebarMeasurement{NodeIdx: -1},
		Hierarchy: uiaudit.HierarchyMeasurement{
			ViewportHeight:        float64(vp.Height),
			HeaderHeight:          hdrH,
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

	switch cat {
	case "clean_dashboard":
		vp = viewports[0] // desktop
		snap.Viewport = vp
		snap.Context.PageKind = "dashboard"
		snap.Hierarchy.ViewportHeight = float64(vp.Height)
		sbW := float64(200 + rng.Intn(80))
		ctrlH := float64(40 + rng.Intn(24))
		tblY := hdrH + ctrlH + float64(16+rng.Intn(32))
		scrollDy := float64(450 + rng.Intn(350))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "aside.sidebar", Tag: "aside", Kind: "sidebar", Position: "sticky", Rect: uiaudit.DOMRect{X: 0, Y: 0, Width: sbW, Height: float64(vp.Height)}},
			{Selector: "div.toolbar", Tag: "div", Kind: "filter", Rect: uiaudit.DOMRect{X: sbW + pad, Y: hdrH + 12, Width: float64(vp.Width) - sbW - 2*pad, Height: ctrlH}},
			{Selector: "table.data", Tag: "table", Kind: "table", Rect: uiaudit.DOMRect{X: sbW + pad, Y: tblY, Width: float64(vp.Width) - sbW - 2*pad, Height: float64(360 + rng.Intn(260))}},
		}
		addNoiseNodes(rng, snap)
		snap.Sidebar = uiaudit.SidebarMeasurement{
			Present: true, NodeIdx: 0, Selector: "aside.sidebar", Position: "sticky",
			ScrollDeltaY: scrollDy, InitialTop: 0, AfterScrollTop: 0, VisibleRatioAfter: 1.0, ScrolledOutOfView: false,
		}
		snap.Hierarchy.ControlBandsAbove = 1
		snap.Hierarchy.ControlsHeightPx = ctrlH
		snap.Hierarchy.ControlsFoldRatio = ctrlH / float64(vp.Height)
		snap.Hierarchy.PrimaryContentTop = tblY
		snap.Hierarchy.PrimaryContentIdx = 2
		snap.Hierarchy.FilterContainerIdx = 1
		snap.Hierarchy.SearchControlCount = 1
		snap.Hierarchy.HasDataDisplay = true
		return snap, "PASS: sticky dashboard sidebar and compact single-row toolbar keep primary data above the fold"

	case "clean_entity_list":
		ctrlH := float64(40 + rng.Intn(44))
		tblY := hdrH + ctrlH + float64(16+rng.Intn(28))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "form.toolbar", Tag: "form", Kind: "filter", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 10, Width: float64(vp.Width) - 2*pad, Height: ctrlH}},
			{Selector: "table", Tag: "table", Kind: "table", Rect: uiaudit.DOMRect{X: pad, Y: tblY, Width: float64(vp.Width) - 2*pad, Height: float64(300 + rng.Intn(240))}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.ControlBandsAbove = 1
		snap.Hierarchy.ControlsHeightPx = ctrlH
		snap.Hierarchy.ControlsFoldRatio = ctrlH / float64(vp.Height)
		snap.Hierarchy.PrimaryContentTop = tblY
		snap.Hierarchy.PrimaryContentIdx = 1
		snap.Hierarchy.FilterContainerIdx = 0
		snap.Hierarchy.SearchControlCount = 1
		snap.Hierarchy.HasDataDisplay = true
		return snap, "PASS: clean single-row toolbar with no overflow or layout shift"

	case "clean_form":
		snap.Context.Path = "/settings"
		snap.Context.PageKind = "form"
		snap.Context.EntityName = ""
		ctrlH := float64(200 + rng.Intn(200))
		inpW := math.Min(float64(vp.Width)-2*pad, float64(240+rng.Intn(220)))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "main", Tag: "main", Kind: "main", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 12, Width: float64(vp.Width) - 2*pad, Height: float64(500 + rng.Intn(200))}},
			{Selector: "form#settings", Tag: "form", Kind: "form", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 36, Width: float64(vp.Width) - 2*pad, Height: ctrlH}},
			{Selector: "input[name=email]", Tag: "input", Kind: "input", FontSize: 16, Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 56, Width: inpW, Height: 44}},
			{Selector: "button[type=submit]", Tag: "button", Kind: "button", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 120 + float64(rng.Intn(80)), Width: float64(100 + rng.Intn(80)), Height: 44}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.ControlBandsAbove = 2 + rng.Intn(3)
		snap.Hierarchy.ControlsHeightPx = ctrlH
		snap.Hierarchy.ControlsFoldRatio = ctrlH / float64(vp.Height)
		snap.Hierarchy.FormControlCount = 1
		snap.Hierarchy.HasDataDisplay = false
		return snap, "PASS: dedicated form screen with intentional vertical field stack and zero shift"

	case "clean_inner_scroll":
		snap.Context.PageKind = "entity_list"
		if vp.Width >= 1024 {
			vp = viewports[1]
			snap.Viewport = vp
			snap.Hierarchy.ViewportHeight = float64(vp.Height)
		}
		extraW := float64(120 + rng.Intn(360))
		tblY := hdrH + float64(16+rng.Intn(40))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "div.scroll-wrap", Tag: "div", Kind: "main", OverflowX: "auto", Rect: uiaudit.DOMRect{X: 0, Y: tblY, Width: float64(vp.Width), Height: float64(320 + rng.Intn(180))}},
			{Selector: "table.wide", Tag: "table", Kind: "table", InScrollStrip: true, ScrollWidth: float64(vp.Width) + extraW, ClientWidth: float64(vp.Width), Rect: uiaudit.DOMRect{X: 0, Y: tblY + 8, Width: float64(vp.Width) + extraW, Height: float64(300 + rng.Intn(160))}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.PrimaryContentIdx = 1
		snap.Hierarchy.PrimaryContentTop = tblY + 8
		snap.Hierarchy.HasDataDisplay = true
		return snap, "PASS: wide table is contained inside an explicit horizontal scroll strip without overflowing document"

	case "clean_zero_bounce_form":
		snap.Context.PageKind = "form"
		formH := float64(200 + rng.Intn(180))
		formW := math.Min(float64(vp.Width)-2*pad, float64(280+rng.Intn(200)))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "form#login", Tag: "form", Kind: "form", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 24, Width: formW, Height: formH}},
			{Selector: "button[type=submit]", Tag: "button", Kind: "button", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + formH - 20, Width: float64(100 + rng.Intn(80)), Height: 44}},
		}
		addNoiseNodes(rng, snap)
		snap.Shifts = []uiaudit.ShiftMeasurement{{
			ActionKind: "invalid_submit", TriggerSelector: "button[type=submit]", TriggerNodeIdx: 1,
			ShiftedSelector: "form#login", ShiftedNodeIdx: 0, CLSScore: 0.0, MaxShiftPx: float64(rng.Intn(3)), FeedbackAppeared: true,
		}}
		return snap, "PASS: validation feedback appeared inside reserved space with zero layout shift"

	case "clean_post_form_with_list":
		snap.Context.Path = "/jobs/new"
		snap.Context.PageKind = "form"
		snap.Context.EntityName = ""
		formH := float64(320 + rng.Intn(220))
		listY := hdrH + formH + float64(28+rng.Intn(40))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "form#create-job", Tag: "form", Kind: "form", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 20, Width: float64(vp.Width) - 2*pad, Height: formH}},
			{Selector: "ul.guidelines", Tag: "ul", Kind: "list", Rect: uiaudit.DOMRect{X: pad, Y: listY, Width: float64(vp.Width) - 2*pad, Height: float64(130 + rng.Intn(120))}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.ControlBandsAbove = 0
		snap.Hierarchy.ControlsHeightPx = 0
		snap.Hierarchy.ControlsFoldRatio = 0
		snap.Hierarchy.FormControlCount = 1
		snap.Hierarchy.HasDataDisplay = true
		snap.Hierarchy.PrimaryContentIdx = 1
		snap.Hierarchy.PrimaryContentTop = listY
		return snap, "PASS: dedicated creation form above helper guidelines list has zero filter bloat"

	case "horizontal_overflow":
		extra := float64(18 + rng.Intn(360))
		snap.Overflow = uiaudit.OverflowMeasurement{
			DocScrollWidth:  float64(vp.Width) + extra,
			DocClientWidth:  float64(vp.Width),
			OverflowPx:      extra,
			OffenderIdx:     0,
			OffenderSel:     "div.wide-widget",
			OffenderRightPx: float64(vp.Width) + extra,
		}
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "div.wide-widget", Tag: "div", Kind: "card", Rect: uiaudit.DOMRect{X: 0, Y: hdrH + float64(16+rng.Intn(60)), Width: float64(vp.Width) + extra, Height: float64(80 + rng.Intn(120))}},
		}
		addNoiseNodes(rng, snap)
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[0]
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=high reason=element overflows viewport horizontally by %.0fpx", uiaudit.RuleHorizontalOverflow, slot, extra)

	case "filter_chrome_bloat":
		bands := 3 + rng.Intn(4)
		fold := 0.42 + rng.Float64()*0.30
		ctrlH := math.Round(float64(vp.Height) * fold)
		primaryY := hdrH + ctrlH + float64(16+rng.Intn(24))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "div.filters", Tag: "div", Kind: "filter", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 12, Width: float64(vp.Width) - 2*pad, Height: ctrlH}},
			{Selector: "input[type=search]", Tag: "input", Kind: "search", FontSize: 16, Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 12, Width: float64(180 + rng.Intn(120)), Height: 44}},
			{Selector: "button.apply", Tag: "button", Kind: "button", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 80, Width: float64(100 + rng.Intn(60)), Height: 44}},
			{Selector: "table.records", Tag: "table", Kind: "table", Rect: uiaudit.DOMRect{X: pad, Y: primaryY, Width: float64(vp.Width) - 2*pad, Height: float64(260 + rng.Intn(180))}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.ControlBandsAbove = bands
		snap.Hierarchy.ControlsHeightPx = ctrlH
		snap.Hierarchy.ControlsFoldRatio = fold
		snap.Hierarchy.PrimaryContentTop = primaryY
		snap.Hierarchy.PrimaryContentIdx = 3
		snap.Hierarchy.FilterContainerIdx = 0
		snap.Hierarchy.SearchControlCount = 1
		snap.Hierarchy.FilterControlCount = bands - 1
		snap.Hierarchy.HasDataDisplay = true
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[0]
		sev := "medium"
		if fold >= 0.45 {
			sev = "high"
		}
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=%s reason=stacked search button and filter rows consume %.0f%% of viewport above table", uiaudit.RuleFilterChromeBloat, slot, sev, fold*100)

	case "broken_hierarchy":
		bands := 3
		fold := 0.30 + rng.Float64()*0.10
		ctrlH := math.Round(float64(vp.Height) * fold)
		primaryY := hdrH + ctrlH + float64(16+rng.Intn(24))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "div.controls", Tag: "div", Kind: "filter", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 12, Width: float64(vp.Width) - 2*pad, Height: ctrlH}},
			{Selector: "table", Tag: "table", Kind: "table", Rect: uiaudit.DOMRect{X: pad, Y: primaryY, Width: float64(vp.Width) - 2*pad, Height: float64(260 + rng.Intn(180))}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.ControlBandsAbove = bands
		snap.Hierarchy.ControlsHeightPx = ctrlH
		snap.Hierarchy.ControlsFoldRatio = fold
		snap.Hierarchy.PrimaryContentTop = primaryY
		snap.Hierarchy.PrimaryContentIdx = 1
		snap.Hierarchy.FilterContainerIdx = 0
		snap.Hierarchy.OrphanWrapCount = 1
		snap.Hierarchy.FirstOrphanIdx = 0
		snap.Hierarchy.HasDataDisplay = true
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[0]
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=medium reason=fragmented control hierarchy splits search and action rows above primary content", uiaudit.RuleBrokenHierarchy, slot)

	case "layout_shift_feedback":
		shiftPx := float64(16 + rng.Intn(120))
		cls := 0.05 + rng.Float64()*0.25
		snap.Context.PageKind = "form"
		formW := math.Min(float64(vp.Width)-2*pad, float64(280+rng.Intn(180)))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "form#checkout", Tag: "form", Kind: "form", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 24, Width: formW, Height: float64(220 + rng.Intn(120))}},
			{Selector: "button[type=submit]", Tag: "button", Kind: "button", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 260, Width: float64(110 + rng.Intn(70)), Height: 44}},
		}
		addNoiseNodes(rng, snap)
		snap.Shifts = []uiaudit.ShiftMeasurement{{
			ActionKind: "invalid_submit", TriggerSelector: "button[type=submit]", TriggerNodeIdx: 1,
			ShiftedSelector: "form#checkout", ShiftedNodeIdx: 0, CLSScore: cls, MaxShiftPx: shiftPx, FeedbackAppeared: true,
		}}
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[0]
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=high reason=validation banner pushes form down by %.0fpx", uiaudit.RuleLayoutShiftFeedback, slot, shiftPx)

	case "sidebar_scroll_out":
		vp = viewports[0]
		snap.Viewport = vp
		snap.Context.PageKind = "dashboard"
		snap.Hierarchy.ViewportHeight = float64(vp.Height)
		sbW := float64(200 + rng.Intn(80))
		sbH := float64(320 + rng.Intn(220))
		scrollDy := float64(450 + rng.Intn(350))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "aside.dash-nav", Tag: "aside", Kind: "sidebar", Position: "static", Rect: uiaudit.DOMRect{X: 0, Y: 0, Width: sbW, Height: sbH}},
			{Selector: "main", Tag: "main", Kind: "main", Rect: uiaudit.DOMRect{X: sbW, Y: 0, Width: float64(vp.Width) - sbW, Height: float64(1800 + rng.Intn(800))}},
		}
		addNoiseNodes(rng, snap)
		snap.Sidebar = uiaudit.SidebarMeasurement{
			Present: true, NodeIdx: 0, Selector: "aside.dash-nav", Position: "static",
			ScrollDeltaY: scrollDy, InitialTop: 0, AfterScrollTop: -scrollDy,
			VisibleRatioAfter: 0.0, ScrolledOutOfView: true,
		}
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[0]
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=high reason=static dashboard sidebar scrolls completely out of view", uiaudit.RuleSidebarScrollOut, slot)

	case "orphan_control_wrap":
		barW := float64(vp.Width) - 2*pad
		barY := hdrH + float64(12+rng.Intn(40))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "form.search", Tag: "form", Kind: "search", Rect: uiaudit.DOMRect{X: pad, Y: barY, Width: barW, Height: float64(88 + rng.Intn(24))}},
			{Selector: "button.go", Tag: "button", Kind: "button", Rect: uiaudit.DOMRect{X: pad, Y: barY + 48, Width: float64(72 + rng.Intn(60)), Height: 44}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.OrphanWrapCount = 1
		snap.Hierarchy.FirstOrphanIdx = 1
		snap.Hierarchy.ControlBandsAbove = 2
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[1]
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=medium reason=inline search action button wraps onto an orphan second line", uiaudit.RuleOrphanControlWrap, slot)

	case "ios_input_zoom":
		vp = viewports[1+rng.Intn(2)]
		snap.Viewport = vp
		snap.Hierarchy.ViewportHeight = float64(vp.Height)
		fontSz := float64(11 + rng.Intn(5))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "input[name=q]", Tag: "input", Kind: "input", FontSize: fontSz, Rect: uiaudit.DOMRect{X: pad, Y: hdrH + float64(16+rng.Intn(60)), Width: float64(vp.Width) - 2*pad, Height: float64(36 + rng.Intn(12))}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.IOSZoomInputCount = 1 + rng.Intn(3)
		snap.Hierarchy.FirstIOSZoomIdx = 0
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[0]
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=medium reason=mobile input font size %.0fpx triggers iOS Safari auto-zoom", uiaudit.RuleIOSInputZoom, slot, fontSz)

	case "touch_target_small":
		vp = viewports[1+rng.Intn(2)]
		snap.Viewport = vp
		snap.Hierarchy.ViewportHeight = float64(vp.Height)
		sz := float64(18 + rng.Intn(13))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "button.close", Tag: "button", Kind: "button", Rect: uiaudit.DOMRect{X: float64(vp.Width) - sz - pad, Y: hdrH + float64(10+rng.Intn(120)), Width: sz, Height: sz}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.TinyTouchTargetCount = 1 + rng.Intn(4)
		snap.Hierarchy.FirstTinyTargetIdx = 0
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[0]
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=low reason=mobile icon button touch target is smaller than 36px", uiaudit.RuleTouchTargetTooSmall, slot)

	case "crushed_text_column":
		vp = viewports[rng.Intn(len(viewports))]
		snap.Viewport = vp
		snap.Hierarchy.ViewportHeight = float64(vp.Height)
		cw := float64(12 + rng.Intn(44))
		ch := float64(110 + rng.Intn(180))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "td.is-phone-title", Tag: "td", Kind: "crushed_text", FontSize: float64(12 + rng.Intn(5)), Rect: uiaudit.DOMRect{X: float64(60 + rng.Intn(80)), Y: hdrH + float64(60+rng.Intn(160)), Width: cw, Height: ch}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.CrushedTextCount = 1 + rng.Intn(6)
		snap.Hierarchy.FirstCrushedTextIdx = 0
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[0]
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=high reason=text column is crushed to %.0fpx vertical ribbon beside adjacent cells", uiaudit.RuleCrushedTextColumn, slot, cw)

	case "element_occlusion":
		ovW := float64(220 + rng.Intn(140))
		ovH := float64(180 + rng.Intn(220))
		cov := 0.14 + rng.Float64()*0.38
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "details.fui-dropmenu", Tag: "details", Kind: "overlay", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + float64(24+rng.Intn(48)), Width: ovW, Height: ovH}},
			{Selector: "main", Tag: "main", Kind: "main", Rect: uiaudit.DOMRect{X: 0, Y: hdrH, Width: float64(vp.Width), Height: float64(vp.Height) - hdrH}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.OcclusionCount = 1 + rng.Intn(3)
		snap.Hierarchy.FirstOcclusionIdx = 0
		snap.Hierarchy.OverlayCoverageRatio = cov
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[0]
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=high reason=initial open overlay covers %.0f%% of primary content before interaction", uiaudit.RuleElementOcclusion, slot, cov*100)

	case "squeezed_input_control":
		vp = viewports[1+rng.Intn(2)]
		snap.Viewport = vp
		snap.Hierarchy.ViewportHeight = float64(vp.Height)
		inW := float64(48 + rng.Intn(60))
		rowY := hdrH + float64(12+rng.Intn(40))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "input[type=search]", Tag: "input", Kind: "search", FontSize: 16, Rect: uiaudit.DOMRect{X: pad, Y: rowY, Width: inW, Height: 44}},
			{Selector: "button.add", Tag: "button", Kind: "button", Rect: uiaudit.DOMRect{X: pad + inW + 88, Y: rowY, Width: float64(100 + rng.Intn(40)), Height: 44}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.SqueezedInputCount = 1 + rng.Intn(2)
		snap.Hierarchy.FirstSqueezedInputIdx = 0
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[0]
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=medium reason=toolbar search input is squeezed to %.0fpx beside sibling action buttons", uiaudit.RuleSqueezedInput, slot, inW)

	case "desktop_table_clip":
		vp = viewports[0]
		snap.Viewport = vp
		snap.Hierarchy.ViewportHeight = float64(vp.Height)
		clipPx := float64(48 + rng.Intn(320))
		tblY := hdrH + float64(64+rng.Intn(80))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "table.fui-data-table__table", Tag: "table", Kind: "table", InScrollStrip: true, Rect: uiaudit.DOMRect{X: float64(220 + rng.Intn(40)), Y: tblY, Width: 980 + clipPx, Height: float64(320 + rng.Intn(200))}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.DesktopTableClipPx = clipPx
		snap.Hierarchy.DesktopTableClipIdx = 0
		snap.Hierarchy.DesktopTableClipActs = true
		snap.Hierarchy.HasDataDisplay = true
		snap.Hierarchy.PrimaryContentIdx = 0
		snap.Hierarchy.PrimaryContentTop = tblY
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[0]
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=medium reason=desktop table overflows its scroll wrapper by %.0fpx and clips row actions", uiaudit.RuleDesktopTableClip, slot, clipPx)

	case "text_truncation_clip":
		elW := float64(140 + rng.Intn(200))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "h1.page-title", Tag: "h1", Kind: "clipped_text", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + float64(8+rng.Intn(40)), Width: elW, Height: float64(28 + rng.Intn(16))}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.TextClipCount = 1 + rng.Intn(3)
		snap.Hierarchy.FirstTextClipIdx = 0
		_, mask := uiaudit.MaskLayoutSnapshot(snap)
		slot := mask.IndexToSlot[0]
		return snap, fmt.Sprintf("ISSUE:\nrule=%s node=%s severity=low reason=heading text is clipped horizontally under overflow hidden", uiaudit.RuleTextTruncationClip, slot)

	default: // borderline_escalate
		snap.Context.PageKind = "entity_list"
		fold := 0.27 + rng.Float64()*0.05
		ctrlH := math.Round(float64(vp.Height) * fold)
		primaryY := hdrH + ctrlH + float64(16+rng.Intn(24))
		snap.Nodes = []uiaudit.LayoutNode{
			{Selector: "div.advanced-filters", Tag: "div", Kind: "filter", Rect: uiaudit.DOMRect{X: pad, Y: hdrH + 12, Width: float64(vp.Width) - 2*pad, Height: ctrlH}},
			{Selector: "table", Tag: "table", Kind: "table", Rect: uiaudit.DOMRect{X: pad, Y: primaryY, Width: float64(vp.Width) - 2*pad, Height: float64(300 + rng.Intn(160))}},
		}
		addNoiseNodes(rng, snap)
		snap.Hierarchy.ControlBandsAbove = 2
		snap.Hierarchy.ControlsHeightPx = ctrlH
		snap.Hierarchy.ControlsFoldRatio = fold
		snap.Hierarchy.PrimaryContentTop = primaryY
		snap.Hierarchy.PrimaryContentIdx = 1
		snap.Hierarchy.FilterContainerIdx = 0
		snap.Hierarchy.HasDataDisplay = true
		return snap, "ESCALATE: borderline two-row filter bar may be intentional advanced search; inspect screenshot"
	}
}

func generateGoldBenchmark(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	rng := rand.New(rand.NewSource(20261224))
	cats := []string{
		"clean_dashboard", "clean_entity_list", "clean_form", "clean_inner_scroll", "clean_zero_bounce_form", "clean_post_form_with_list",
		"horizontal_overflow", "filter_chrome_bloat", "broken_hierarchy", "layout_shift_feedback",
		"sidebar_scroll_out", "orphan_control_wrap", "ios_input_zoom", "touch_target_small",
		"crushed_text_column", "element_occlusion", "squeezed_input_control", "desktop_table_clip", "text_truncation_clip",
		"borderline_escalate",
	}
	var cases []goldCase
	idx := 0
	for _, cat := range cats {
		for rep := range 4 {
			idx++
			snap, exp := synthesizeCase(rng, cat)
			cases = append(cases, goldCase{
				ID:       fmt.Sprintf("gold_%03d_%s_%d", idx, cat, rep+1),
				Category: cat,
				Snapshot: snap,
				Expected: exp,
			})
		}
	}
	return writeJSONL(path, cases)
}

func writeJSONL[T any](path string, rows []T) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return w.Flush()
}
