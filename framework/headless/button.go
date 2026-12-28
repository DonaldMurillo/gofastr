package headless

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/uiaction"
)

// ButtonProps is a button, or an anchor that looks like one.
type ButtonProps struct {
	// Label is the visible text; an icon-only button leaves it empty and sets AriaLabel.
	Label     string
	AriaLabel string
	Icon      render.HTML
	// Suffix is caller markup after the label, such as a keyboard hint or a count.
	Suffix  render.HTML
	Variant string
	Size    string
	// Disabled with Href drops the href and renders aria-disabled instead.
	Disabled bool
	Type     string
	Href     string
	// External, with Href, opens a new tab with rel="noopener noreferrer" and owns target and rel.
	External bool
	// PopoverTarget names the popover this button opens.
	PopoverTarget string
	// HasPopup, when set, is the aria-haspopup value ("menu", "dialog").
	HasPopup string

	// Action is the request or wiring attributes a click performs (data-cui-rpc*,
	// signal mutations, open, toast, pane keys); an anchor takes only the wiring keys.
	Action html.Attrs

	ID         string
	ExtraAttrs html.Attrs
	// Parts sets attrs on the root (a class appends) and on the icon.
	Parts Parts
}

var linkLegalKeys = map[string]bool{
	"data-cui-open": true, "data-cui-ctx": true, "data-cui-popover-anchor": true,
	"data-cui-push-state": true, "data-cui-deeplink": true, "data-cui-prefetch": true,
	"data-cui-intercept-page": true, "data-cui-intercept-swap": true, "data-cui-intercept-panel": true,
	"data-cui-nav": true,
}

func linkLegal(key string) bool { return linkLegalKeys[key] }

var buttonActionValidators = map[string]func(k, v string){
	"data-cui-rpc-body": func(_, v string) {
		if !json.Valid([]byte(v)) {
			panic("headless: Action carries a data-cui-rpc-body that is not JSON — the runtime sends it verbatim and the server refuses it")
		}
	},
	"data-cui-rpc-signal":      func(_, v string) { checkSignalName(v) },
	"data-cui-rpc-open":        requireActionNonEmpty,
	"data-cui-rpc-after-text":  requireActionNonEmpty,
	"data-cui-rpc-scroll-to":   requireActionNonEmpty,
	"data-cui-rpc-refresh":     requireActionNonEmpty,
	"data-cui-confirm":         requireActionNonEmpty,
	"data-cui-rpc-error-toast": nil, "data-cui-rpc-success-toast": nil,
	"data-cui-rpc-after-disable": nil, "data-cui-intercept-close": nil,
	"data-cui-intercept-page": nil, "data-cui-intercept-swap": nil, "data-cui-intercept-panel": nil,
	"data-cui-live-m": nil, "data-cui-live-set": nil, "data-cui-live-id": nil,
	"data-cui-live-value": nil, "data-cui-live-version": nil, "data-cui-live-html": nil,
	"data-cui-nav": func(_, v string) {
		if v != "off" {
			panic("headless: Action carries data-cui-nav " + strconv.Quote(v) + ", and off is the only value the runtime reads")
		}
	},
	"data-cui-action": func(_, v string) {
		if v != "close" {
			panic("headless: Action carries data-cui-action " + strconv.Quote(v) + ", and close is the only action the widget runtime reads")
		}
	},
	"data-cui-signal-set":    func(_, v string) { checkSignalName(strings.SplitN(v, ":", 2)[0]) },
	"data-cui-signal-inc":    func(_, v string) { checkSignalName(strings.SplitN(v, ":", 2)[0]) },
	"data-cui-signal-toggle": func(_, v string) { checkSignalName(strings.SplitN(v, ":", 2)[0]) },
	"data-cui-push-state": func(_, v string) {
		if v == "" {
			panic("headless: Action carries an empty data-cui-push-state — a URL write with no URL")
		}
		checkSameOrigin("a Button Action", "data-cui-push-state", v)
	},
	"data-cui-open":            requireActionNonEmpty,
	"data-cui-deeplink":        requireActionNonEmpty,
	"data-cui-toast":           validateToastAttr,
	"data-cui-ctx":             validateWidgetCtx,
	"data-cui-popover-anchor":  validatePopoverAnchor,
	"data-cui-confirm-part":    validateConfirmPart,
	"data-cui-dictate-trigger": requireActionNonEmptyNoCtrl,
	"data-cui-prefetch":        func(_, v string) { validatePrefetchModules(v) },
	"data-hui-pane-open-control": func(_, v string) {
		if v != "secondary" && v != "tertiary" {
			panic("headless: Action carries data-hui-pane-open-control " + strconv.Quote(v) + ", which is not a pane a PaneHost renders")
		}
	},
	"data-hui-pane-key": requireActionNonEmpty,
	"data-hui-pane-close": func(_, v string) {
		if v != "" && v != "secondary" && v != "tertiary" {
			panic("headless: Action carries data-hui-pane-close " + strconv.Quote(v) + ", which is not a pane a PaneHost renders")
		}
	},
	"data-hui-pane-host-target": requireActionNonEmptyNoCtrl,
	"data-hui-overlay-open":     requireActionNonEmptyNoCtrl,
	"data-hui-overlay-close": func(k, v string) {
		if v != "" {
			checkNoControlBytes("a Button Action", k, v)
		}
	},
}

