package ui

import (
	"context"
	"hash/fnv"
	"net/http"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

const bannerDismissCookiePrefix = "gofastr.banner-dismiss."

// BannerVariant picks the color / icon family.
type BannerVariant string

const (
	BannerInfo    BannerVariant = ""
	BannerSuccess BannerVariant = "success"
	BannerWarn    BannerVariant = "warn"
	BannerDanger  BannerVariant = "danger"
)

// BannerConfig configures a Banner.
type BannerConfig struct {
	// Title is the bold lead-in (required).
	Title string
	// Body is the supporting text (optional).
	Body string
	// Variant picks color + role. Defaults to BannerInfo.
	Variant BannerVariant
	// Strip renders a full-width announcement with square edges and inline copy.
	Strip bool
	// Dismissible adds a dismiss button. With DismissID set, a dismissed
	// Banner whose Ctx carries the request renders nothing.
	Dismissible bool
	DismissID   string
	// Action is an optional call-to-action beside the body.
	Action render.HTML
	// ID names the banner when DismissID is empty; Class joins the root's classes.
	ID    string
	Class string
	// ExtraAttrs forwards attributes to the root; class, id, data-cui-*, role and aria-live are dropped.
	ExtraAttrs html.Attrs
	// Ctx resolves the dismiss label and carries the request; nil uses English.
	Ctx context.Context
}

// Banner renders a persistent page-status strip, role=status in every tone.
func Banner(cfg BannerConfig) render.HTML {
	if cfg.Title == "" {
		panic("ui: Banner requires Title")
	}
	tone := string(cfg.Variant)
	if cfg.Variant == BannerWarn {
		tone = "warning"
	}
	switch cfg.Variant {
	case BannerInfo, BannerSuccess, BannerWarn, BannerDanger:
	default:
		panic("ui: Banner unknown Variant " + string(cfg.Variant) +
			`. Pick one of: "" (info), success, warn, danger`)
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.DismissID != "" {
		if r := app.RequestFromContext(ctx); r != nil && bannerDismissed(r, cfg.DismissID) {
			return render.HTML("")
		}
	}

	dismiss := cfg.Dismissible
	if cfg.Strip {
		cfg.Class += " fui-banner--strip"
	}
	return bannerStyle.WrapHTML(headless.SystemBanner(headless.SystemBannerProps{
		ID:           orDefaultStr(orDefaultStr(cfg.DismissID, cfg.ID), bannerIdentity(cfg)),
		Icon:         headless.Own(render.HTML(bannerIcon(cfg.Variant))),
		Tone:         tone,
		Title:        cfg.Title,
		Text:         cfg.Body,
		Action:       cfg.Action,
		Dismiss:      &dismiss,
		DismissLabel: i18nui.BannerDismiss.Text(ctx),
		Shown:        true,
		ExtraAttrs:   headless.Safe(cfg.ExtraAttrs, "role", "aria-live"),
		Parts:        bannerRootParts(cfg.Class),
		DOMID:        cfg.ID,
		Strings:      StringsFor(ctx),
	}, bannerClasses))
}

func bannerRootParts(class string) headless.Parts {
	if class == "" {
		return headless.Parts{}
	}
	return headless.Parts{Attrs: headless.PartAttrs{headless.PartRoot: {"class": class}}}
}

// bannerDismissed reads the raw Cookie header: the module's
// encodeURIComponent name may hold ( or ), which net/http drops as an
// invalid cookie name.
func bannerDismissed(r *http.Request, id string) bool {
	name := bannerDismissCookiePrefix + encodeURIComponent(id)
	for _, line := range r.Header.Values("Cookie") {
		for pair := range strings.SplitSeq(line, ";") {
			if k, v, ok := strings.Cut(strings.TrimSpace(pair), "="); ok && k == name && v == "1" {
				return true
			}
		}
	}
	return false
}

func encodeURIComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

func orDefaultStr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

var bannerClasses = headless.Classes{
	headless.PartRoot:           "fui-banner",
	headless.PartVisuallyHidden: "fui-visually-hidden",
	headless.PartIcon:           "fui-banner__icon",
	headless.PartTitle:          "fui-banner__title",
	headless.PartText:           "fui-banner__body",
	headless.PartActions:        "fui-banner__action",
	headless.PartDismiss:        "fui-banner__dismiss",

	"root--info":    "fui-banner--info",
	"root--success": "fui-banner--success",
	"root--warning": "fui-banner--warn",
	"root--danger":  "fui-banner--danger",
}

var bannerStyle = registry.RegisterStyle("ui-banner", bannerCSS)

func bannerIcon(v BannerVariant) string {
	name := "info"
	switch v {
	case BannerSuccess:
		name = "check"
	case BannerWarn:
		name = "warning"
	case BannerDanger:
		name = "danger"
	}
	return string(Icon(name, IconConfig{Size: "20"}))
}

func bannerCSS(_ style.Theme) string {
	return `[data-cui-comp="ui-banner"] {
  container: fui-banner / inline-size;
  contain-intrinsic-inline-size: 24rem;
  inline-size: 100%;
  display: grid;
  grid-template-columns: auto minmax(0, 1fr) auto auto;
  column-gap: var(--spacing-md, 8px);
  row-gap: var(--spacing-xs, 2px);
  align-items: start;
  padding: calc(var(--spacing-sm, 4px) * 3) var(--spacing-lg, 16px);
  /* The variant tints the hairline; a full-strength ring shouts. */
  border: var(--stroke-thin, 1px) solid color-mix(in oklab, var(--ui-banner-accent, var(--color-info, #1D4ED8)) 35%, var(--color-border, #E4E4E7));
  border-radius: var(--radii-lg, 10px);
  background: var(--color-surface, #FFFFFF);
  color: var(--color-text, #09090B);
}
[data-cui-comp="ui-banner"] .fui-visually-hidden {
  position: absolute;
  inline-size: 1px;
  block-size: 1px;
  padding: 0;
  margin: -1px;
  overflow: clip;
  clip-path: inset(50%);
  white-space: nowrap;
}
/* SystemBanner's parts are the banner's own children: the icon and
   the controls span both rows, the title sits over the body. */
[data-cui-comp="ui-banner"] .fui-banner__icon {
  grid-column: 1;
  grid-row: 1 / span 2;
  display: inline-flex;
  color: var(--color-info, #1D4ED8);
  margin-top: var(--spacing-xs, 2px);
}
[data-cui-comp="ui-banner"] .fui-banner__title {
  grid-column: 2;
  grid-row: 1;
  min-width: 0;
  margin: 0;
  font-weight: var(--font-weight-semibold);
  font-size: var(--text-sm, 0.875rem);
}
[data-cui-comp="ui-banner"] .fui-banner__body {
  grid-column: 2;
  grid-row: 2;
  min-width: 0;
  margin: 0;
  color: var(--color-text-muted, #52525B);
  font-size: var(--text-sm, 0.875rem);
  line-height: var(--leading-normal, 1.5);
}
[data-cui-comp="ui-banner"] .fui-banner__action {
  grid-column: 3;
  grid-row: 1 / span 2;
  display: inline-flex;
  align-items: center;
}
[data-cui-comp="ui-banner"] .fui-banner__dismiss {
  grid-column: 4;
  grid-row: 1 / span 2;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  /* WCAG 2.5.5 — even the dismiss X needs the 44px tap floor. */
  min-block-size: var(--spacing-touch-target, 44px);
  min-inline-size: var(--spacing-touch-target, 44px);
  background: transparent;
  border: 0;
  color: var(--color-text-muted, #52525B);
  cursor: pointer;
  font-size: var(--text-lg, 1.125rem);
  line-height: 1;
  border-radius: var(--radii-sm, 6px);
  margin-block: calc(var(--spacing-md, 8px) * -1);
  margin-inline: 0 calc(var(--spacing-md, 8px) * -1);
}
[data-cui-comp="ui-banner"] .fui-banner__dismiss:hover {
  background: var(--color-surface-soft, #F4F4F5);
  color: var(--color-text, #09090B);
}
[data-cui-comp="ui-banner"] .fui-banner__dismiss:focus-visible {
  outline: var(--stroke-focus, 2px) solid var(--color-text-subtle);
  outline-offset: var(--stroke-focus-offset, 2px);
}
/* A phone has no room for four columns: the copy ends up the
   narrowest of them. Below 30rem the action drops under the body and
   the dismiss spans the whole stack. */
@container fui-banner (inline-size <= 30rem) {
  [data-cui-comp="ui-banner"] :is(.fui-banner__title, .fui-banner__body, .fui-banner__action) { grid-column: 2 / 4; }
  [data-cui-comp="ui-banner"] .fui-banner__action {
    grid-row: 3;
  }
  [data-cui-comp="ui-banner"] .fui-banner__dismiss {
    grid-row: 1 / span 3;
  }
}

/* Variants — use the full outline + icon, avoiding a decorative side stripe. */
.fui-banner--success { --ui-banner-accent: var(--color-success, #166534); }
.fui-banner--success .fui-banner__icon { color: var(--color-success, #166534); }
.fui-banner--warn { --ui-banner-accent: var(--color-warning, #854D0E); }
.fui-banner--warn .fui-banner__icon { color: var(--color-warning, #854D0E); }
.fui-banner--danger { --ui-banner-accent: var(--color-danger, #B91C1C); }
.fui-banner--danger .fui-banner__icon { color: var(--color-danger, #B91C1C); }
:where([data-cui-comp="ui-banner"]).fui-banner--strip { display: block; text-align: center; font-size: var(--text-sm); line-height: var(--leading-normal, 1.5); border: 0; border-radius: 0; background: var(--color-surface-soft); padding: var(--spacing-sm) var(--spacing-lg); }
[data-cui-comp="ui-banner"].fui-banner--strip .fui-banner__icon { display: none; }
[data-cui-comp="ui-banner"].fui-banner--strip :is(.fui-banner__title, .fui-banner__body, .fui-banner__action) { display: inline; font-size: inherit; margin-inline-end: var(--spacing-sm); }
/* A form in a strip sits on the text's line, its button at its own width. */
[data-cui-comp="ui-banner"].fui-banner--strip .fui-banner__action > form { display: inline-grid; vertical-align: middle; margin-inline-start: var(--spacing-md); }

/* Hidden state for runtime dismiss. */
[data-cui-comp="ui-banner"][hidden] { display: none; }`
}

func bannerIdentity(cfg BannerConfig) string {
	return "banner-" + textHash(string(cfg.Variant), cfg.Title, cfg.Body)
}

// textHash is a short, stable name for a list of strings.
func textHash(parts ...string) string {
	h := fnv.New64a()
	for _, s := range parts {
		h.Write([]byte(strconv.Itoa(len(s))))
		h.Write([]byte{':'})
		h.Write([]byte(s))
	}
	return strconv.FormatUint(h.Sum64(), 36)
}
