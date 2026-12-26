package ui_test

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestTreeIconsCompactAndCSSContract(t *testing.T) {
	t.Parallel()
	unsizedSVG := render.HTML(`<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/></svg>`)
	customCaret := render.HTML(`<svg viewBox="0 0 16 16"><path d="M5 3l6 5-6 5z"/></svg>`)

	defHTML := string(ui.Tree(ui.TreeConfig{
		ID:    "t-default",
		Label: "Default tree",
		Items: []ui.TreeItem{
			{
				ID:       "dir-a",
				Label:    "app",
				Icon:     unsizedSVG,
				Expanded: true,
				Children: []ui.TreeItem{
					{ID: "file-a", Label: "main.go", Href: "#main", Icon: unsizedSVG},
				},
			},
		},
	}))

	if !strings.Contains(defHTML, `class="fui-tree__toggle"`) || !strings.Contains(defHTML, `class="fui-icon"`) {
		t.Errorf("default ui.Tree should render built-in chevron SVG inside fui-tree__toggle, got:\n%s", defHTML)
	}
	if !strings.Contains(defHTML, `<span aria-hidden="true" class="fui-tree__icon"><svg viewBox="0 0 24 24">`) {
		t.Errorf("expected TreeItem.Icon inside aria-hidden fui-tree__icon span, got:\n%s", defHTML)
	}

	compactOut := ui.Tree(ui.TreeConfig{
		ID:         "t-compact",
		Label:      "Compact tree",
		Compact:    true,
		ToggleIcon: customCaret,
		Items: []ui.TreeItem{
			{
				ID:       "dir-b",
				Label:    "docs",
				Children: []ui.TreeItem{{ID: "file-b", Label: "index.md"}},
			},
		},
	})
	compactHTML := string(compactOut)
	if !strings.Contains(compactHTML, "fui-tree--compact") {
		t.Errorf("Compact: true should emit fui-tree--compact class, got:\n%s", compactHTML)
	}
	if !strings.Contains(compactHTML, `<path d="M5 3l6 5-6 5z"/>`) {
		t.Errorf("custom ToggleIcon should replace default chevron, got:\n%s", compactHTML)
	}
	if strings.Contains(compactHTML, `class="fui-icon"`) {
		t.Errorf("custom ToggleIcon should not also render the default chevron icon")
	}

	css := ui.ComponentCSS(compactOut, theme.Default())
	for _, want := range []string{
		"--ui-tree-row-height",
		"--ui-tree-row-padding-x",
		"--ui-tree-row-padding-y",
		"--ui-tree-indent",
		"--ui-tree-gap",
		"--ui-tree-icon-size",
		"--ui-tree-guide-color",
		".fui-tree--compact",
		".fui-tree__icon :where(svg",
		".fui-tree__toggle :where(svg",
		":not([aria-expanded])",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("ui.Tree CSS missing %q", want)
		}
	}
}

