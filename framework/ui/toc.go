package ui

import (
	"context"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/internal/searchmode"
)

// TOCItem is one entry in the contents list.
type TOCItem struct {
	// ID is the heading's fragment id, without "#". Required.
	ID string
	// Label is the entry's visible text. Required.
	Label string
	// Level is the heading level, 1 to 6, that indents the entry; 0 is 2.
	Level int
}

// TOCConfig configures a TableOfContents.
type TOCConfig struct {
	// Ctx is the default label's language; nil is English.
	Ctx context.Context
	// Items are the entries, in document order. Required.
	Items []TOCItem
	// Target is the selector of the region whose headings mark the entry in view.
	Target string
	// Label names the nav. Defaults to "On this page".
	Label string
	// Sticky makes the nav sticky.
	Sticky bool
	// PhoneSheet folds the list below Breakpoint into a sheet whose pill follows Target.
	PhoneSheet bool
	// PhoneSheetTop pins the pill under the sticky header instead, beside a SectionMenu.
	PhoneSheetTop bool
	// CloseLabel names the phone sheet's dismiss control. Empty uses Close.
	CloseLabel string
	// Breakpoint is where PhoneSheet folds; match the ContentRow's.
	Breakpoint StackBreakpoint

	ID    string
	Class string
	// ExtraAttrs land on the nav; class, id, data-hui-* and aria-label are dropped.
	ExtraAttrs html.Attrs
}

// TableOfContents renders a server-built contents nav of Items.
func TableOfContents(cfg TOCConfig) render.HTML {
	if searchmode.ContentOnly(cfg.Ctx) {
		return ""
	}
	items := make([]headless.TOCItem, len(cfg.Items))
	for i, it := range cfg.Items {
		items[i] = headless.TOCItem{ID: it.ID, Label: it.Label, Level: it.Level}
	}
	classes := map[headless.Part]string{
		headless.PartRoot:    "fui-toc",
		headless.PartTOCList: "fui-toc__list",
		headless.PartTOCItem: "fui-toc__item",
		headless.PartTOCLink: "fui-toc__link",
	}
	for l := 1; l <= 6; l++ {
		classes[headless.Part("toc-item--h"+strconv.Itoa(l))] = "fui-toc__item--h" + strconv.Itoa(l)
	}
	if cfg.Sticky {
		classes[headless.PartRoot] += " fui-toc--sticky"
	}
	if cfg.Class != "" {
		classes[headless.PartRoot] += " " + cfg.Class
	}
	nav := headless.TableOfContents(headless.TableOfContentsProps{
		Label:          cfg.Label,
		Items:          items,
		TargetSelector: cfg.Target,
		ID:             cfg.ID,
		ExtraAttrs:     headless.Safe(cfg.ExtraAttrs, "class", "id", "aria-label"),
		Strings:        stringsForReadOnly(cfg.Ctx),
	}, classes)
	nav = tocStyle.WrapHTML(nav)
	if !cfg.PhoneSheet {
		return nav
	}
	checkStackBreakpoint(cfg.Breakpoint)
	label := cfg.Label
	if label == "" {
		label = i18nui.HuiTableOfContentsLabel.Text(cfg.Ctx)
	}
	sheetID := "fui-toc-sheet"
	if cfg.ID != "" {
		sheetID = cfg.ID + "-sheet"
	}
	swap := interactive.SwapMD
	if cfg.Breakpoint == StackBelowLG {
		swap = interactive.SwapLG
	}
	return interactive.PhoneSheet(interactive.PhoneSheetConfig{ID: sheetID, Title: label, SwapAt: swap, Top: cfg.PhoneSheetTop, CloseLabel: cfg.CloseLabel, Ctx: cfg.Ctx}, nav)
}

var tocStyle = registry.LazyStyle{Name: "ui-toc", CSS: tocCSS}

func tocCSS(_ style.Theme) string {
	return staticCSS("toc.css")
}
