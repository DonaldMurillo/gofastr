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
		Strings:      stringsForReadOnly(ctx),
	}, bannerClasses.get()))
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

var bannerClasses = lazyClasses{fn: func() headless.Classes {
	return headless.Classes{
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
}}

var bannerStyle = registry.LazyStyle{Name: "ui-banner", CSS: bannerCSS}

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
	return staticCSS("banner.css")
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
