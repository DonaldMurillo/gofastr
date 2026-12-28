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
	p, id, trackID := prepareCarousel(p)
	w := p.Strings.readOnly()
	b := p.Parts.Box(s)

	rootAttrs := carouselRootAttrs(p, w, id)
	slides := carouselSlideEls(b, p, w)
	status := w.fill(w.CarouselSlide, "n", 1, "total", len(p.Slides))
	hasContent := carouselSlidesHaveContent(p.Slides)
	track := carouselTrackEl(b, p, w, trackID, status, slides)

	children := []render.HTML{
		carouselStageEl(b, p, w, track, hasContent),
		b.El("span", PartVisuallyHidden, Internal(html.Attrs{
			"aria-live":              carouselLive(p.AutoRotateMS),
			"aria-atomic":            "true",
			"data-hui-carousel-live": "",
		}), render.Text(status)),
	}
	if !p.NoDots {
		children = append(children, carouselDotsEl(b, p, w))
	}
	if p.AutoRotateMS > 0 {
		children = append(children, b.El("button", PartCarouselPause, carouselArrowAttrs(hasContent, html.Attrs{
			"type":                    "button",
			"aria-pressed":            "false",
			"data-hui-carousel-pause": "",
		}), render.Text(w.CarouselPause)))
	}
	return b.El("div", PartRoot, rootAttrs, children...)
}

func prepareCarousel(p CarouselProps) (CarouselProps, string, string) {
	checkLabel("Carousel", "Label", p.Label)
	if len(p.Slides) == 0 {
		panic("headless: Carousel requires at least one slide — an empty track is not a carousel")
	}
	if p.AutoRotateMS < 0 {
		panic("headless: Carousel AutoRotateMS " + strconv.Itoa(p.AutoRotateMS) + " is negative — a rotation ahead of the clock is not a rotation")
	}
	if p.VisiblePerView < 0 {
		panic("headless: Carousel VisiblePerView " + strconv.Itoa(p.VisiblePerView) + " is negative — a viewport narrower than nothing is not a viewport")
	}
	if p.VisiblePerView == 0 {
		p.VisiblePerView = 1
	}
	p.VisiblePerView = min(p.VisiblePerView, 8)
	family := []string{"-track"}
	for i, sl := range p.Slides {
		if sl.ID == "" {
			family = append(family, "-track-slide-"+strconv.Itoa(i))
		} else {
			render.ReserveID(p.Ctx, sl.ID)
		}
	}
	id := p.ID
	if id == "" {
		id = render.UniqueID(p.Ctx, "hui-carousel-"+menuShortHash(p.Label), family...)
	} else {
		render.ReserveID(p.Ctx, id, family...)
	}
	trackID := id + "-track"
	p.Slides = slices.Clone(p.Slides)
	ids := make([]string, 0, len(p.Slides))
	for i := range p.Slides {
		if p.Slides[i].ID == "" {
			p.Slides[i].ID = trackID + "-slide-" + strconv.Itoa(i)
		}
		checkFragmentID("Carousel slide", "ID", p.Slides[i].ID)
		ids = append(ids, p.Slides[i].ID)
	}
	checkNoDuplicateIDs("Carousel", ids)
	return p, id, trackID
}

func carouselRootAttrs(p CarouselProps, w *Strings, id string) html.Attrs {
	rootAttrs := Merge(Safe(p.ExtraAttrs, "role", "aria-roledescription"), html.Attrs{
		"role":                 "region",
		"aria-roledescription": w.CarouselRole,
		"aria-label":           scrubControlBytes(p.Label),
		"id":                   id,
	})
	Mark(rootAttrs, "data-hui-carousel")
	if p.AutoRotateMS > 0 {
		rootAttrs["data-hui-carousel-rotate-ms"] = strconv.Itoa(p.AutoRotateMS)
	}
	if p.Loop {
		Mark(rootAttrs, "data-hui-carousel-loop")
	}
	return rootAttrs
}

func carouselSlideEls(b Box, p CarouselProps, w *Strings) []render.HTML {
	slides := make([]render.HTML, 0, len(p.Slides))
	for i, sl := range p.Slides {
		label := sl.Label
		if label == "" {
			label = w.fill(w.CarouselSlide, "n", i+1, "total", len(p.Slides))
		}
		own := html.Attrs{
			"id":                   sl.ID,
			"role":                 "group",
			"aria-roledescription": w.CarouselSlideRole,
			"aria-label":           scrubControlBytes(label),
		}
		if i == 0 {
			own["aria-current"] = "true"
		}
		slides = append(slides, b.El("div", PartCarouselSlide, own, sl.Content))
	}
	return slides
}

func carouselTrackEl(b Box, p CarouselProps, w *Strings, trackID, status string, slides []render.HTML) render.HTML {
	trackAttrs := Attrs(map[string]string{
		"id":       trackID,
		"tabindex": "0",
	})
	Mark(trackAttrs, "data-hui-carousel-track")
	trackAttrs["data-hui-carousel-status"] = status
	trackAttrs["data-hui-carousel-status-fmt"] = w.CarouselSlide + "|" + strconv.Itoa(len(p.Slides))
	return b.El("div", PartCarouselTrack, trackAttrs, slides...)
}

func carouselArrowAttrs(hasContent bool, a html.Attrs) html.Attrs {
	if hasContent {
		return Internal(a)
	}
	return a
}

func carouselStageEl(b Box, p CarouselProps, w *Strings, track render.HTML, hasContent bool) render.HTML {
	var stage []render.HTML
	if !p.NoArrows {
		prev := html.Attrs{"type": "button", "data-hui-carousel-prev": ""}
		next := html.Attrs{"type": "button", "data-hui-carousel-next": ""}
		if !p.Loop {
			prev["aria-disabled"] = "true"
			if len(p.Slides) == 1 {
				next["aria-disabled"] = "true"
			}
		}
		stage = append(stage,
			b.El("button", PartCarouselPrev, carouselArrowAttrs(hasContent, prev), render.Text(w.Previous)),
			b.El("button", PartCarouselNext, carouselArrowAttrs(hasContent, next), render.Text(w.Next)),
		)
	}
	stage = append(stage, track)
	stageOwn := html.Attrs(nil)
	if !hasContent {
		stageOwn = Internal(nil)
	}
	return b.El("div", PartCarouselStage, stageOwn, stage...)
}

func carouselDotsEl(b Box, p CarouselProps, w *Strings) render.HTML {
	dots := make([]render.HTML, 0, len(p.Slides))
	for i := range p.Slides {
		own := html.Attrs{
			"type":                   "button",
			"aria-label":             w.fill(w.CarouselGoTo, "n", i+1),
			"data-hui-carousel-goto": strconv.Itoa(i),
		}
		if i == 0 {
			own["aria-current"] = "true"
		}
		dots = append(dots, b.El("button", PartCarouselDot, own, render.Text(w.Number(i+1))))
	}
	return b.El("nav", PartMarker, Internal(html.Attrs{
		"aria-label": scrubControlBytes(p.Label),
	}), dots...)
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
	for _, sl := range slides {
		if sl.Content != "" {
			return true
		}
	}
	return false
}
