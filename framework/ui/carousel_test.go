package ui

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestCarouselRequiresSlides(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("Carousel without Slides should panic")
		}
	}()
	Carousel(CarouselConfig{Label: "x"})
}

func TestCarouselRequiresLabel(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("Carousel without Label should panic")
		}
	}()
	Carousel(CarouselConfig{Slides: []CarouselSlide{{Content: render.Text("x")}}})
}

func TestCarouselCSSRestoresTheOverlaidChrome(t *testing.T) {
	t.Parallel()
	css := carouselCSS(style.Theme{})
	// Item 18's contract: the stage is the arrows' positioning
	// context (so they centre on the track, not the dot row), the
	// arrows are round overlaid controls with a CSS chevron — not
	// underlined text links — and the dots are pip indicators with a
	// 24px hit area, not visible numbers.
	for _, want := range []string{
		// The stage must actually BE the positioning context — an
		// empty rule with the right selector positions the arrows
		// against an ancestor and the chrome quietly drifts.
		"[data-cui-comp=\"ui-carousel\"] .fui-carousel__stage {\n  /* Positioning context for the overlaid prev/next arrows, so they\n     centre on the track and cannot overlap the dot row below\n     (WCAG 2.2 target-size). The stage is also at least as tall as\n     its overlaid controls: a short track would otherwise let the\n     44px arrows poke into the dots row and clip the outer dots'\n     target envelopes. */\n  position: relative;\n  min-block-size: var(--spacing-touch-target, 44px);\n}",
		"border-radius: var(--radii-full, 9999px);",
		".fui-carousel__prev::before,",
		".fui-carousel__dot::after {",
		"inline-size: var(--ui-carousel-dot-size, 10px);",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("carouselCSS lost %q — the overlaid chrome regressed:\n%s", want, css)
		}
	}
}

func TestCarouselArrowsFollowDirection(t *testing.T) {
	t.Parallel()
	css := carouselCSS(style.Theme{})
	for _, want := range []struct{ button, angle string }{
		{"prev", "45deg"},
		{"next", "-135deg"},
	} {
		rule := `[data-cui-comp="ui-carousel"] .fui-carousel__` + want.button +
			`:dir(rtl)::before { transform: rotate(` + want.angle + `); }`
		if !strings.Contains(css, rule) {
			t.Errorf("RTL %s chevron lacks its %s rotation", want.button, want.angle)
		}
	}
}

func TestCarouselSlideRequiresContent(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("Carousel slide without Content should panic")
		}
	}()
	Carousel(CarouselConfig{Label: "x", Slides: []CarouselSlide{{}}})
}

func TestCarouselRendersRegionAndSlideRoles(t *testing.T) {
	t.Parallel()
	h := string(Carousel(CarouselConfig{
		Label: "Featured products",
		Slides: []CarouselSlide{
			{Content: render.Text("one")},
			{Content: render.Text("two")},
		},
	}))
	if !strings.Contains(h, `role="region"`) {
		t.Errorf("carousel root should be role=region:\n%s", h)
	}
	if !strings.Contains(h, `aria-roledescription="carousel"`) {
		t.Errorf("carousel root should declare roledescription=carousel:\n%s", h)
	}
	if c := strings.Count(h, `aria-roledescription="slide"`); c != 2 {
		t.Errorf("each slide should declare roledescription=slide; got %d:\n%s", c, h)
	}
}

func TestCarouselDotsByDefault(t *testing.T) {
	t.Parallel()
	h := string(Carousel(CarouselConfig{
		Label: "x",
		Slides: []CarouselSlide{
			{Content: render.Text("a")}, {Content: render.Text("b")}, {Content: render.Text("c")},
		},
	}))
	// Match the dot CLASS literal: the container class
	// "fui-carousel__dots" shares the substring otherwise.
	if c := strings.Count(h, `class="fui-carousel__dot"`); c != 3 {
		t.Errorf("expected 3 pagination dots, got %d:\n%s", c, h)
	}
	if !strings.Contains(h, `aria-current="true"`) {
		t.Errorf("first dot should be aria-current=true on initial render:\n%s", h)
	}
}

func TestCarouselNoDotsHidesPagination(t *testing.T) {
	t.Parallel()
	h := string(Carousel(CarouselConfig{
		Label:  "x",
		NoDots: true,
		Slides: []CarouselSlide{
			{Content: render.Text("a")}, {Content: render.Text("b")},
		},
	}))
	if strings.Contains(h, `class="fui-carousel__dot"`) {
		t.Errorf("NoDots=true should not emit dots:\n%s", h)
	}
}

func TestCarouselArrowsByDefault(t *testing.T) {
	t.Parallel()
	h := string(Carousel(CarouselConfig{
		Label:  "x",
		Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}},
	}))
	if !strings.Contains(h, "fui-carousel__prev") || !strings.Contains(h, "fui-carousel__next") {
		t.Errorf("Carousel should render Prev/Next by default:\n%s", h)
	}
}

func TestCarouselAutoRotateMarker(t *testing.T) {
	t.Parallel()
	h := string(Carousel(CarouselConfig{
		Label:        "x",
		AutoRotateMs: 4000,
		Slides:       []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}},
	}))
	if !strings.Contains(h, `data-hui-carousel-rotate-ms="4000"`) {
		t.Errorf("AutoRotateMs should emit data-hui-carousel-rotate-ms:\n%s", h)
	}
}

