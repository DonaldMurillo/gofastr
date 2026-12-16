package ui

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	xhtml "golang.org/x/net/html"
)

// RatingDisplayConfig configures a read-only Rating.
type RatingDisplayConfig struct {
	// Value is the score shown, 0..Max. Fractional values (such as 4.8
	// or 3.3) partially fill the boundary glyph.
	Value float64
	// Max is the number of glyphs. Defaults to 5.
	Max int
	// Label is the accessible name. Defaults to Strings.RatingChoice.
	Label string
	// Shape picks a bundled glyph; ignored when Icon is set.
	Shape RatingShape
	// Icon replaces the bundled glyph in every slot; draw it in
	// currentColor so the filled portion inherits the rating color.
	// Because Icon is repeated once per slot (and twice in a partial slot),
	// custom SVGs must not contain id attributes.
	Icon       render.HTML
	Size       RatingSize
	Ctx        context.Context
	ID         string
	Class      string
	ExtraAttrs html.Attrs
}

var ratingDisplayStyle = registry.RegisterStyle("ui-rating-display", ratingDisplayCSS)

func validateRatingDisplay(cfg RatingDisplayConfig) int {
	maxVal := cfg.Max
	if maxVal == 0 {
		maxVal = 5
	}
	if maxVal < 1 {
		panic("ui: Rating Max must be at least 1")
	}
	if math.IsNaN(cfg.Value) || math.IsInf(cfg.Value, 0) || cfg.Value < 0 || cfg.Value > float64(maxVal) {
		panic(fmt.Sprintf("ui: Rating Value %g is outside 0..%d", cfg.Value, maxVal))
	}
	switch cfg.Shape {
	case RatingShapeStar, RatingShapeHeart, RatingShapeThumb,
		RatingShapeFire, RatingShapeDiamond, RatingShapeCircle,
		RatingShapeSquare:
	default:
		panic("ui: Rating unknown Shape " + string(cfg.Shape) +
			`. Pick one of: "" (star), heart, thumb, fire, diamond, circle, square`)
	}
	switch cfg.Size {
	case RatingSizeDefault, RatingSizeSmall, RatingSizeLarge:
	default:
		panic("ui: Rating unknown Size " + string(cfg.Size) +
			`. Pick one of: "" (default), small, large`)
	}
	if ratingIconHasID(cfg.Icon) {
		panic("ui: Rating Icon must not contain id attributes (the icon repeats per slot)")
	}
	return maxVal
}

func ratingIconHasID(icon render.HTML) bool {
	if icon == "" {
		return false
	}
	z := xhtml.NewTokenizer(strings.NewReader(string(icon)))
	for {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			return false
		}
		if tt != xhtml.StartTagToken && tt != xhtml.SelfClosingTagToken {
			continue
		}
		for {
			k, _, more := z.TagAttr()
			if string(k) == "id" {
				return true
			}
			if !more {
				break
			}
		}
	}
}

func ratingPartialIcon(shape RatingShape, frac float64) render.HTML {
	body := ratingIconBody(shape)
	wf := math.Round(frac*2400) / 100
	xf := math.Round((24-wf)*100) / 100
	w := strconv.FormatFloat(wf, 'f', -1, 64)
	x := strconv.FormatFloat(xf, 'f', -1, 64)
	return render.Raw(
		`<svg viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg">` +
			`<g fill="currentColor">` + body + `</g>` +
			`<svg x="0" y="0" width="` + w + `" height="24" viewBox="0 0 ` + w + ` 24" class="fui-rating-display__fill fui-rating-display__fill--ltr"><g fill="currentColor">` + body + `</g></svg>` +
			`<svg x="` + x + `" y="0" width="` + w + `" height="24" viewBox="` + x + ` 0 ` + w + ` 24" class="fui-rating-display__fill fui-rating-display__fill--rtl"><g fill="currentColor">` + body + `</g></svg>` +
			`</svg>`,
	)
}

func ratingDisplayGlyph(cfg RatingDisplayConfig, glyph render.HTML, frac float64) render.HTML {
	var ownedAttrs html.Attrs
	if cfg.Icon == "" {
		ownedAttrs = html.Attrs{"data-cui-internal": ""}
	}
	if frac >= 0.99 {
		return html.Span(html.TextConfig{Class: "fui-rating-display__glyph is-on", ExtraAttrs: ownedAttrs}, glyph)
	}
	if frac <= 0.01 {
		return html.Span(html.TextConfig{Class: "fui-rating-display__glyph", ExtraAttrs: ownedAttrs}, glyph)
	}
	if cfg.Icon == "" {
		return html.Span(html.TextConfig{
			Class:      "fui-rating-display__glyph is-partial",
			ExtraAttrs: ownedAttrs,
		}, ratingPartialIcon(cfg.Shape, frac))
	}
	pct := min(max(int(math.Round(frac*10))*10, 10), 90)
	return html.Span(html.TextConfig{
		Class: "fui-rating-display__glyph is-partial is-custom",
	}, glyph, html.Span(html.TextConfig{
		Class:      "fui-rating-display__overlay",
		ExtraAttrs: html.Attrs{"data-fill": strconv.Itoa(pct)},
	}, glyph))
}

