package headless

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Toast parts.
const (
	PartToastToneWord Part = "toast-tone-word"
	// PartToastItem is the stack row wrapping one runtime-built toast; only ToastTemplate draws it.
	PartToastItem Part = "toast-item"
	// PartToastAction is a runtime toast's action button; only ToastTemplate draws it.
	PartToastAction Part = "toast-action"
)

// ToastProps configures one toast.
type ToastProps struct {
	// Tone is info (the default), success, warning or danger; the tone word says it to a reader.
	Tone string
	// Icon is a decorative glyph, hidden from readers.
	Icon render.HTML
	// Title is the headline and Body the detail; one of them is required.
	Title string
	Body  string
	// DismissHref makes the toast dismissable through a link with a real href; it requires Island.
	DismissHref  string
	DismissLabel string
	// TTLMS is the runtime lifetime in milliseconds; zero stays until dismissed.
	TTLMS int
	// Live is polite by default; LiveAssertive renders role=alert.
	Live Live

	// Island is where the dismiss goes with script.
	Island Island

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings
}

func toneWord(tone string, w *Strings) string {
	switch tone {
	case "success":
		return w.ToneSuccess
	case "warning":
		return w.ToneWarning
	case "danger":
		return w.ToneDanger
	default:
		return w.ToneInfo
	}
}

// Toast renders one notification row.
func Toast(p ToastProps, s Classes) render.HTML {
	validateToastProps(p)
	title, body := scrubControlBytes(p.Title), scrubControlBytes(p.Body)
	w, b := p.Strings.readOnly(), p.Parts.Box(s)
	role := "status"
	if p.Live == LiveAssertive {
		role = "alert"
	}
	own := Mark(putKV(rootAttrs(p.ExtraAttrs, p.ID, "role"), "class", s.Variant(PartRoot, p.Tone), "role", role), "data-hui-toast")
	if p.TTLMS > 0 {
		own["data-hui-toast-ttl-ms"] = strconv.Itoa(p.TTLMS)
	}
	var toneEl, iconEl, titleEl, bodyEl render.HTML
	if p.Tone != "" {
		toneEl = b.El("span", PartToastToneWord, Internal(nil), render.Text(toneWord(p.Tone, w)+": "))
	}
	if p.Icon != "" {
		iconEl = b.El("span", PartIcon, internalIf(ownedSlot(p.Icon), kv("aria-hidden", "true")), p.Icon)
	}
	if title != "" {
		titleEl = b.El("span", PartTitle, Internal(nil), render.Text(title))
	}
	if body != "" {
		bodyEl = b.El("span", PartBody, Internal(nil), render.Text(body))
	}
	return b.El("div", PartRoot, own, toneEl, iconEl, titleEl, bodyEl, toastDismissEl(b, w, p, title, body))
}

func validateToastProps(p ToastProps) {
	if p.Title == "" && p.Body == "" {
		panic("headless: Toast requires Title or Body — a notification that says nothing is decoration pretending to be news")
	}
	switch p.Tone {
	case "", "info", "success", "warning", "danger":
	default:
		panic("headless: Toast Tone " + strconv.Quote(p.Tone) + ` is not one of: "" (info), info, success, warning, danger`)
	}
	switch p.Live {
	case LiveOff, LivePolite, LiveAssertive:
	default:
		panic("headless: Toast Live " + strconv.Quote(string(p.Live)) + ` is not one of: "" (polite), polite, assertive`)
	}
	checkNonNegative("Toast", "TTLMS", p.TTLMS, "a lifetime before the toast exists is no lifetime")
	if p.TTLMS > math.MaxInt32 {
		panic("headless: Toast TTLMS " + strconv.Itoa(p.TTLMS) + " is past the timer's range — 0 is the lifetime without end")
	}
}

func toastDismissEl(b Box, w *Strings, p ToastProps, title, body string) render.HTML {
	if p.DismissHref == "" {
		return ""
	}
	requireIsland("Toast with DismissHref", p.Island)
	if urlsafe.CleanAnchor(p.DismissHref) == "" {
		panic("headless: Toast DismissHref " + strconv.Quote(p.DismissHref) + " is not a URL the anchor policy allows")
	}
	label := orDefault(p.DismissLabel, w.fill(w.DismissTitled, "title", orDefault(title, body)))
	return b.El("a", PartDismiss, Internal(Merge(html.Attrs{
		"href": p.DismissHref, "aria-label": label, "data-hui-toast-dismiss": "",
	}, p.Island.attrs(p.DismissHref, "GET"))), render.Text("×"))
}