func requireActionNonEmpty(k, v string) {
	if v == "" {
		panic("headless: Action carries an empty " + k + " — it names or says something, and empty names nothing")
	}
}

func requireActionNonEmptyNoCtrl(k, v string) {
	requireActionNonEmpty(k, v)
	checkNoControlBytes("a Button Action", k, v)
}

func validateToastAttr(k, v string) {
	requireActionNonEmpty(k, v)
	if !json.Valid([]byte(v)) {
		panic("headless: Action carries a data-cui-toast that is not JSON — the runtime parses it at click time and would fail there instead")
	}
}

func validatePopoverAnchor(_, v string) {
	switch v {
	case "", "auto", "top", "bottom", "left", "right":
	default:
		panic("headless: Action carries data-cui-popover-anchor " + strconv.Quote(v) + ", which is not top, bottom, left, right or auto")
	}
}

func validateConfirmPart(_, v string) {
	if v != "accept" && v != "accept-danger" && v != "cancel" {
		panic("headless: Action carries data-cui-confirm-part " + strconv.Quote(v) + ", and a confirm dialog's buttons are accept, accept-danger and cancel")
	}
}

func validateButtonActionKey(k, v string) {
	fn, ok := buttonActionValidators[k]
	if !ok {
		panic("headless: Action carries " + k + ", which is not a request or wiring attribute")
	}
	if fn != nil {
		fn(k, v)
	}
}

func validateWidgetCtx(k, v string) {
	requireActionNonEmptyNoCtrl(k, v)
	if len(v) > 256 {
		panic("headless: Action carries data-cui-ctx longer than 256 bytes — the chrome endpoint refuses longer values with 400")
	}
	if !utf8.ValidString(v) {
		panic("headless: a Button Action carries invalid UTF-8 in " + k)
	}
	for _, r := range v {
		if r >= 0x80 && r <= 0x9f {
			panic("headless: a Button Action carries a C1 control rune in " + k)
		}
	}
}

func validatePrefetchModules(v string) {
	for _, name := range strings.Fields(v) {
		for i := range len(name) {
			c := name[i]
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
				continue
			}
			panic("headless: Action carries data-cui-prefetch " + strconv.Quote(name) + ", which is not a module name shape — the runtime's loader refuses it at click time")
		}
	}
}

