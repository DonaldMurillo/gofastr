package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// StatStripConfig configures a StatStrip.
type StatStripConfig struct {
	// Cells are the figures, one to six.
	Cells []render.HTML
	Label string
	ID    string
	Class string
	// ExtraAttrs land on the root, minus class, id, role and aria-label.
	ExtraAttrs html.Attrs
}

// StatStripNodeConfig configures [StatStripNode] with lazy [render.Node] cells.
type StatStripNodeConfig struct {
	Cells      []render.Node
	Label      string
	ID         string
	Class      string
	ExtraAttrs html.Attrs
}

type statStripNode struct {
	cfg StatStripNodeConfig
}

func (n statStripNode) RenderTo(w *render.Buf) {
	w.WriteString(`<div`)
	if n.cfg.Label != "" {
		w.WriteAttr("aria-label", n.cfg.Label)
	}
	w.WriteString(` class="fui-stat-strip fui-stat-strip--`)
	w.WriteInt(len(n.cfg.Cells))
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.WriteString(`" data-cui-comp="ui-stat-strip"`)
	if n.cfg.ID != "" {
		w.WriteAttr("id", n.cfg.ID)
	}
	w.WriteString(` role="group"`)
	if extra := html.SafeExtraAttrs(n.cfg.ExtraAttrs, "role", "aria-label"); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.WriteString(`><div class="fui-stat-strip__grid">`)
	for _, c := range n.cfg.Cells {
		w.WriteString(`<div class="fui-stat-strip__cell">`)
		if c != nil {
			c.RenderTo(w)
		}
		w.WriteString(`</div>`)
	}
	w.WriteString(`</div></div>`)
}

// StatStripNode returns a lazy [render.Node] for [StatStrip].
func StatStripNode(cfg StatStripNodeConfig) render.Node {
	if len(cfg.Cells) < 1 || len(cfg.Cells) > 6 {
		panic("ui: StatStrip requires 1-6 Cells")
	}
	return statStripNode{cfg: cfg}
}

// StatStrip renders one to six figures in one frame divided by hairlines,
// two columns when the strip is narrow.
func StatStrip(cfg StatStripConfig) render.HTML {
	cells := make([]render.Node, len(cfg.Cells))
	for i, c := range cfg.Cells {
		cells[i] = c
	}
	return render.Render(StatStripNode(StatStripNodeConfig{
		Cells:      cells,
		Label:      cfg.Label,
		ID:         cfg.ID,
		Class:      cfg.Class,
		ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs, "role", "aria-label"),
	}))
}

var statStripStyle = registry.RegisterStyle("ui-stat-strip", statStripCSS)

func statStripCSS(_ style.Theme) string {
	return `:where([data-cui-comp="ui-stat-strip"]).fui-stat-strip {
  container: fui-stat-strip / inline-size;
  contain-intrinsic-inline-size: 24rem;
  inline-size: 100%;
  overflow: clip;
  background: var(--color-surface);
  border: var(--stroke-thin, 1px) solid var(--color-border);
  border-radius: var(--radii-xl, 14px);
  box-shadow: var(--shadow-xs);
}
[data-cui-comp="ui-stat-strip"].fui-stat-strip--1 { --ui-stat-strip-columns: 1; contain-intrinsic-inline-size: 12rem; }
[data-cui-comp="ui-stat-strip"] > .fui-stat-strip__grid {
  display: grid;
  grid-template-columns: repeat(var(--ui-stat-strip-columns, 1), minmax(0, 1fr));
}
[data-cui-comp="ui-stat-strip"].fui-stat-strip--2 { --ui-stat-strip-columns: 2; }
[data-cui-comp="ui-stat-strip"].fui-stat-strip--3 { --ui-stat-strip-columns: 3; }
[data-cui-comp="ui-stat-strip"].fui-stat-strip--4 { --ui-stat-strip-columns: 4; }
[data-cui-comp="ui-stat-strip"].fui-stat-strip--5 { --ui-stat-strip-columns: 5; }
[data-cui-comp="ui-stat-strip"].fui-stat-strip--6 { --ui-stat-strip-columns: 6; }
[data-cui-comp="ui-stat-strip"] > .fui-stat-strip__grid > .fui-stat-strip__cell {
  min-inline-size: 0;
  border-inline-start: var(--stroke-thin, 1px) solid var(--color-border);
}
[data-cui-comp="ui-stat-strip"] > .fui-stat-strip__grid > .fui-stat-strip__cell:first-child {
  border-inline-start: 0;
}
@container fui-stat-strip (inline-size <= 45rem) {
  [data-cui-comp="ui-stat-strip"]:not(.fui-stat-strip--1) > .fui-stat-strip__grid { --ui-stat-strip-columns: 2; }
  [data-cui-comp="ui-stat-strip"] > .fui-stat-strip__grid > .fui-stat-strip__cell:nth-child(odd) { border-inline-start: 0; }
  [data-cui-comp="ui-stat-strip"] > .fui-stat-strip__grid > .fui-stat-strip__cell:nth-child(n+3) {
    border-block-start: var(--stroke-thin, 1px) solid var(--color-border);
  }
  /* An odd last figure spans the row, not half of it. */
  [data-cui-comp="ui-stat-strip"] > .fui-stat-strip__grid > .fui-stat-strip__cell:last-child:nth-child(odd) { grid-column: 1 / -1; }
}`
}