// ToastTemplateProps configures the inert <template> the headless-feedback
// module clones for the toasts it builds at runtime.
type ToastTemplateProps struct {
	// Glyphs are the decorative icons per tone and per Variants name.
	Glyphs map[string]string
	// Variants are variant names beyond the four tones; each matches [a-z0-9-] and is not a tone.
	Variants []string
	// StyleName is the registered style the cloned row loads, rendered as data-cui-comp.
	StyleName string

	Parts   Parts
	Strings *Strings
}

type toastVariant struct {
	Class string `json:"class"`
	Glyph string `json:"glyph"`
}

var toastVariantRe = lazyre.Pattern{Expr: `^[a-z0-9][a-z0-9-]*$`}

var styleNameRe = lazyre.Pattern{Expr: `^[a-zA-Z0-9_:.-]+$`}

// toastWordAttrs carries the dismiss label and the tone words a toast says,
// on the stack for the server-rendered rows and on the template for the
// module-cloned ones.
func toastWordAttrs(w *Strings) html.Attrs {
	return html.Attrs{
		"data-hui-toast-dismiss-label": w.DismissTitled,
		"data-hui-toast-tone-info":     w.ToneInfo,
		"data-hui-toast-tone-success":  w.ToneSuccess,
		"data-hui-toast-tone-warning":  w.ToneWarning,
		"data-hui-toast-tone-danger":   w.ToneDanger,
	}
}

// ToastTemplate renders the row template, every part the module fills present and empty.
func ToastTemplate(p ToastTemplateProps, s Classes) render.HTML {
	w, b := p.Strings.readOnly(), p.Parts.Box(s)
	rootOwn := Mark(html.Attrs{}, "data-hui-toast")
	if p.StyleName != "" {
		if !styleNameRe.MatchString(p.StyleName) {
			panic("headless: ToastTemplate StyleName " + strconv.Quote(p.StyleName) + " is not a sheet name")
		}
		rootOwn["data-cui-comp"] = p.StyleName
	}
	row := b.El("div", PartRoot, rootOwn,
		b.El("span", PartToastToneWord, Mark(Internal(nil), "data-hui-toast-tone")),
		b.El("span", PartIcon, Mark(internalKV("aria-hidden", "true"), "data-hui-toast-icon")),
		b.El("span", PartTitle, Mark(Internal(nil), "data-hui-toast-title")),
		b.El("span", PartBody, Mark(Internal(nil), "data-hui-toast-body")),
		b.El("button", PartToastAction, Mark(internalKV("type", "button"), "data-hui-toast-action", "hidden")),
		b.El("button", PartDismiss, Mark(internalKV("type", "button"), "data-hui-toast-dismiss"), render.Text("×")),
	)
	item := b.El("div", PartToastItem, Mark(Internal(nil), "data-hui-toast-item"), row)
	attrs := Merge(html.Attrs{
		"data-hui-toast-template":   "",
		"data-hui-toast-glyph-info": p.Glyphs["info"], "data-hui-toast-glyph-success": p.Glyphs["success"],
		"data-hui-toast-glyph-warning": p.Glyphs["warning"], "data-hui-toast-glyph-danger": p.Glyphs["danger"],
		"data-hui-toast-variant-info": s.Variant(PartRoot, "info"), "data-hui-toast-variant-success": s.Variant(PartRoot, "success"),
		"data-hui-toast-variant-warning": s.Variant(PartRoot, "warning"), "data-hui-toast-variant-danger": s.Variant(PartRoot, "danger"),
	}, toastWordAttrs(w))
	if len(p.Variants) > 0 {
		extra := map[string]toastVariant{}
		for _, v := range p.Variants {
			if !toastVariantRe.MatchString(v) {
				panic("headless: ToastTemplate Variants " + strconv.Quote(v) + " is not a variant name ([a-z0-9-])")
			}
			if v == "info" || v == "success" || v == "warning" || v == "danger" {
				panic("headless: ToastTemplate Variants " + strconv.Quote(v) + " is a tone: the template lists the tones already")
			}
			extra[v] = toastVariant{Class: s.Variant(PartRoot, v), Glyph: p.Glyphs[v]}
		}
		if raw, err := json.Marshal(extra); err == nil {
			attrs["data-hui-toast-variants"] = string(raw)
		}
	}
	return render.Tag("template", attrs, item)
}

// ToastStackProps configures the one stack a layout mounts.
type ToastStackProps struct {
	// Label names the stack region. Required.
	Label string
	// Toasts are the server-rendered rows.
	Toasts []render.HTML
	// Max is how many rows the module keeps (default 4); negative is refused.
	Max int

	ID         string
	ExtraAttrs html.Attrs
	Parts      Parts
	Strings    *Strings
}

