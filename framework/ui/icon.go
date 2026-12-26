package ui

import (
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

// IconConfig configures an icon render.
type IconConfig struct {
	Size string // width and height as any CSS length; default "20"
	// AriaLabel names the icon as role="img"; without it the icon is aria-hidden.
	AriaLabel string
	ID        string
	Class     string
	// ExtraAttrs reach the <svg>; class, id, data-cui-* and the drawing and
	// accessibility attributes are dropped.
	ExtraAttrs html.Attrs
}

// Icon renders the named icon as an inline <svg> on the 24 by 24 grid,
// or empty markup for an unknown name.
func Icon(name string, cfg IconConfig) render.HTML {
	body, ok := lookupIcon(name)
	if !ok {
		return render.HTML("")
	}

	size := cfg.Size
	if size == "" {
		size = "20"
	}
	cls := "fui-icon"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}

	attrs := html.SafeExtraAttrs(cfg.ExtraAttrs,
		"xmlns", "width", "height", "viewBox", "fill", "stroke",
		"stroke-width", "stroke-linecap", "stroke-linejoin",
		"role", "aria-label", "aria-hidden")
	if len(attrs) == 0 {
		return renderIconFast(body, size, cls, cfg.ID, cfg.AriaLabel)
	}
	attrs["class"] = cls
	attrs["xmlns"] = "http://www.w3.org/2000/svg"
	attrs["width"] = size
	attrs["height"] = size
	attrs["viewBox"] = "0 0 24 24"
	attrs["fill"] = "none"
	attrs["stroke"] = "currentColor"
	attrs["stroke-width"] = "2"
	attrs["stroke-linecap"] = "round"
	attrs["stroke-linejoin"] = "round"
	if cfg.ID != "" {
		attrs["id"] = cfg.ID
	}
	if cfg.AriaLabel != "" {
		attrs["role"] = "img"
		attrs["aria-label"] = cfg.AriaLabel
	} else {
		attrs["aria-hidden"] = "true"
	}

	return render.Tag("svg", attrs, render.HTML(body))
}

func renderIconFast(body, size, cls, id, ariaLabel string) render.HTML {
	escSize := render.Escape(size)
	var b strings.Builder
	b.Grow(len(body) + len(cls) + 2*len(escSize) + len(id) + len(ariaLabel) + 210)
	b.WriteString(`<svg`)
	if ariaLabel != "" {
		b.WriteString(` aria-label="`)
		b.WriteString(render.Escape(ariaLabel))
		b.WriteByte('"')
	} else {
		b.WriteString(` aria-hidden="true"`)
	}
	b.WriteString(` class="`)
	b.WriteString(render.Escape(cls))
	b.WriteString(`" fill="none" height="`)
	b.WriteString(escSize)
	b.WriteByte('"')
	if id != "" {
		b.WriteString(` id="`)
		b.WriteString(render.Escape(id))
		b.WriteByte('"')
	}
	if ariaLabel != "" {
		b.WriteString(` role="img"`)
	}
	b.WriteString(` stroke="currentColor" stroke-linecap="round" stroke-linejoin="round" stroke-width="2" viewBox="0 0 24 24" width="`)
	b.WriteString(escSize)
	b.WriteString(`" xmlns="http://www.w3.org/2000/svg">`)
	b.WriteString(body)
	b.WriteString(`</svg>`)
	return render.HTML(b.String())
}

// IconRegistered reports whether Icon draws the name.
func IconRegistered(name string) bool {
	_, ok := lookupIcon(name)
	return ok
}

func lookupIcon(name string) (string, bool) {
	iconRegistryMu.RLock()
	body, ok := iconRegistry[name]
	iconRegistryMu.RUnlock()
	if ok {
		return body, true
	}
	return icons.Lookup(name)
}

// RegisterIcon registers trusted inner SVG markup under an exact name,
// replacing any earlier body; it is safe for concurrent use.
func RegisterIcon(name, body string) {
	iconRegistryMu.Lock()
	defer iconRegistryMu.Unlock()
	if iconRegistry == nil {
		iconRegistry = map[string]string{}
	}
	iconRegistry[name] = strings.TrimSpace(body)
}

var (
	iconRegistryMu sync.RWMutex
	iconRegistry   map[string]string
)