func actionAttrs(a html.Attrs) html.Attrs {
	out := rpcAttrs("Action", "a Button Action", a, func(out html.Attrs, k, v string) {
		validateButtonActionKey(k, v)
		out[k] = v
	})
	if _, close := out["data-cui-action"]; close {
		if _, rpc := out["data-cui-rpc"]; rpc {
			panic("headless: Action carries data-cui-action=\"close\" beside data-cui-rpc — the runtime fires the request and never reaches the close; a close after a request is data-cui-rpc-close")
		}
	}
	checkToastActionRides("Action", out)
	return out
}

// ValidateAction validates p.Action against the same rules as [Button] and
// returns the lowercased action attributes.
func (p ButtonProps) ValidateAction() html.Attrs {
	action := actionAttrs(p.Action)
	for _, k := range []string{"data-cui-intercept-page", "data-cui-intercept-swap", "data-cui-intercept-panel"} {
		if _, ok := action[k]; ok && p.Href == "" {
			panic("headless: Button carries " + k + " with no Href — it acts on a link's target, and a button has no target")
		}
	}
	if p.Href != "" {
		for k := range action {
			if !linkLegal(k) {
				panic("headless: Button has both Href and an Action carrying " + k + " — a link navigates, a button acts; pick one")
			}
		}
	}
	return action
}

// ValidateButtonActionAttr validates one lowercased button action attribute
// pair using the same rules as [Button] (non-Href button).
func ValidateButtonActionAttr(k, v string, hasConfirm bool) {
	if !validateRPCAttr("Action", "a Button Action", k, v, hasConfirm) {
		validateButtonActionKey(k, v)
	}
	switch k {
	case "data-cui-intercept-page", "data-cui-intercept-swap", "data-cui-intercept-panel":
		panic("headless: Button carries " + k + " with no Href — it acts on a link's target, and a button has no target")
	}
}

// Button renders the control.
func Button(p ButtonProps, s Classes) render.HTML {
	if p.Label == "" && p.AriaLabel == "" {
		panic("headless: Button needs Label, or AriaLabel for an icon-only button")
	}
	action := p.ValidateAction()
	own := buttonOwnAttrs(p, s, action)
	b := p.Parts.Box(s)
	kids := buttonChildren(b, p)
	if p.Href != "" {
		return buttonAnchor(b, p, own, action, kids)
	}
	own["type"] = orDefault(p.Type, "button")
	Flag(own, "disabled", p.Disabled)
	return b.El("button", PartRoot, own, kids...)
}

func buttonOwnAttrs(p ButtonProps, s Classes, action html.Attrs) html.Attrs {
	owned := []string{"type", "disabled", "href", "popovertarget"}
	if p.External {
		owned = append(owned, "target", "rel")
	}
	own := putKV(rootAttrs(p.ExtraAttrs, p.ID, owned...),
		"aria-label", p.AriaLabel, "popovertarget", p.PopoverTarget, "aria-haspopup", p.HasPopup)
	own = Merge(own, action)
	if p.PopoverTarget != "" && p.HasPopup != "" {
		own["aria-expanded"] = "false"
	}
	cls := joinClasses(s.Variant(PartRoot, p.Variant), s.Variant(PartRoot, p.Size))
	if p.Label == "" {
		cls = joinClasses(cls, s.Variant(PartRoot, "icon"))
	}
	attrsSet(own, "class", cls)
	return own
}

func buttonChildren(b Box, p ButtonProps) []render.HTML {
	kids := make([]render.HTML, 0, 2)
	if p.Icon != "" {
		kids = append(kids, b.El("span", PartIcon, kv("aria-hidden", "true"), p.Icon))
	}
	if p.Label != "" {
		kids = append(kids, render.Text(p.Label))
	}
	if p.Suffix != "" {
		kids = append(kids, p.Suffix)
	}
	return kids
}