// ToastStack renders the region the toasts live in, named for both the kernel and the module.
func ToastStack(p ToastStackProps, s Classes) render.HTML {
	ensureFeedbackBehavior()
	requireTrimmed("ToastStack", "Label", p.Label, "the stack is a landmark, and an unnamed landmark is a hole")
	checkNonNegative("ToastStack", "Max", p.Max, "a capacity below one holds nothing")
	own := Merge(Mark(putKV(rootAttrs(p.ExtraAttrs, p.ID, "role", "aria-label"),
		"role", "region", "aria-label", p.Label, "data-cui-toast-stack", p.Label), "data-hui-toast-stack"),
		toastWordAttrs(p.Strings.readOnly()))
	if p.Max > 0 {
		own["data-hui-toast-max"] = strconv.Itoa(p.Max)
	}
	return p.Parts.Box(s).El("div", PartRoot, own, p.Toasts...)
}

// NotificationBellProps configures the unread-count trigger.
type NotificationBellProps struct {
	// Href is the notifications page the link goes to without script. Required.
	Href string
	// Label is the trigger's accessible name, followed by its unread count. Required.
	Label string
	// UnreadCount is the badge's count; negative is refused, and zero hides the
	// badge unless UnreadBind is set.
	UnreadCount int
	// UnreadBind keeps the count following a client signal.
	UnreadBind *Bind
	// Opens is the widget the anchor opens with script; whitespace and control bytes are refused.
	Opens string
	// Icon replaces the default bell glyph.
	Icon render.HTML

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings
}

func orDefaultHTML(v, fallback render.HTML) render.HTML {
	if v == "" {
		return fallback
	}
	return v
}

// NotificationBell renders the trigger: an anchor whose name says the count its badge shows.
func NotificationBell(p NotificationBellProps, s Classes) render.HTML {
	ensureBellBehavior()
	requireTrimmed("NotificationBell", "Label", p.Label, "a bell glyph names nothing")
	requireNonEmpty("NotificationBell", "Href", p.Href, "the no-script page needs the notifications page, and a bell that rings to nowhere is a dead link")
	href := urlsafe.CleanAnchor(p.Href)
	if href == "" {
		panic("headless: NotificationBell Href " + strconv.Quote(p.Href) + " is not a URL the anchor policy allows")
	}
	checkNonNegative("NotificationBell", "UnreadCount", p.UnreadCount, "unread news cannot be un-happened")

	w, b := p.Strings.readOnly(), p.Parts.Box(s, PartText)
	own := Mark(putKV(rootAttrs(p.ExtraAttrs, p.ID, "href", "aria-label"),
		"href", href, "aria-label", p.Label+": "+w.fill(w.NotificationCount, "n", p.UnreadCount),
		"data-hui-notification-count-fmt", w.NotificationCount, "data-hui-notification-label", p.Label),
		"data-hui-notification-bell")
	if p.Opens != "" {
		if strings.ContainsAny(p.Opens, " \t\n\r\x00") {
			panic("headless: NotificationBell Opens " + strconv.Quote(p.Opens) + " is not a widget name — whitespace and control bytes are not keys")
		}
		putKV(own, "data-cui-open", p.Opens, "data-cui-popover-anchor", "bottom")
	}
	callerIcon := p.Icon != "" && !ownedSlot(p.Icon)
	badge := bellBadgeEl(b, w, p, callerIcon)
	return b.El("a", PartRoot, own,
		b.El("span", PartIcon, internalIf(!callerIcon, kv("aria-hidden", "true")), orDefaultHTML(p.Icon, render.Text("🔔")), badge))
}

func bellBadgeEl(b Box, w *Strings, p NotificationBellProps, callerIcon bool) render.HTML {
	if p.UnreadCount == 0 && p.UnreadBind == nil {
		return ""
	}
	countAttrs := internalIf(callerIcon, html.Attrs{"data-hui-notification-count": strconv.Itoa(p.UnreadCount)})
	if p.UnreadBind != nil {
		mergeAttrsInto(countAttrs, p.UnreadBind.attrs())
	}
	return b.El("span", PartMarker, countAttrs, b.El("span", PartText, nil, render.Text(w.Number(p.UnreadCount))))
}