// Rating renders a score as a row of glyphs: a testimonial's five
// stars, a product card's average (including fractional scores such as
// 4.8 or 3.3). It is one image with an accessible name, not a form
// control; use RatingInput to collect a score.
func Rating(cfg RatingDisplayConfig) render.HTML {
	maxVal := validateRatingDisplay(cfg)

	label := cfg.Label
	if label == "" {
		var n any = cfg.Value
		if math.Trunc(cfg.Value) == cfg.Value {
			n = int(cfg.Value)
		}
		label = i18n.FillContext(cfg.Ctx, StringsFor(cfg.Ctx).RatingChoice, map[string]any{"n": n, "max": maxVal})
	}
	cls := []string{"fui-rating-display"}
	if cfg.Icon == "" && cfg.Shape != RatingShapeStar {
		cls = append(cls, "fui-rating--"+string(cfg.Shape))
	}
	if cfg.Size != RatingSizeDefault {
		cls = append(cls, "fui-rating-display--"+string(cfg.Size))
	}
	if cfg.Class != "" {
		cls = append(cls, cfg.Class)
	}

	glyph := cfg.Icon
	if glyph == "" {
		glyph = render.Raw(ratingIcon(cfg.Shape))
	}
	glyphs := make([]render.HTML, 0, maxVal)
	for i := 1; i <= maxVal; i++ {
		frac := min(max(cfg.Value-float64(i-1), 0), 1)
		glyphs = append(glyphs, ratingDisplayGlyph(cfg, glyph, frac))
	}

	attrs := headless.Safe(cfg.ExtraAttrs, "role", "aria-label", "data-value")
	attrs["role"] = "img"
	attrs["aria-label"] = label
	attrs["data-value"] = strconv.FormatFloat(cfg.Value, 'f', -1, 64)

	return ratingDisplayStyle.WrapHTML(html.Span(html.TextConfig{
		Class:      strings.Join(cls, " "),
		ID:         cfg.ID,
		ExtraAttrs: attrs,
	}, glyphs...))
}

func ratingDisplayCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-rating-display"] {
  --_rating-display-glyph: var(--ui-rating-glyph, 16px);
  display: inline-flex;
  align-items: center;
  gap: var(--spacing-xs, 2px);
  inline-size: fit-content;
  line-height: 0;
}
[data-cui-comp="ui-rating-display"].fui-rating-display--small { --ui-rating-glyph: 12px; }
[data-cui-comp="ui-rating-display"].fui-rating-display--large { --ui-rating-glyph: 24px; }
[data-cui-comp="ui-rating-display"].fui-rating--heart,
[data-cui-comp="ui-rating-display"].fui-rating--fire { --_rating-shape-color: var(--color-danger, #B91C1C); }
[data-cui-comp="ui-rating-display"].fui-rating--thumb { --_rating-shape-color: var(--color-primary, #18181B); }
[data-cui-comp="ui-rating-display"].fui-rating--diamond { --_rating-shape-color: var(--color-info, #1D4ED8); }
[data-cui-comp="ui-rating-display"] .fui-rating-display__glyph {
  display: inline-flex;
  color: var(--color-border, #E4E4E7);
}
[data-cui-comp="ui-rating-display"] .fui-rating-display__glyph.is-on,
[data-cui-comp="ui-rating-display"] .fui-rating-display__fill,
[data-cui-comp="ui-rating-display"] .fui-rating-display__overlay {
  /* Amber-600 unset, not --color-warning: the warning token is tuned
     dark for text on a chip and paints a star brown. The default lives
     in the fallback, not on the root, so a page or theme that sets
     --ui-rating-color on an ancestor reaches every rating under it; a
     shape's own colour is the default beneath it. */
  color: var(--ui-rating-color, var(--_rating-shape-color, #D97706));
}
[data-cui-comp="ui-rating-display"] .fui-rating-display__glyph > svg,
[data-cui-comp="ui-rating-display"] .fui-rating-display__overlay > svg {
  inline-size: var(--_rating-display-glyph);
  block-size: var(--_rating-display-glyph);
  flex: none;
}
[data-cui-comp="ui-rating-display"] .fui-rating-display__fill--rtl,
[data-cui-comp="ui-rating-display"]:dir(rtl) .fui-rating-display__fill--ltr {
  display: none;
}
[data-cui-comp="ui-rating-display"]:dir(rtl) .fui-rating-display__fill--rtl {
  display: inline;
}
[data-cui-comp="ui-rating-display"] .fui-rating-display__glyph.is-custom {
  position: relative;
}
[data-cui-comp="ui-rating-display"] .fui-rating-display__overlay {
  position: absolute;
  inset-block: 0;
  inset-inline-start: 0;
  display: inline-flex;
  overflow: hidden;
}
[data-cui-comp="ui-rating-display"] .fui-rating-display__overlay[data-fill="10"] { inline-size: 10%; }
[data-cui-comp="ui-rating-display"] .fui-rating-display__overlay[data-fill="20"] { inline-size: 20%; }
[data-cui-comp="ui-rating-display"] .fui-rating-display__overlay[data-fill="30"] { inline-size: 30%; }
[data-cui-comp="ui-rating-display"] .fui-rating-display__overlay[data-fill="40"] { inline-size: 40%; }
[data-cui-comp="ui-rating-display"] .fui-rating-display__overlay[data-fill="50"] { inline-size: 50%; }
[data-cui-comp="ui-rating-display"] .fui-rating-display__overlay[data-fill="60"] { inline-size: 60%; }
[data-cui-comp="ui-rating-display"] .fui-rating-display__overlay[data-fill="70"] { inline-size: 70%; }
[data-cui-comp="ui-rating-display"] .fui-rating-display__overlay[data-fill="80"] { inline-size: 80%; }
[data-cui-comp="ui-rating-display"] .fui-rating-display__overlay[data-fill="90"] { inline-size: 90%; }`
}
