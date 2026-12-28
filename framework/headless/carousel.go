package headless

import (
	"context"
	"slices"
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Carousel parts.
const (
	PartCarouselStage Part = "carousel-stage"
	PartCarouselTrack Part = "carousel-track"
	PartCarouselSlide Part = "carousel-slide"
	PartCarouselDot   Part = "carousel-dot"
	PartCarouselPrev  Part = "carousel-prev"
	PartCarouselNext  Part = "carousel-next"
	PartCarouselPause Part = "carousel-pause"
)

// CarouselSlide is one entry.
type CarouselSlide struct {
	Content render.HTML // required: the slide body
	Label   string      // the slide's accessible name; Strings.CarouselSlide by default
	ID      string      // empty takes "<trackID>-slide-<n>"
}

// CarouselProps configures the carousel.
type CarouselProps struct {
	Label          string          // required: names the region
	Slides         []CarouselSlide // required, at least one
	Loop           bool            // Next on the last slide wraps to the first; otherwise the ends disable
	AutoRotateMS   int             // advances every N ms when positive; negative panics
	VisiblePerView int             // negative panics; the headless render draws nothing from it
	NoDots         bool
	NoArrows       bool

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings

	Ctx context.Context // a derived id goes through its id scope; an explicit ID is never changed
}

// Carousel renders the slider.
func Carousel(p CarouselProps, s Classes) render.HTML {
	ensureCarouselBehavior()
	id, trackID, slidesData := resolveCarousel(p)
	w, b := p.Strings.readOnly(), p.Parts.Box(s)

	root := Flag(Mark(putKV(Safe(p.ExtraAttrs, "role", "aria-roledescription"),
		"role", "region", "aria-roledescription", w.CarouselRole,
		"aria-label", scrubControlBytes(p.Label), "id", id), "data-hui-carousel"), "data-hui-carousel-loop", p.Loop)
	if p.AutoRotateMS > 0 {
		root["data-hui-carousel-rotate-ms"] = strconv.Itoa(p.AutoRotateMS)
	}
	status := w.fill(w.CarouselSlide, "n", 1, "total", len(slidesData))
	hasContent := carouselSlidesHaveContent(slidesData)
	live := b.El("span", PartVisuallyHidden, Internal(html.Attrs{
		"aria-live": carouselLive(p.AutoRotateMS), "aria-atomic": "true", "data-hui-carousel-live": "",
	}), render.Text(status))
	var dots, pause render.HTML
	if !p.NoDots {
		dots = carouselDotsEl(b, w, p.Label, len(slidesData))
	}
	if p.AutoRotateMS > 0 {
		pause = b.El("button", PartCarouselPause, internalIf(hasContent, html.Attrs{
			"type": "button", "aria-pressed": "false", "data-hui-carousel-pause": "",
		}), render.Text(w.CarouselPause))
	}
	return b.El("div", PartRoot, root, carouselStageEl(b, w, p, trackID, status, slidesData, hasContent), live, dots, pause)
}

func resolveCarousel(p CarouselProps) (id, trackID string, slides []CarouselSlide) {
	checkLabel("Carousel", "Label", p.Label)
	if len(p.Slides) == 0 {
		panic("headless: Carousel requires at least one slide — an empty track is not a carousel")
	}
	checkNonNegative("Carousel", "AutoRotateMS", p.AutoRotateMS, "a rotation ahead of the clock is not a rotation")
	checkNonNegative("Carousel", "VisiblePerView", p.VisiblePerView, "a viewport narrower than nothing is not a viewport")
	family := []string{"-track"}
	for i, sl := range p.Slides {
		if sl.ID == "" {
			family = append(family, "-track-slide-"+strconv.Itoa(i))
		} else {
			render.ReserveID(p.Ctx, sl.ID)
		}
	}
	id = p.ID
	if id == "" {
		id = render.UniqueID(p.Ctx, "hui-carousel-"+menuShortHash(p.Label), family...)
	} else {
		render.ReserveID(p.Ctx, id, family...)
	}
	trackID = id + "-track"
	slides = slices.Clone(p.Slides)
	ids := make([]string, len(slides))
	for i := range slides {
		slides[i].ID = orDefault(slides[i].ID, trackID+"-slide-"+strconv.Itoa(i))
		checkFragmentID("Carousel slide", "ID", slides[i].ID)
		ids[i] = slides[i].ID
	}
	checkNoDuplicateIDs("Carousel", ids)
	return id, trackID, slides
}

func carouselStageEl(b Box, w *Strings, p CarouselProps, trackID, status string, slidesData []CarouselSlide, hasContent bool) render.HTML {
	slides := make([]render.HTML, len(slidesData))
	for i, sl := range slidesData {
		label := orDefault(sl.Label, w.fill(w.CarouselSlide, "n", i+1, "total", len(slidesData)))
		own := kv("id", sl.ID, "role", "group", "aria-roledescription", w.CarouselSlideRole, "aria-label", scrubControlBytes(label))
		if i == 0 {
			own["aria-current"] = "true"
		}
		slides[i] = b.El("div", PartCarouselSlide, own, sl.Content)
	}
	trackAttrs := Mark(kv("id", trackID, "tabindex", "0", "data-hui-carousel-status", status,
		"data-hui-carousel-status-fmt", w.CarouselSlide+"|"+strconv.Itoa(len(slidesData))), "data-hui-carousel-track")
	track := b.El("div", PartCarouselTrack, trackAttrs, slides...)
	if p.NoArrows {
		return b.El("div", PartCarouselStage, internalIf(!hasContent, nil), track)
	}
	prev := html.Attrs{"type": "button", "data-hui-carousel-prev": ""}
	next := html.Attrs{"type": "button", "data-hui-carousel-next": ""}
	if !p.Loop {
		prev["aria-disabled"] = "true"
		if len(slidesData) == 1 {
			next["aria-disabled"] = "true"
		}
	}
	return b.El("div", PartCarouselStage, internalIf(!hasContent, nil),
		b.El("button", PartCarouselPrev, internalIf(hasContent, prev), render.Text(w.Previous)),
		b.El("button", PartCarouselNext, internalIf(hasContent, next), render.Text(w.Next)),
		track,
	)
}

func carouselDotsEl(b Box, w *Strings, label string, n int) render.HTML {
	dots := make([]render.HTML, n)
	for i := range n {
		own := kv("type", "button", "aria-label", w.fill(w.CarouselGoTo, "n", i+1), "data-hui-carousel-goto", strconv.Itoa(i))
		if i == 0 {
			own["aria-current"] = "true"
		}
		dots[i] = b.El("button", PartCarouselDot, own, render.Text(w.Number(i+1)))
	}
	return b.El("nav", PartMarker, internalKV("aria-label", scrubControlBytes(label)), dots...)
}

// carouselLive is the live region's politeness at render: off while rotating, else polite.
func carouselLive(rotateMS int) string {
	if rotateMS > 0 {
		return "off"
	}
	return "polite"
}

// carouselSlidesHaveContent reports whether any slide carries the caller's content.
func carouselSlidesHaveContent(slides []CarouselSlide) bool {
	return slices.ContainsFunc(slides, func(sl CarouselSlide) bool { return sl.Content != "" })
}