func registerSpec_notification_1() {
	registerBuiltin(Spec{
		Name: "Toast", Anatomy: []Part{PartRoot, PartToastToneWord, PartIcon, PartTitle, PartBody, PartDismiss},
		Hooks:     []string{"data-hui-toast", "data-hui-toast-dismiss", "data-hui-toast-ttl-ms"},
		WithParts: func(s Classes, parts Parts) render.HTML { return Toast(ToastProps{Title: "Saved", Parts: parts}, s) },
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("a success, visible with no script", "the toast row is on the first paint — a notification the server rendered is news already delivered, and no module is needed to read it",
					Toast(ToastProps{Tone: "success", Icon: render.Text("✓"), Title: "Deploy finished", Body: "api is serving build 482"}, s)),
				specCase("assertive, with a dismiss that keeps its href", "the failure a reader must hear carries role=alert on its own row inside the politely-announcing stack, and the dismiss link needs its Island at render because dropping a notification is an in-page state change, never a route",
					Toast(ToastProps{Tone: "danger", Title: "Connection lost", Live: LiveAssertive, TTLMS: 8000, DismissHref: "/dismiss/conn", Island: Island{Endpoint: "/island/toasts", Signal: "toasts"}}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "ToastTemplate", Anatomy: []Part{PartToastItem, PartRoot, PartToastToneWord, PartIcon, PartTitle, PartBody, PartToastAction, PartDismiss},
		Hooks:     []string{"data-hui-toast-template", "data-hui-toast-item", "data-hui-toast", "data-hui-toast-tone", "data-hui-toast-icon", "data-hui-toast-title", "data-hui-toast-body", "data-hui-toast-action", "data-hui-toast-dismiss", "data-hui-toast-glyph-info", "data-hui-toast-glyph-success", "data-hui-toast-glyph-warning", "data-hui-toast-glyph-danger", "data-hui-toast-variant-info", "data-hui-toast-variant-success", "data-hui-toast-variant-warning", "data-hui-toast-variant-danger", "data-hui-toast-dismiss-label", "data-hui-toast-variants", "data-hui-toast-tone-info", "data-hui-toast-tone-success", "data-hui-toast-tone-warning", "data-hui-toast-tone-danger"},
		WithParts: func(s Classes, parts Parts) render.HTML { return ToastTemplate(ToastTemplateProps{Parts: parts}, s) },
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("the row the module clones", "an inert template inside the stack carries every class, glyph and word a runtime toast wears, so the module that builds a row from a response header names hooks only and the kit keeps its skin to itself",
					ToastTemplate(ToastTemplateProps{Glyphs: map[string]string{"info": "i", "success": "✓", "warning": "!", "danger": "✕"}}, s)),
				specCase("a variant beyond the tones", "neutral and an app's registered status variants are not tones: the template lists each with its class and glyph so a runtime row of that variant wears them and says no tone word instead of passing for info",
					ToastTemplate(ToastTemplateProps{Variants: []string{"neutral"}, Glyphs: map[string]string{"neutral": "•"}}, s)),
				specCase("no glyphs", "a kit without icons leaves the glyph attributes empty and the module drops the icon part at clone time; the tone word still tells a reader the kind of news",
					ToastTemplate(ToastTemplateProps{}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "ToastStack", Anatomy: []Part{PartRoot},
		Hooks: []string{"data-hui-toast-stack", "data-hui-toast-max", "data-hui-toast-dismiss-label", "data-hui-toast-tone-info", "data-hui-toast-tone-success", "data-hui-toast-tone-warning", "data-hui-toast-tone-danger"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return ToastStack(ToastStackProps{Label: "Notifications", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("the stack with its rows", "one region a layout mounts once: the runtime's header path inserts into it, the server's rows are already in it, and its name is what a reader jumps by",
					ToastStack(ToastStackProps{Label: "Notifications", Max: 4, Toasts: []render.HTML{Toast(ToastProps{Tone: "success", Title: "Saved"}, k.For("Toast"))}}, s)),
				specCase("empty, the wiring still there", "an empty stack still renders, because the module that injects runtime toasts needs the region to exist — a stack that vanishes when empty is a stack the first toast has to rebuild",
					ToastStack(ToastStackProps{Label: "Notifications"}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name: "NotificationBell", Anatomy: []Part{PartRoot, PartIcon, PartMarker, PartText},
		Hooks: []string{"data-hui-notification-bell", "data-hui-notification-count", "data-hui-notification-count-fmt", "data-hui-notification-label"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return NotificationBell(NotificationBellProps{Href: "/notifications", Label: "Notifications", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("unread", "the anchor's accessible name says the count in words while the badge shows the number, and the href is the notifications page — the no-script page goes there",
					NotificationBell(NotificationBellProps{Href: "/notifications", Label: "Notifications", UnreadCount: 3}, s)),
				specCase("a widget trigger", "Opens names the widget the same anchor opens with script: one element is the no-script link and the trigger, through the kernel's own data-cui-open spelling typed from a prop",
					NotificationBell(NotificationBellProps{Href: "/notifications", Label: "Notifications", UnreadCount: 1, Opens: "bell-panel"}, s)),
				specCase("nothing unread, the count live", "zero renders no badge (no news is no news) and the signal-bound count raises it the moment news arrives, without a re-render",
					NotificationBell(NotificationBellProps{Href: "/notifications", Label: "Notifications", UnreadBind: &Bind{Signal: "unread"}}, s)),
			}
		},
	})
}
