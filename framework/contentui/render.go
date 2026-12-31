package contentui

import (
	"context"
	"log/slog"
	"maps"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
)

// Options changes how a document is drawn.
type Options struct {
	// TopLevel is the level a level 1 heading is drawn at, down to h6; 0 is
	// h1. Set 2 on a page with an h1 of its own.
	TopLevel int
	// IDPrefix goes in front of each heading's id, for a page that shows
	// more than one document. Document.Headings takes the same prefix.
	IDPrefix string
	// Measure caps the line length of the text.
	Measure bool
	// Compact tightens the spacing of the text.
	Compact bool
}

// Render draws d. Text is drawn as ui.Markdown draws it, and callouts,
// toggles, columns and the app's own blocks as components between it. A
// block this set does not have is left out and logged.
func (s *Set) Render(ctx context.Context, d content.Document, o Options) render.HTML {
	d = d.Normalize()
	w := &drawer{ctx: ctx, set: s, o: o}
	w.r = content.NewRenderer(d, content.HTMLOptions{TopLevel: o.TopLevel, IDPrefix: o.IDPrefix, Block: w.inProse, Mark: w.mark})
	return w.blocks(d.Blocks)
}

type drawer struct {
	ctx context.Context
	set *Set
	o   Options
	r   *content.Renderer
}

func (w *drawer) blocks(blocks []content.Block) render.HTML {
	var out []render.HTML
	for i := 0; i < len(blocks); {
		j := i
		for j < len(blocks) && inProse(blocks[j].Type) {
			j++
		}
		if j == i {
			j++
			if h := w.component(&blocks[i]); h != "" {
				out = append(out, h)
			}
		} else if h := w.r.Blocks(blocks[i:j]); h != "" {
			out = append(out, ui.MarkdownHTML(ui.MarkdownConfig{Measure: w.o.Measure, Compact: w.o.Compact, Continues: len(out) > 0, Ctx: w.ctx}, h))
		}
		i = j
	}
	switch len(out) {
	case 0:
		return ""
	case 1:
		return out[0]
	default:
		return ui.Stack(ui.StackConfig{Gap: ui.GapLG}, out...)
	}
}

// inProse draws a block of the running text that the app draws itself, and
// leaves out one this set does not have.
func (w *drawer) inProse(b *content.Block) (render.HTML, bool) {
	def := w.set.blocks[b.Type]
	switch {
	case def == nil || !inProse(b.Type):
		w.unknown("block", b.Type)
		return "", true
	case def.Render != nil:
		return w.own(def, b, w.r.Blocks(b.Blocks)), true
	default:
		return "", false
	}
}

func (w *drawer) unknown(what, name string) {
	slog.WarnContext(w.ctx, "contentui: a document holds a "+what+" this content does not have; it is left out", "name", name)
}

func (w *drawer) component(b *content.Block) render.HTML {
	def := w.set.blocks[b.Type]
	if def == nil {
		w.unknown("block", b.Type)
		return ""
	}
	if def.Render != nil {
		return w.own(def, b, w.blocks(b.Blocks))
	}
	return w.contained("block "+def.Name, func(c Context) (render.HTML, error) {
		return w.standard(b, c), nil
	}, Context{Props: withDefaults(def.Fields, b.Props)})
}

func (w *drawer) standard(b *content.Block, c Context) render.HTML {
	switch b.Type {
	case content.Callout:
		body := w.blocks(b.Blocks)
		if strings.TrimSpace(c.String("title")) == "" && body == "" {
			return ""
		}
		return ui.Callout(ui.CalloutConfig{Variant: ui.StatusVariant(c.String("variant")), Title: c.String("title"), Standing: true}, body)
	case content.Toggle:
		if c.String("summary") == "" {
			return w.blocks(b.Blocks)
		}
		return ui.Collapsible(ui.CollapsibleConfig{Summary: c.String("summary"), Open: c.Bool("open")}, w.blocks(b.Blocks))
	case content.Columns:
		cells := make([]render.HTML, len(b.Blocks))
		for i := range b.Blocks {
			cells[i] = render.Tag("div", nil, w.blocks(b.Blocks[i].Blocks))
		}
		return ui.Grid(ui.GridConfig{Gap: ui.GapLG}, cells...)
	default:
		return w.blocks(b.Blocks)
	}
}

func (w *drawer) own(def *Block, b *content.Block, inner render.HTML) render.HTML {
	return w.contained("block "+def.Name, def.Render, Context{Ctx: w.ctx, Props: withDefaults(def.Fields, b.Props), Text: w.r.Text(b.Text), Blocks: inner})
}

func (w *drawer) mark(m content.Mark, inner render.HTML) render.HTML {
	def := w.set.marks[m.Type]
	if def == nil || def.Render == nil {
		w.unknown("mark", m.Type)
		return inner
	}
	if h := w.contained("mark "+def.Name, def.Render, Context{Ctx: w.ctx, Props: withDefaults(def.Fields, m.Props), Text: inner}); h != "" {
		return h
	}
	return inner
}

func withDefaults(fields []schema.Field, props map[string]any) map[string]any {
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		if f.Default != nil {
			out[f.Name] = f.Default
		}
	}
	maps.Copy(out, props)
	return out
}

// contained runs a draw function. A failure costs the page that one
// block, and reporting it keeps a shared page from being kept without it.
func (w *drawer) contained(name string, draw func(Context) (render.HTML, error), c Context) (out render.HTML) {
	defer func() {
		if r := recover(); r != nil {
			renderdiag.Report(w.ctx, "content "+name, w.set, r)
			out = ""
		}
	}()
	html, err := draw(c)
	if err != nil {
		renderdiag.Report(w.ctx, "content "+name, w.set, err)
		return ""
	}
	return html
}
