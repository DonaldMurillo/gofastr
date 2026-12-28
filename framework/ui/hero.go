package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// HeroConfig configures a Hero.
type HeroConfig struct {
	// Eyebrow is an optional kicker rendered as an accent pill above the title.
	Eyebrow string
	// Title is the display headline (rendered as <h1> by default, or <hN> via HeadingLevel).
	Title string
	// HeadingLevel sets the title heading element (1-6); defaults to 1.
	HeadingLevel int
	// Subtitle is the supporting lede under the title.
	Subtitle string
	// Lede is an inline-markup lede that replaces Subtitle; it renders inside a <p>.
	Lede render.HTML
	// Actions are the call-to-action elements, in a wrapping row under the lede.
	Actions []render.HTML
	// Footer is optional content under the actions, as wide as the copy column.
	Footer render.HTML
	// Media sits beside the copy by default, or above it when Centered is set.
	Media    render.HTML
	Centered bool
	// AriaLabel names the hero <section>. Defaults to the Title.
	AriaLabel string
	// Class is appended to the ui-hero wrapper.
	Class string

	// ExtraAttrs is forwarded to the root without the keys the component owns.
	ExtraAttrs html.Attrs
}

// HeroNodeConfig configures [HeroNode] with lazy [render.Node] slots.
type HeroNodeConfig struct {
	Eyebrow      string
	Title        string
	HeadingLevel int
	Subtitle     string
	Lede         render.Node
	Actions      []render.Node
	Footer       render.Node
	Media        render.Node
	Centered     bool
	AriaLabel    string
	Class        string
	ExtraAttrs   html.Attrs
}

type heroNode struct {
	cfg HeroNodeConfig
}

func (n heroNode) RenderTo(w *render.Buf) {
	heroStyle.Register()
	label := orDefaultStr(n.cfg.AriaLabel, n.cfg.Title)
	mediaHTML, hasMedia := resolveOptionalNode(n.cfg.Media)
	w.WriteString(`<section`)
	if label != "" {
		w.WriteAttr("aria-label", label)
	}
	w.WriteString(` class="fui-hero`)
	if n.cfg.Centered {
		w.WriteString(" fui-hero--centered")
	} else if hasMedia {
		w.WriteString(" fui-hero--split")
	}
	if n.cfg.Class != "" {
		w.PutByte(' ')
		w.WriteEscaped(n.cfg.Class)
	}
	w.WriteString(`" data-cui-comp="ui-hero"`)
	if extra := html.SafeExtraAttrs(n.cfg.ExtraAttrs, "aria-label"); len(extra) > 0 {
		w.WriteAttrs(extra)
	}
	w.PutByte('>')
	if n.cfg.Centered {
		if hasMedia {
			w.WriteHTML(mediaHTML)
		}
		n.writeCopy(w)
	} else if hasMedia {
		w.WriteString(`<div class="fui-hero__grid">`)
		n.writeCopy(w)
		w.WriteString(`<div class="fui-hero__media">`)
		w.WriteHTML(mediaHTML)
		w.WriteString(`</div></div>`)
	} else {
		n.writeCopy(w)
	}
	w.WriteString(`</section>`)
}

func (n heroNode) writeCopy(w *render.Buf) {
	ledeHTML, hasLede := resolveOptionalNode(n.cfg.Lede)
	actionsHTML, hasActions := resolveOptionalNodes(n.cfg.Actions)
	footerHTML, hasFooter := resolveOptionalNode(n.cfg.Footer)
	partsOwn := hasActions || hasLede || hasFooter
	w.WriteString(`<div class="fui-hero__copy"`)
	if !partsOwn {
		w.WriteString(` data-cui-internal=""`)
	}
	w.PutByte('>')
	if n.cfg.Eyebrow != "" {
		pill := StatusPill(StatusPillConfig{Label: n.cfg.Eyebrow, Tone: StatusPillAccent})
		if partsOwn {
			pill = headless.Own(pill)
		}
		w.WriteHTML(pill)
	}
	level := n.cfg.HeadingLevel
	if level == 0 {
		level = 1
	}
	if level < 1 || level > 6 {
		panic("ui: Hero HeadingLevel must be 1-6")
	}
	var hAttrs html.Attrs
	if partsOwn {
		hAttrs = html.Attrs{"data-cui-internal": ""}
	}
	html.HeadingNode(html.HeadingConfig{Level: level, Class: "fui-hero__title", ExtraAttrs: hAttrs}, n.cfg.Title).RenderTo(w)
	n.writeLedeAndTail(w, partsOwn, ledeHTML, hasLede, actionsHTML, hasActions, footerHTML, hasFooter)
	w.WriteString(`</div>`)
}

func (n heroNode) writeLedeAndTail(w *render.Buf, partsOwn bool, ledeHTML render.HTML, hasLede bool, actionsHTML render.HTML, hasActions bool, footerHTML render.HTML, hasFooter bool) {
	if hasLede {
		w.WriteString(`<p class="fui-hero__lede">`)
		w.WriteHTML(ledeHTML)
		w.WriteString(`</p>`)
	} else if n.cfg.Subtitle != "" {
		w.WriteString(`<p class="fui-hero__lede"`)
		if partsOwn {
			w.WriteString(` data-cui-internal=""`)
		}
		w.PutByte('>')
		w.WriteEscaped(n.cfg.Subtitle)
		w.WriteString(`</p>`)
	}
	if hasActions {
		w.WriteString(`<div class="fui-hero__actions">`)
		w.WriteHTML(actionsHTML)
		w.WriteString(`</div>`)
	}
	if hasFooter {
		w.WriteString(`<div class="fui-hero__footer">`)
		w.WriteHTML(footerHTML)
		w.WriteString(`</div>`)
	}
}

// HeroNode returns a lazy [render.Node] for [Hero].
func HeroNode(cfg HeroNodeConfig) render.Node {
	return heroNode{cfg: cfg}
}

// Hero renders a single-column (or copy+media split) hero section.
func Hero(cfg HeroConfig) render.HTML {
	var actions []render.Node
	if len(cfg.Actions) > 0 {
		actions = make([]render.Node, len(cfg.Actions))
		for i, a := range cfg.Actions {
			actions[i] = a
		}
	}
	ncfg := HeroNodeConfig{
		Eyebrow:      cfg.Eyebrow,
		Title:        cfg.Title,
		HeadingLevel: cfg.HeadingLevel,
		Subtitle:     cfg.Subtitle,
		Actions:      actions,
		Centered:     cfg.Centered,
		AriaLabel:    cfg.AriaLabel,
		Class:        cfg.Class,
		ExtraAttrs:   html.SafeExtraAttrs(cfg.ExtraAttrs, "aria-label"),
	}
	if cfg.Lede != "" {
		ncfg.Lede = cfg.Lede
	}
	if cfg.Footer != "" {
		ncfg.Footer = cfg.Footer
	}
	if cfg.Media != "" {
		ncfg.Media = cfg.Media
	}
	return render.Render(HeroNode(ncfg))
}

var heroStyle = registry.LazyStyle{Name: "ui-hero", CSS: heroCSS}

func heroCSS(_ style.Theme) string {
	return staticCSS("hero.css")
}
