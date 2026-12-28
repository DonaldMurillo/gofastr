package ui

import (
	"context"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// CarouselSlide is one entry.
type CarouselSlide struct {
	// Content is the slide body (required).
	Content render.HTML
	// Label is the slide's accessible label. Default "Slide {n} of {total}".
	Label string
}

// CarouselConfig configures a Carousel.
type CarouselConfig struct {
	// Slides are the entries (≥1).
	Slides []CarouselSlide
	// Label names the carousel region (required).
	Label string
	// NoDots hides the pagination dots.
	NoDots bool
	// NoArrows hides the Prev/Next buttons.
	NoArrows bool
	// AutoRotateMs, when > 0, auto-advances every N ms and draws a pause
	// button after the dots. The rotation holds while the button says
	// paused, on hover, focus and a hidden tab, and starts paused under
	// prefers-reduced-motion until the reader presses play.
	AutoRotateMs int
	// Loop wraps Next on the last slide to the first, and Prev back.
	Loop bool
	// VisiblePerView (1 to 8, default 1) is the most slides shown side by side.
	VisiblePerView int
	ID             string
	Class          string
	// ExtraAttrs lands on the root; class, id, data-hui-*, role, aria-roledescription and aria-label are dropped.
	ExtraAttrs html.Attrs
	// Ctx is the request context the carousel's sentences are said in.
	Ctx context.Context
}

// Carousel renders the slider. It panics without Label or a slide, or
// with a slide that has no Content.
func Carousel(cfg CarouselConfig) render.HTML {
	if len(cfg.Slides) == 0 {
		panic("ui: Carousel requires ≥1 Slide")
	}
	if cfg.Label == "" {
		panic("ui: Carousel requires Label")
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}

	classes := headless.Classes{
		headless.PartRoot:           "fui-carousel",
		headless.PartCarouselStage:  "fui-carousel__stage",
		headless.PartCarouselTrack:  "fui-carousel__track",
		headless.PartCarouselSlide:  "fui-carousel__slide",
		headless.PartCarouselDot:    "fui-carousel__dot",
		headless.PartCarouselPrev:   "fui-carousel__prev",
		headless.PartCarouselNext:   "fui-carousel__next",
		headless.PartCarouselPause:  "fui-carousel__pause",
		headless.PartMarker:         "fui-carousel__dots",
		headless.PartVisuallyHidden: "fui-visually-hidden",
	}
	v := cfg.VisiblePerView
	if v < 1 {
		v = 1
	}
	if v > 8 {
		v = 8
	}
	classes[headless.PartRoot] += " fui-carousel--cols-" + strconv.Itoa(v)
	if cfg.Class != "" {
		classes[headless.PartRoot] += " " + cfg.Class
	}

	slides := make([]headless.CarouselSlide, len(cfg.Slides))
	for i, s := range cfg.Slides {
		if s.Content == "" {
			panic("ui: Carousel slide requires Content")
		}
		slides[i] = headless.CarouselSlide{Content: s.Content, Label: s.Label}
	}
	id := cfg.ID
	if id == "" && !render.HasIDScope(ctx) {
		id = autoID("ui-carousel")
	}
	out := headless.Carousel(headless.CarouselProps{
		Label:          cfg.Label,
		Slides:         slides,
		Loop:           cfg.Loop,
		AutoRotateMS:   cfg.AutoRotateMs,
		VisiblePerView: v,
		NoDots:         cfg.NoDots,
		NoArrows:       cfg.NoArrows,
		ID:             id,
		ExtraAttrs:     headless.Safe(cfg.ExtraAttrs, "class", "role", "aria-roledescription", "aria-label"),
		Strings:        stringsForReadOnly(ctx),
		Ctx:            ctx,
	}, classes)
	return carouselStyle.WrapHTML(out)
}

var carouselStyle = registry.LazyStyle{Name: "ui-carousel", CSS: carouselCSS}

func carouselCSS(_ style.Theme) string {
	return staticCSS("carousel.css") + inlineScrollEdgesCSS(`[data-cui-comp="ui-carousel"] .fui-carousel__track`)
}
