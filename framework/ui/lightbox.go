package ui

import (
	"context"
	_ "embed"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

//go:embed lightbox.js
var lightboxJS string

//go:embed lightbox-zoom.js
var lightboxZoomJS string

var lightboxBehOnce sync.Once

func ensureLightboxBehavior() {
	lightboxBehOnce.Do(func() {
		registry.RegisterBuiltins(func() {
			_ = registry.RegisterBehavior("lightbox", lightboxJS,
				registry.Markers("[data-fui-lightbox]"),
				registry.Requires("widgets", "lightbox-zoom"),
				registry.Interactions(
					registry.Interaction{
						Event:    "click",
						Selector: "[data-fui-lightbox-prev],[data-fui-lightbox-next]",
					},
					registry.Interaction{
						Event: "keydown",
						Scope: "[data-cui-widget]:not([hidden]) [data-fui-lightbox]",
						Keys:  []string{"ArrowLeft", "ArrowRight"},
					},
					registry.Interaction{
						Event: "keydown",
						Scope: "[data-cui-widget]:not([hidden]) [data-fui-lightbox-viewport]:focus",
						Keys:  []string{"Enter"},
					},
				),
			)
			_ = registry.RegisterBehavior("lightbox-zoom", lightboxZoomJS, registry.OnRequest())
		})
	})
}

// LightboxConfig configures a Lightbox.
type LightboxConfig struct {
	// Name is the page-unique modal name (required) that data-cui-open names.
	Name string
	// Label names the open modal. Default "Image viewer".
	Label string
	// NavArrows adds Prev/Next buttons and arrow keys over triggers
	// sharing one data-fui-lightbox-group.
	NavArrows bool
	// ShowCaption adds a <figcaption> bound to the deeplink's caption.
	ShowCaption bool
	// AllowDownload adds a Download anchor bound to the current src.
	AllowDownload bool
	// Pages, when non-empty, scopes the modal mount to those routes.
	Pages []string
	// ExtraAttrs lands on the viewer panel; class, id, data-cui-* and data-hui-* are dropped.
	ExtraAttrs html.Attrs
}

// Lightbox returns the zoom-overlay modal, opened by any element with
// data-cui-open="<Name>" and a data-cui-deeplink of src, alt, caption
// and group. It panics without Name.
func Lightbox(cfg LightboxConfig) *widget.Builder {
	ensureLightboxBehavior()
	if cfg.Name == "" {
		panic("ui: Lightbox requires Name")
	}

	slot := &lightboxSlot{
		name:          cfg.Name,
		label:         cfg.Label,
		navArrows:     cfg.NavArrows,
		showCaption:   cfg.ShowCaption,
		allowDownload: cfg.AllowDownload,
		extraAttrs:    html.SafeExtraAttrs(cfg.ExtraAttrs),
	}
	titleID := cfg.Name + "-title"
	mb := preset.Modal(cfg.Name).
		Hidden().
		LabelledBy(titleID).
		DeepLinkParam("src").
		DeepLinkParam("alt").
		DeepLinkParam("caption").
		DeepLinkParam("group").
		Signal("src", widget.SignalFunc(func() (any, error) { return "", nil })).
		Signal("alt", widget.SignalFunc(func() (any, error) { return "", nil })).
		Signal("caption", widget.SignalFunc(func() (any, error) { return "", nil })).
		Signal("group", widget.SignalFunc(func() (any, error) { return "", nil })).
		Slot("body", slot)
	if len(cfg.Pages) > 0 {
		mb = mb.Pages(cfg.Pages...)
	}
	return mb
}

type lightboxSlot struct {
	name          string
	label         string
	navArrows     bool
	showCaption   bool
	allowDownload bool
	extraAttrs    html.Attrs
}

var lightboxClasses = lazyClasses{fn: lightboxClassTable}

func lightboxClassTable() headless.Classes {
	return headless.Classes{
		headless.PartRoot:           "fui-lightbox cui-slot-bare",
		headless.PartVisuallyHidden: "fui-visually-hidden",
		headless.PartFigure:         "fui-lightbox__figure",
		headless.PartViewport:       "fui-lightbox__viewport",
		headless.PartImage:          "fui-lightbox__full",
		headless.PartStatus:         "fui-visually-hidden",
		headless.PartCaption:        "fui-lightbox__caption",
		headless.PartToolbar:        "fui-lightbox__toolbar",
		headless.PartPrev:           "fui-lightbox__nav fui-lightbox__nav--prev",
		headless.PartNext:           "fui-lightbox__nav fui-lightbox__nav--next",
		headless.PartDownload:       "fui-lightbox__download",
		headless.PartDismiss:        "fui-lightbox__close",
	}
}

// Render is RenderCtx with no reader: the English viewer.
func (s *lightboxSlot) Render() render.HTML { return s.RenderCtx(context.Background()) }

// RenderCtx draws the viewer with its words in the request's locale.
func (s *lightboxSlot) RenderCtx(ctx context.Context) render.HTML {
	if ctx == nil {
		ctx = context.Background()
	}
	return lightboxStyle.WrapHTML(headless.LightboxViewer(headless.LightboxViewerProps{
		Name:         s.name,
		Label:        s.label,
		Nav:          s.navArrows,
		Caption:      s.showCaption,
		Download:     s.allowDownload,
		Close:        true,
		PrevIcon:     Icon("chevron-left", IconConfig{Size: "22"}),
		NextIcon:     Icon("chevron-right", IconConfig{Size: "22"}),
		DownloadIcon: Icon("download", IconConfig{Size: "22"}),
		CloseIcon:    Icon("close", IconConfig{Size: "22"}),
		Wiring:       headless.LightboxWiring{Viewer: s.name, Nav: s.navArrows},
		ExtraAttrs:   s.extraAttrs,
		Strings:      stringsForReadOnly(ctx),
	}, lightboxClasses.get()))
}

var _ component.ContextComponent = (*lightboxSlot)(nil)

var lightboxStyle = lazyStyle{name: "ui-lightbox", fn: lightboxCSS}

func lightboxCSS(_ style.Theme) string {
	return staticCSS("lightbox.css")
}
