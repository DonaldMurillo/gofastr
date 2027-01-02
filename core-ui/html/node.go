package html

import (
	"fmt"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// DivNode returns a lazy [render.Node] for a <div> element.
func DivNode(cfg DivConfig, children ...render.Node) render.Node {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	if cfg.Role != "" {
		setAttr(attrs, "role", cfg.Role)
	}
	if cfg.AriaLabel != "" {
		setAttr(attrs, "aria-label", cfg.AriaLabel)
	}
	return render.El("div", attrs, children...)
}

// HeaderNode returns a lazy [render.Node] for a <header> element.
func HeaderNode(cfg HeaderConfig, children ...render.Node) render.Node {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	if cfg.Banner {
		setAttr(attrs, "role", RoleBanner)
	}
	return render.El("header", attrs, children...)
}

// NavNode returns a lazy [render.Node] for a <nav> element. Required: Label or LabelledBy.
func NavNode(cfg NavConfig, children ...render.Node) render.Node {
	if cfg.Label == "" && cfg.LabelledBy == "" {
		panic("html: Nav requires Label or LabelledBy")
	}
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	if !hasNonEmptyAttr(attrs, "role") {
		setAttr(attrs, "role", RoleNavigation)
	}
	if cfg.Label != "" {
		setAttr(attrs, "aria-label", cfg.Label)
	}
	if cfg.LabelledBy != "" {
		setAttr(attrs, "aria-labelledby", cfg.LabelledBy)
	}
	return render.El("nav", attrs, children...)
}

// SpanNode returns a lazy [render.Node] for a <span> element.
func SpanNode(cfg TextConfig, children ...render.Node) render.Node {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	return render.El("span", attrs, children...)
}

// ParagraphNode returns a lazy [render.Node] for a <p> element.
func ParagraphNode(cfg TextConfig, children ...render.Node) render.Node {
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	return render.El("p", attrs, children...)
}

// HeadingNode returns a lazy [render.Node] for an <h1>–<h6> element with text.
// Required: Level (1-6). Derives heading-<slug> when ID is omitted, matching [Heading].
func HeadingNode(cfg HeadingConfig, text string) render.Node {
	level := cfg.Level
	if level < 1 || level > 6 {
		panic(fmt.Sprintf("html: Heading Level must be 1-6, got %d", level))
	}
	tag := fmt.Sprintf("h%d", level)
	attrs := buildAttrs(cfg.ExtraAttrs, cfg.ID, cfg.Class)
	if !hasAttr(attrs, "id") {
		if id := HeadingSlug(render.Escape(text)); id != "" {
			setAttr(attrs, "id", "heading-"+id)
		}
	}
	return render.El(tag, attrs, render.TextNode(text))
}

// UnorderedListNode returns a lazy [render.Node] for a <ul> element with role="list".
func UnorderedListNode(cfg ListConfig, children ...render.Node) render.Node {
	return render.El("ul", listAttrs(cfg), children...)
}

type linkNode struct {
	href  string
	text  string
	id    string
	class string
	extra Attrs
}

func (n linkNode) RenderTo(w *render.Buf) {
	w.WriteString("<a")
	if len(n.extra) == 0 && n.id == "" && n.class == "" {
		if urlsafe.OK(n.href, urlsafe.Anchor) {
			w.WriteAttr("href", n.href)
		}
	} else {
		attrs := buildAttrs(n.extra, n.id, n.class)
		attrs = setURLAttr(attrs, "href", n.href, urlsafe.Anchor)
		w.WriteAttrs(attrs)
	}
	w.PutByte('>')
	w.WriteEscaped(n.text)
	w.WriteString("</a>")
}

// LinkNode returns a lazy [render.Node] for an <a> element with URL scheme validation.
// Required: Href and Text.
func LinkNode(cfg LinkConfig) render.Node {
	if cfg.Href == "" {
		panic("html: Link requires Href")
	}
	if cfg.Text == "" {
		panic("html: Link requires Text")
	}
	return linkNode{
		href:  cfg.Href,
		text:  cfg.Text,
		id:    cfg.ID,
		class: cfg.Class,
		extra: cfg.ExtraAttrs,
	}
}