func buttonAnchor(b Box, p ButtonProps, own, action html.Attrs, kids []render.HTML) render.HTML {
	href := urlsafe.CleanAnchor(p.Href)
	if p.Disabled || href == "" {
		for k := range action {
			delete(own, k)
		}
		putKV(own, "aria-disabled", "true", "tabindex", "-1", "role", "link")
		return b.El("a", PartRoot, own, kids...)
	}
	own["href"] = href
	if p.External {
		putKV(own, "target", "_blank", "rel", "noopener noreferrer")
	}
	return b.El("a", PartRoot, own, kids...)
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func hasFold(a html.Attrs, key string) bool {
	for k := range a {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

// rpcAttrs folds a's keys to lower case, refuses one key under two
// spellings and validates the arms a Button Action and a Form Request
// share, writing them to out; a key only one seam admits goes through
// perSeam. seam names the carrier in panics ("Action", "Form Request"),
// component the owner checkSameOrigin names ("a Button Action",
// "a Form Request").
func validateRPCAttr(seam, component, k, v string, hasConfirm bool) bool {
	switch k {
	case "data-cui-rpc":
		if v == "" {
			panic("headless: " + seam + " carries an empty data-cui-rpc — a request with no endpoint")
		}
		checkSameOrigin(component, "data-cui-rpc", v)
		return true
	case "data-cui-rpc-method":
		switch v {
		case "GET", "POST", "PUT", "PATCH", "DELETE":
		default:
			panic("headless: " + seam + " carries data-cui-rpc-method " + strconv.Quote(v) + ", which is not a method the runtime sends")
		}
		return true
	case "data-cui-rpc-close", "data-cui-rpc-reset":
		return true
	case "data-cui-rpc-navigate":
		if v == "" {
			panic("headless: " + seam + " carries an empty data-cui-rpc-navigate — a success with nowhere to go")
		}
		checkSameOrigin(component, "data-cui-rpc-navigate", v)
		return true
	case "data-cui-rpc-success-action":
		checkToastAction(seam, v)
		return true
	case "data-cui-confirm-title", "data-cui-confirm-accept", "data-cui-confirm-cancel", "data-cui-confirm-tone", "data-cui-confirm-if":
		checkConfirmWordingBool(seam, hasConfirm, k, v)
		return true
	default:
		return false
	}
}

func rpcAttrs(seam, component string, a html.Attrs, perSeam func(out html.Attrs, k, v string)) html.Attrs {
	out := html.Attrs{}
	hasConfirm := hasFold(a, "data-cui-confirm")
	for k, v := range a {
		k = strings.ToLower(k)
		if _, twice := out[k]; twice {
			panic("headless: " + seam + " repeats " + k + " under two spellings")
		}
		if validateRPCAttr(seam, component, k, v, hasConfirm) {
			out[k] = v
		} else {
			perSeam(out, k, v)
		}
	}
	return out
}

func checkToastAction(seam, v string) {
	var a uiaction.ToastAction
	if err := json.Unmarshal([]byte(v), &a); err != nil {
		panic("headless: " + seam + " carries an invalid data-cui-rpc-success-action")
	}
	if err := a.Validate(); err != nil {
		panic("headless: " + seam + " data-cui-rpc-success-action: " + err.Error())
	}
	actionAttrs(html.Attrs(a.Attrs))
}

func checkToastActionRides(seam string, out html.Attrs) {
	if uiaction.MissingSuccessToast(out) {
		panic("headless: " + seam + " carries data-cui-rpc-success-action with no data-cui-rpc-success-toast — the action rides the success toast")
	}
}

func checkConfirmWordingBool(seam string, hasConfirm bool, k, v string) {
	switch {
	case k == "data-cui-confirm-tone" && v != "danger":
		panic("headless: " + seam + " carries data-cui-confirm-tone " + strconv.Quote(v) + ", and danger is the only tone the confirm dialog draws")
	case v == "":
		panic("headless: " + seam + " carries an empty " + k + " — it words the confirm dialog, and empty words nothing")
	case !hasConfirm:
		panic("headless: " + seam + " carries " + k + " with no data-cui-confirm — it words a confirmation nothing asks")
	}
}
