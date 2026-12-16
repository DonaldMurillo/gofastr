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

var heroStyle = registry.RegisterStyle("ui-hero", heroCSS)

func heroCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-hero"] { display: flex; }
:where([data-cui-comp="ui-hero"]).fui-hero--split {
  display: block;
  container: fui-hero / inline-size;
  contain-intrinsic-inline-size: 36rem;
  inline-size: 100%;
}
[data-cui-comp="ui-hero"] > .fui-hero__grid {
  display: grid;
  grid-template-columns: minmax(0, 1.2fr) minmax(0, 1fr);
  gap: var(--spacing-2xl, 32px);
  align-items: center;
}
[data-cui-comp="ui-hero"] .fui-hero__copy {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--spacing-lg, 16px);
  max-width: var(--ui-hero-copy-max-width, 42rem);
}
[data-cui-comp="ui-hero"] .fui-hero__title {
  margin: 0;
  font-family: var(--font-heading, inherit);
  /* The preferred size mixes rem with vw so it still follows the
     reader's font-size setting; bare vw would ignore it. */
  font-size: clamp(calc(var(--text-3xl, 1.875rem) * 1.333), calc(var(--text-2xl, 1.5rem) + 3vw), calc(var(--text-3xl, 1.875rem) * 2.133));
  line-height: calc(var(--leading-tight, 1.2) - 0.16);
  text-wrap: balance;
  letter-spacing: var(--tracking-tighter, -0.03em);
  font-weight: var(--font-weight-bold);
  color: var(--color-text, inherit);
}
[data-cui-comp="ui-hero"] .fui-hero__lede {
  margin: 0;
  font-size: clamp(var(--text-lg, 1.125rem), calc(var(--text-sm, 0.875rem) + 0.6vw), calc(var(--text-2xl, 1.5rem) * 0.917));
  line-height: var(--leading-normal, 1.5);
  color: var(--color-text-muted, inherit);
  max-width: 46ch;
}
[data-cui-comp="ui-hero"] .fui-hero__actions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--spacing-md, 8px);
  margin-top: var(--spacing-xs, 2px);
}
[data-cui-comp="ui-hero"] .fui-hero__footer {
  align-self: stretch;
  min-inline-size: 0;
  display: flex;
  flex-direction: column;
  gap: var(--spacing-md, 8px);
  color: var(--color-text-muted, inherit);
}
[data-cui-comp="ui-hero"] .fui-hero__footer > p { margin: 0; }
[data-cui-comp="ui-hero"] .fui-hero__media img {
  inline-size: 100%;
  height: auto;
  border-radius: var(--radii-lg, 10px);
}
[data-cui-comp="ui-hero"].fui-hero--centered {
  flex-direction: column;
  align-items: center;
  padding-block-start: var(--spacing-xl);
  gap: var(--spacing-lg);
  text-align: center;
}
[data-cui-comp="ui-hero"].fui-hero--centered > img {
  inline-size: min(100%, var(--size-page-width, 66rem));
  block-size: auto;
  min-block-size: var(--ui-hero-media-min-height, 7rem);
  object-fit: cover;
}
[data-cui-comp="ui-hero"].fui-hero--centered .fui-hero__copy {
  max-inline-size: 100%;
  box-sizing: border-box;
  padding-inline: var(--size-page-gutter, clamp(20px, 5vw, 32px));
  align-items: center;
  gap: var(--spacing-xl);
}
[data-cui-comp="ui-hero"].fui-hero--centered .fui-hero__lede {
  max-inline-size: 61ch;
  text-wrap: balance;
}
[data-cui-comp="ui-hero"].fui-hero--centered .fui-hero__actions { justify-content: center; }
[data-cui-comp="ui-hero"].fui-hero--centered .fui-hero__footer {
  align-self: center;
  max-inline-size: 100%;
  text-align: start;
}
@container fui-hero (inline-size <= 980px) {
  [data-cui-comp="ui-hero"] > .fui-hero__grid { grid-template-columns: minmax(0, 1fr); gap: var(--spacing-lg, 16px); }
}
`
}