func TestCarouselLoopMarker(t *testing.T) {
	t.Parallel()
	h := string(Carousel(CarouselConfig{
		Label:  "x",
		Loop:   true,
		Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}},
	}))
	if !strings.Contains(h, `data-hui-carousel-loop`) {
		t.Errorf("Loop=true should emit data-hui-carousel-loop:\n%s", h)
	}
}

func TestCarouselVisiblePerViewClampedAndApplied(t *testing.T) {
	t.Parallel()
	h := string(Carousel(CarouselConfig{
		Label:          "x",
		VisiblePerView: 99,
		Slides:         []CarouselSlide{{Content: render.Text("a")}},
	}))
	if !strings.Contains(h, "fui-carousel--cols-8") {
		t.Errorf("VisiblePerView clamps to 8:\n%s", h)
	}
}

func TestCarouselConcurrentRenderUniqueIDs(t *testing.T) {
	t.Parallel()
	// carouselSeqCounter was a plain int, racy under concurrent renders
	// (`go test -race`). It also collided with autoID's namespace. Run
	// N parallel renders and assert every emitted id="ui-carousel-…" is
	// unique.
	const N = 32
	ids := make([]string, N)
	done := make(chan int, N)
	for i := range N {
		go func(i int) {
			h := string(Carousel(CarouselConfig{
				Label:  "x",
				Slides: []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}},
			}))
			// Extract id="ui-carousel-…" substring.
			marker := `id="ui-carousel-`
			_, after, ok := strings.Cut(h, marker)
			if !ok {
				ids[i] = ""
			} else {
				rest := after
				end := strings.Index(rest, `"`)
				ids[i] = rest[:end]
			}
			done <- i
		}(i)
	}
	for range N {
		<-done
	}
	seen := make(map[string]bool, N)
	for _, id := range ids {
		if id == "" {
			t.Fatalf("missing carousel id in render output")
		}
		if seen[id] {
			t.Fatalf("duplicate carousel id %q under concurrent render — counter is racy", id)
		}
		seen[id] = true
	}
}

func TestCarouselExtraAttrsCannotOverrideOwned(t *testing.T) {
	t.Parallel()
	h := Carousel(CarouselConfig{
		Label:  "Featured",
		Slides: []CarouselSlide{{Content: render.Text("a")}},
		ExtraAttrs: map[string]string{
			"data-test": "hook", "aria-label": "evil", "Class": "evil",
		},
	})
	root := string(h)[:strings.Index(string(h), ">")+1]
	if !strings.Contains(root, `data-test="hook"`) {
		t.Errorf("root missing data-test:\n%s", root)
	}
	if !strings.Contains(root, `aria-label="Featured"`) {
		t.Errorf("region label lost its framework value:\n%s", root)
	}
	for _, banned := range []string{"evil", `role="presentation"`} {
		if strings.Contains(root, banned) {
			t.Errorf("owned attr overridden by ExtraAttrs (%q):\n%s", banned, root)
		}
	}
	if !strings.Contains(root, `role="region"`) {
		t.Errorf("region role lost:\n%s", root)
	}
}

// The controls are buttons the module answers: with no script nothing
// would, so they are not drawn; each control and the track take
// touch-action manipulation; the pause glyph flips on aria-pressed; an
// arrow at a finite end dims on aria-disabled; and the rotation button
// sits at the end of the dot row.
func TestCarouselCSSControlsContract(t *testing.T) {
	t.Parallel()
	css := carouselCSS(style.Theme{})
	for _, want := range []string{
		"@media (scripting: none) {\n  [data-cui-comp=\"ui-carousel\"] :is(.fui-carousel__prev, .fui-carousel__next, .fui-carousel__dots, .fui-carousel__pause) { display: none; }",
		"scrollbar-width: thin;\n  touch-action: manipulation;",
		"cursor: pointer;\n  touch-action: manipulation;\n  transition:",
		"background: transparent;\n  cursor: pointer;\n  touch-action: manipulation;\n  font-size: 0;",
		"color: var(--color-text-muted, #52525B);\n  cursor: pointer;\n  touch-action: manipulation;",
		".fui-carousel__pause[aria-pressed=\"true\"]::before {",
		":is(.fui-carousel__prev, .fui-carousel__next)[aria-disabled=\"true\"] {",
		"[data-cui-comp=\"ui-carousel\"] > .fui-carousel__pause { grid-column: 3; justify-self: end; }",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("carouselCSS lacks %q", want)
		}
	}
}

func TestCarouselAutoRotateDrawsThePauseButton(t *testing.T) {
	t.Parallel()
	h := string(Carousel(CarouselConfig{
		Label:        "x",
		AutoRotateMs: 4000,
		Slides:       []CarouselSlide{{Content: render.Text("a")}, {Content: render.Text("b")}},
	}))
	if !strings.Contains(h, `class="fui-carousel__pause"`) || !strings.Contains(h, `>Pause slides</button>`) {
		t.Errorf("a rotating carousel lacks its pause button:\n%s", h)
	}
}