func TestTreeVisualHierarchyAndSVGContainment(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}

	unsizedSVG := render.HTML(`<svg viewBox="0 0 24 24" fill="currentColor"><rect x="3" y="4" width="18" height="16" rx="2"/></svg>`)
	oversizedSVG := render.HTML(`<svg width="96" height="96" viewBox="0 0 24 24" fill="currentColor"><circle cx="12" cy="12" r="10"/></svg>`)
	unsizedCaret := render.HTML(`<svg viewBox="0 0 16 16" fill="currentColor"><path d="M5 3l6 5-6 5z"/></svg>`)

	body := render.Join(
		ui.Tree(ui.TreeConfig{
			ID:    "tree-default",
			Label: "Files",
			Items: []ui.TreeItem{
				{
					ID:       "node-app",
					Label:    "app",
					Icon:     unsizedSVG,
					Expanded: true,
					Children: []ui.TreeItem{
						{
							ID:       "node-screens",
							Label:    "screens",
							Icon:     oversizedSVG,
							Expanded: true,
							Children: []ui.TreeItem{
								{ID: "node-home", Label: "home.go", Href: "#home", Icon: unsizedSVG},
							},
						},
						{ID: "node-readme", Label: "README.md", Href: "#readme", Icon: unsizedSVG},
					},
				},
			},
		}),
		ui.Tree(ui.TreeConfig{
			ID:         "tree-compact",
			Label:      "Compact files",
			Compact:    true,
			ToggleIcon: unsizedCaret,
			Items: []ui.TreeItem{
				{
					ID:       "c-app",
					Label:    "app",
					Icon:     unsizedSVG,
					Expanded: true,
					Children: []ui.TreeItem{
						{ID: "c-main", Label: "main.go", Href: "#main", Icon: unsizedSVG},
					},
				},
			},
		}),
	)

	th := theme.Default()
	css := th.CSSCustomProperties() + ui.ComponentCSS(body, th)
	doc := `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><style>` + css + `</style></head><body style="margin:0;padding:16px;font-family:system-ui,sans-serif;">` + string(body) + `<span id="ready">ok</span></body></html>`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(doc))
	}))
	t.Cleanup(srv.Close)

	const measureJS = `(() => {
		const rect = (sel) => document.querySelector(sel).getBoundingClientRect();
		return {
			appLeft: rect('#node-app > .fui-tree__row > .fui-tree__label').left,
			screensLeft: rect('#node-screens > .fui-tree__row > .fui-tree__label').left,
			homeLeft: rect('#node-home > .fui-tree__row > .fui-tree__label').left,
			readmeLeft: rect('#node-readme > .fui-tree__row > .fui-tree__label').left,
			appIconW: rect('#node-app > .fui-tree__row > .fui-tree__icon svg').width,
			appIconH: rect('#node-app > .fui-tree__row > .fui-tree__icon svg').height,
			screensIconW: rect('#node-screens > .fui-tree__row > .fui-tree__icon svg').width,
			screensIconH: rect('#node-screens > .fui-tree__row > .fui-tree__icon svg').height,
			compactCaretW: rect('#c-app > .fui-tree__row > .fui-tree__toggle svg').width,
			compactCaretH: rect('#c-app > .fui-tree__row > .fui-tree__toggle svg').height,
			defaultRowH: rect('#node-home > .fui-tree__row').height,
			compactRowH: rect('#c-main > .fui-tree__row').height,
			horizontalScroll: document.documentElement.scrollWidth > window.innerWidth,
		};
	})()`

	for _, tc := range []struct {
		name     string
		emulate  chromedp.Action[chromedp.Void]
		checkRow func(t *testing.T, m treeGeometryMetrics)
	}{
		{
			name:    "desktop-fine-pointer",
			emulate: chromedp.EmulateViewport(1280, 900),
			checkRow: func(t *testing.T, m treeGeometryMetrics) {
				if !(m.CompactRowH < m.DefaultRowH) {
					t.Errorf("expected compact row height (%.1f) < default row height (%.1f)", m.CompactRowH, m.DefaultRowH)
				}
			},
		},
		{
			name:    "mobile-coarse-pointer",
			emulate: chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile, chromedp.EmulateTouch),
			checkRow: func(t *testing.T, m treeGeometryMetrics) {
				if m.DefaultRowH < 43.5 {
					t.Errorf("expected coarse-pointer touch row height >= 44px, got %.1f", m.DefaultRowH)
				}
				if m.CompactRowH < 43.5 {
					t.Errorf("expected coarse-pointer compact touch row height >= 44px, got %.1f", m.CompactRowH)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := moduleTestCtxURL(t, srv.URL, tc.emulate)
			var m treeGeometryMetrics
			if err := chromedp.Do(ctx, chromedptest.EvalInto(measureJS, &m)); err != nil {
				t.Fatalf("measure tree geometry: %v", err)
			}
			assertTreeHierarchyAndContainment(t, m)
			tc.checkRow(t, m)
		})
	}
}

type treeGeometryMetrics struct {
	AppLeft          float64 `json:"appLeft"`
	ScreensLeft      float64 `json:"screensLeft"`
	HomeLeft         float64 `json:"homeLeft"`
	ReadmeLeft       float64 `json:"readmeLeft"`
	AppIconW         float64 `json:"appIconW"`
	AppIconH         float64 `json:"appIconH"`
	ScreensIconW     float64 `json:"screensIconW"`
	ScreensIconH     float64 `json:"screensIconH"`
	CompactCaretW    float64 `json:"compactCaretW"`
	CompactCaretH    float64 `json:"compactCaretH"`
	DefaultRowH      float64 `json:"defaultRowH"`
	CompactRowH      float64 `json:"compactRowH"`
	HorizontalScroll bool    `json:"horizontalScroll"`
}

func assertTreeHierarchyAndContainment(t *testing.T, m treeGeometryMetrics) {
	t.Helper()
	if !(m.ScreensLeft > m.AppLeft+8) {
		t.Errorf("child branch 'screens' (%.1f) should indent clearly right of parent 'app' (%.1f)", m.ScreensLeft, m.AppLeft)
	}
	if !(m.HomeLeft > m.ScreensLeft+8) {
		t.Errorf("child leaf 'home.go' (%.1f) should indent clearly right of parent 'screens' (%.1f)", m.HomeLeft, m.ScreensLeft)
	}
	if math.Abs(m.ReadmeLeft-m.ScreensLeft) > 1.0 {
		t.Errorf("sibling leaf 'README.md' (%.1f) should align with sibling branch 'screens' (%.1f)", m.ReadmeLeft, m.ScreensLeft)
	}
	for label, dim := range map[string]float64{
		"unsized icon width":    m.AppIconW,
		"unsized icon height":   m.AppIconH,
		"oversized icon width":  m.ScreensIconW,
		"oversized icon height": m.ScreensIconH,
	} {
		if dim < 15.5 || dim > 16.5 {
			t.Errorf("%s = %.1fpx, want 16px (no blow-up or collapse)", label, dim)
		}
	}
	if m.CompactCaretW < 13.5 || m.CompactCaretW > 14.5 || m.CompactCaretH < 13.5 || m.CompactCaretH > 14.5 {
		t.Errorf("unsized custom ToggleIcon = %.1fx%.1fpx, want ~14x14px", m.CompactCaretW, m.CompactCaretH)
	}
	if m.HorizontalScroll {
		t.Errorf("tree caused horizontal overflow")
	}
}
